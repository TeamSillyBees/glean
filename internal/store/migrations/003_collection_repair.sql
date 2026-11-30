ALTER TABLE papers ADD COLUMN merged_into bigint REFERENCES papers, ADD COLUMN has_field_conflict boolean NOT NULL DEFAULT false,
    ADD COLUMN changed_at timestamptz, ADD COLUMN public_abstract jsonb NOT NULL DEFAULT '{}';
CREATE INDEX papers_merged ON papers(merged_into) WHERE merged_into IS NOT NULL;
CREATE TABLE paper_versions(paper_id bigint NOT NULL REFERENCES papers,version text NOT NULL,PRIMARY KEY(paper_id,version));
INSERT INTO paper_versions SELECT DISTINCT paper_id,version FROM source_observations WHERE version<>'' AND paper_id IS NOT NULL;
CREATE TABLE paper_anchors(topic_id bigint NOT NULL REFERENCES topics,paper_id bigint NOT NULL REFERENCES papers,
    seen_at timestamptz NOT NULL, PRIMARY KEY(topic_id,paper_id));
CREATE TABLE crawl_rejections(checkpoint_id bigint NOT NULL REFERENCES crawl_checkpoints,cursor_value text NOT NULL,
    reason text NOT NULL,raw bytea NOT NULL, digest bytea GENERATED ALWAYS AS (sha256(raw)) STORED,PRIMARY KEY(checkpoint_id,cursor_value,digest));
ALTER TABLE crawl_checkpoints ADD COLUMN basis text NOT NULL DEFAULT 'published', ADD COLUMN refresh_epoch date;
ALTER TABLE topic_sources ADD COLUMN update_clock text NOT NULL DEFAULT 'published';
UPDATE topic_sources SET update_clock='updated' WHERE source IN ('crossref','arxiv');
UPDATE topic_sources SET update_clock='edition' WHERE path_kind='volume';
UPDATE crawl_checkpoints c SET basis=ts.update_clock FROM topic_sources ts
 WHERE c.topic_id=ts.topic_id AND c.source=ts.source AND c.path_kind=ts.path_kind AND c.selector=ts.selector AND c.mode='incremental';
-- Retain all observations. The old OpenReview cursor describes a different sort order.
UPDATE crawl_checkpoints c SET cursor_value='',pages=0,records=0,last_page_digest=NULL FROM jobs j
 WHERE c.id=j.checkpoint_id AND c.source='openreview' AND c.cursor_value<>'' AND j.status<>'done';
UPDATE jobs SET status='queued',claim_id=NULL,lease_until=NULL,attempts=0,run_after=now() WHERE status='failed'
 AND checkpoint_id IN (SELECT id FROM crawl_checkpoints WHERE source='openreview');
UPDATE source_observations SET fields=fields || jsonb_build_object(
 'venue',upper(CASE WHEN split_part(split_part(fields->>'venue','.',2),'-',1)='findings' THEN split_part(fields->>'venue','-',2) ELSE split_part(split_part(fields->>'venue','.',2),'-',1) END),
 'track',CASE WHEN fields->>'venue' LIKE '%.findings-%' THEN 'Findings' ELSE split_part(fields->>'venue','-',2) END)
 WHERE source='acl' AND fields->>'venue' ~ '^[0-9]{4}[.][a-z0-9]+-[a-z0-9]+$';

CREATE FUNCTION glean_public_license(v text) RETURNS boolean LANGUAGE sql IMMUTABLE AS $$
 SELECT lower(coalesce(v,'')) ~ '^(cc0|cc[ -]by([ -]sa)?)([ -][0-9.]+)?$|^https?://creativecommons[.]org/(licenses/by(-sa)?|publicdomain/zero)/[0-9.]+/?$'
$$;
CREATE FUNCTION glean_refresh_paper(pid bigint) RETURNS void LANGUAGE sql AS $$
 WITH latest AS MATERIALIZED (
   SELECT DISTINCT ON(source,source_key) * FROM source_observations WHERE paper_id=pid
   ORDER BY source,source_key,CASE WHEN version ~ '^v[0-9]{1,8}$' THEN substring(version,2)::integer END DESC NULLS LAST,fetched_at DESC,id DESC
 ), chosen AS (
   SELECT coalesce(jsonb_object_agg(k,v ORDER BY source_rank DESC,
     CASE WHEN k IN ('published','print_date','online_date','preprint_date') THEN length(v #>> '{}') ELSE 0 END,
     CASE source WHEN 'crossref' THEN 7 WHEN 'acl' THEN 6 WHEN 'openreview' THEN 5 WHEN 'pubmed' THEN 4 WHEN 'arxiv' THEN 3 ELSE 0 END,
     fetched_at,id),'{}') fields FROM latest CROSS JOIN LATERAL jsonb_each(fields) f(k,v)
 ), conflicts AS (
   SELECT EXISTS(SELECT FROM latest a JOIN latest b ON a.source<b.source AND a.source_rank=b.source_rank
     CROSS JOIN unnest(ARRAY['published','online_date','print_date','preprint_date','venue']) k
     WHERE a.fields ? k AND b.fields ? k AND CASE WHEN k='venue' THEN lower(a.fields->>k)<>lower(b.fields->>k)
       ELSE NOT(starts_with(a.fields->>k,b.fields->>k) OR starts_with(b.fields->>k,a.fields->>k)) END) flag
 ), permitted AS (
   SELECT jsonb_build_object('text',fields->>'abstract','license',fields->>'license','source',source,'url',link) value
   FROM latest WHERE fields ? 'abstract' AND glean_public_license(fields->>'license') ORDER BY source_rank,fetched_at DESC,id DESC LIMIT 1
 )
 UPDATE papers SET fields=chosen.fields,has_field_conflict=conflicts.flag,public_abstract=coalesce((SELECT value FROM permitted),'{}')
 FROM chosen,conflicts WHERE id=pid
$$;
SELECT glean_refresh_paper(id) FROM papers;
