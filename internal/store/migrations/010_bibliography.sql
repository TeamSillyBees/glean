ALTER TABLE venues ADD COLUMN aliases text[] NOT NULL DEFAULT '{}';
UPDATE venues v SET aliases=a.names FROM (VALUES
    ('ACL', ARRAY['Annual Meeting of the Association for Computational Linguistics']),
    ('EMNLP', ARRAY['Conference on Empirical Methods in Natural Language Processing']),
    ('EACL', ARRAY['Conference of the European Chapter of the Association for Computational Linguistics']),
    ('ICLR', ARRAY['International Conference on Learning Representations']),
    ('ESWC', ARRAY['Extended Semantic Web Conference', 'European Semantic Web Conference']),
    ('CIKM', ARRAY['Conference on Information and Knowledge Management']),
    ('ASE', ARRAY['International Conference on Automated Software Engineering']),
    ('NeurIPS', ARRAY['Advances in Neural Information Processing Systems']),
    ('AAAI', ARRAY['AAAI Conference on Artificial Intelligence']),
    ('KDD', ARRAY['Conference on Knowledge Discovery and Data Mining']),
    ('WWW', ARRAY['The Web Conference', 'ACM Web Conference', 'International World Wide Web Conference']),
    ('IEEE Transactions on Knowledge and Data Engineering', ARRAY['TKDE','IEEE Trans. Knowl. Data Eng.']),
    ('Knowledge-Based Systems', ARRAY['KBS','Knowl. Based Syst.']),
    ('Expert Systems with Applications', ARRAY['ESWA','Expert Syst. Appl.']),
    ('Information Processing & Management', ARRAY['Information Processing and Management','Inf. Process. Manag.']),
    ('Engineering Applications of Artificial Intelligence', ARRAY['EAAI','Eng. Appl. Artif. Intell.']),
    ('ACM Transactions on Software Engineering and Methodology', ARRAY['TOSEM','ACM Trans. Softw. Eng. Methodol.'])
) a(name,names) WHERE v.name=a.name;

-- Whole words allow an edition, proceedings prefix or track beside a known name.
CREATE FUNCTION glean_venue_key(label text) RETURNS text LANGUAGE sql IMMUTABLE STRICT AS $$
    SELECT trim(regexp_replace(lower(label),'[^[:alnum:]]+',' ','g'))
$$;
CREATE FUNCTION glean_venue_id(label text) RETURNS bigint LANGUAGE sql STABLE STRICT AS $$
    SELECT v.id FROM venues v CROSS JOIN LATERAL unnest(ARRAY[v.name] || v.aliases || v.issns) a(name)
    CROSS JOIN LATERAL (SELECT glean_venue_key(a.name) AS key, glean_venue_key(label) AS input) n
    WHERE n.key<>'' AND (strpos(' '||n.input||' ',' '||n.key||' ')>0
        OR (a.name=ANY(v.issns) AND replace(lower(label),'-','')=replace(lower(a.name),'-','')))
    ORDER BY (n.key=n.input) DESC,length(n.key) DESC,v.id LIMIT 1
$$;

ALTER TABLE papers ADD COLUMN conflict_fields text[] NOT NULL DEFAULT '{}';
CREATE INDEX crawl_hits_observation ON crawl_hits(observation_id,checkpoint_id);

-- The old OpenAlex decoder accepted only day precision. Recover shorter dates
-- from the saved response without having to fetch that record again.
UPDATE source_observations SET fields=fields || jsonb_build_object('published',raw->>'publication_date',
    CASE WHEN raw->>'type'='preprint' THEN 'preprint_date' ELSE 'online_date' END,raw->>'publication_date')
WHERE source='openalex' AND NOT fields ? 'published' AND raw->>'publication_date' ~ '^[0-9]{4}(-(0[1-9]|1[0-2]))?$';
UPDATE source_observations SET fields=fields || jsonb_build_object('online_date',fields->>'published')
WHERE fields->>'published'<>'' AND NOT fields ? 'online_date' AND
    (source IN ('acl','openreview') OR (source='openalex' AND NOT fields ? 'preprint_date' AND raw->>'type' IS DISTINCT FROM 'preprint'));

CREATE OR REPLACE FUNCTION glean_refresh_sources(pid bigint) RETURNS void LANGUAGE sql AS $$
 WITH latest AS (
    SELECT DISTINCT ON(source,source_key) * FROM source_observations WHERE paper_id=pid
    ORDER BY source,source_key,CASE WHEN version ~ '^v[0-9]{1,8}$' THEN substring(version,2)::integer END DESC NULLS LAST,fetched_at DESC,id DESC
 ), observations AS MATERIALIZED (
    SELECT o.*,coalesce((SELECT c.venue_id FROM crawl_hits h JOIN crawl_checkpoints c ON c.id=h.checkpoint_id
        WHERE h.observation_id=o.id AND c.venue_id IS NOT NULL ORDER BY c.venue_id LIMIT 1),
        glean_venue_id(o.fields->>'venue')) venue_id,
        o.source='arxiv' OR o.fields ? 'preprint_date' OR lower(coalesce(o.fields->>'venue',''))='arxiv'
        OR (o.source IN ('openalex','crossref') AND coalesce(o.raw->>'type','') IN ('preprint','posted-content')) AS preprint
    FROM latest o
 ), chosen AS (
    SELECT coalesce(jsonb_object_agg(k,v ORDER BY source_rank DESC,
        CASE WHEN k IN ('published','venue') THEN NOT preprint ELSE false END,
        CASE WHEN k IN ('published','print_date','online_date','preprint_date') THEN length(v #>> '{}') ELSE 0 END,
        CASE source WHEN 'crossref' THEN 7 WHEN 'acl' THEN 6 WHEN 'openreview' THEN 5 WHEN 'pubmed' THEN 4 WHEN 'arxiv' THEN 3 ELSE 0 END,
        fetched_at,id),'{}') fields FROM observations CROSS JOIN LATERAL jsonb_each(fields) f(k,v)
 ), disagreements AS (
    SELECT DISTINCT k FROM observations a JOIN observations b ON a.source<b.source AND a.source_rank=b.source_rank
    CROSS JOIN unnest(ARRAY['venue','published','online_date','print_date','preprint_date']) k
    WHERE NOT EXISTS(SELECT FROM field_resolutions fr WHERE fr.paper_id=pid AND fr.field=k)
    AND CASE WHEN k='venue' THEN NOT (a.preprint OR b.preprint) AND a.venue_id<>b.venue_id
      ELSE a.fields->>k<>'' AND b.fields->>k<>'' AND
        (k<>'published' OR (NOT (a.preprint OR b.preprint)
          AND NOT (coalesce(a.fields->>'published' IN (a.fields->>'online_date',a.fields->>'print_date'),false)
               AND coalesce(b.fields->>'published' IN (b.fields->>'online_date',b.fields->>'print_date'),false))))
        AND NOT(starts_with(a.fields->>k,b.fields->>k) OR starts_with(b.fields->>k,a.fields->>k)) END
 ), conflicts AS (SELECT ARRAY(SELECT k FROM disagreements ORDER BY k) keys)
 UPDATE papers SET fields=chosen.fields,has_field_conflict=cardinality(conflicts.keys)>0,conflict_fields=conflicts.keys,
    sources=ARRAY(SELECT DISTINCT source FROM observations ORDER BY source),
    canonical_venue=coalesce((SELECT v.name FROM observations o JOIN venues v ON v.id=o.venue_id
        ORDER BY o.preprint,o.source_rank,o.fetched_at DESC,o.id DESC LIMIT 1),chosen.fields->>'venue',''),
    public_abstract=coalesce((SELECT jsonb_build_object('text',fields->>'abstract','license',fields->>'license','source',source,'url',link)
        FROM observations WHERE fields ? 'abstract' AND glean_public_license(fields->>'license')
        ORDER BY source_rank,fetched_at DESC,id DESC LIMIT 1),'{}')
 FROM chosen,conflicts WHERE id=pid
$$;
CREATE OR REPLACE FUNCTION glean_refresh_paper(pid bigint) RETURNS void LANGUAGE plpgsql AS $$
DECLARE fixes jsonb;
BEGIN
    PERFORM 1 FROM papers WHERE id=pid FOR UPDATE;
    PERFORM glean_refresh_sources(pid);
    SELECT jsonb_object_agg(field,value) INTO fixes FROM
        (SELECT DISTINCT ON (field) field,value FROM field_resolutions WHERE paper_id=pid ORDER BY field,id DESC) f;
    IF fixes IS NOT NULL THEN
        UPDATE papers SET fields=fields || fixes,canonical_venue=coalesce(fixes->>'venue',canonical_venue) WHERE id=pid;
    END IF;
    UPDATE papers SET publication_status=CASE WHEN fields ? 'print_date' THEN '正式见刊'
        WHEN fields ? 'online_date' THEN '在线发表'
        WHEN lower(venue)='arxiv' OR fields ? 'preprint_date' THEN '预印本'
        WHEN 'openreview'=ANY(sources) AND published='' THEN '已录用未出版'
        WHEN venue<>'' AND published<>'' THEN '正式见刊' ELSE '待核' END WHERE id=pid;
END $$;

CREATE OR REPLACE FUNCTION glean_ingest_refresh(pid bigint) RETURNS void LANGUAGE plpgsql AS $$
DECLARE old_data jsonb; old_venue text; old_venue_conflict boolean;
BEGIN
    SELECT fields,canonical_venue,'venue'=ANY(conflict_fields) INTO old_data,old_venue,old_venue_conflict
        FROM papers WHERE id=pid FOR UPDATE;
    PERFORM glean_refresh_paper(pid);
    IF EXISTS(SELECT FROM papers WHERE id=pid AND (fields,canonical_venue,'venue'=ANY(conflict_fields))
           IS DISTINCT FROM (old_data,old_venue,old_venue_conflict)) THEN
        UPDATE screening_jobs j SET stage='L1',status='queued',claim=NULL,available_at=now(),last_error='',text_failures=0
            FROM topic_memberships m WHERE j.paper_id=pid AND (m.topic_id,m.paper_id)=(j.topic_id,j.paper_id)
            AND NOT m.manual AND (j.stage<>'L1' OR j.status<>'queued');
    END IF;
END $$;

-- Re-assess open machine cards produced under the earlier mandatory conflict rule.
UPDATE screening_jobs j SET stage='L3',status='queued',claim=NULL,available_at=now(),text_failures=0,last_error=''
FROM adjudication_cards c JOIN topic_memberships m USING(topic_id,paper_id) JOIN papers p ON p.id=m.paper_id
WHERE (j.topic_id,j.paper_id)=(c.topic_id,c.paper_id) AND j.stage='done' AND NOT m.manual AND NOT c.resolved AND p.has_field_conflict;
-- Reinterpreting a stored date is not a newly observed publication event.
ALTER TABLE papers DISABLE TRIGGER publication_changed;
SELECT glean_refresh_paper(id) FROM papers WHERE merged_into IS NULL;
ALTER TABLE papers ENABLE TRIGGER publication_changed;
