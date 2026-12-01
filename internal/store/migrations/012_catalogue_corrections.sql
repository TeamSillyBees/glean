-- A workshop alongside a conference is a separate venue. A registered
-- symposium can still match its own full name or acronym.
CREATE FUNCTION glean_side_venue(label text, registered_names text) RETURNS boolean
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
    SELECT EXISTS (
        SELECT FROM regexp_matches(lower(label), '\m(workshops?|companions?|tutorials?|symposium|symposia|doctoral)\M', 'g') term
        WHERE coalesce(registered_names,'') !~* ('\m' || term[1] || '\M'))
$$;
CREATE OR REPLACE FUNCTION glean_venue_id(label text) RETURNS bigint LANGUAGE sql STABLE STRICT AS $$
    SELECT v.id FROM venues v CROSS JOIN LATERAL unnest(ARRAY[v.name] || v.aliases || v.issns) a(name)
    CROSS JOIN LATERAL (SELECT glean_venue_key(a.name) AS key, glean_venue_key(label) AS input) n
    WHERE n.key<>'' AND (strpos(' '||n.input||' ',' '||n.key||' ')>0
        OR (a.name=ANY(v.issns) AND replace(lower(label),'-','')=replace(lower(a.name),'-','')))
        AND NOT glean_side_venue(n.input,concat_ws(' ',v.name,array_to_string(v.aliases,' ')))
    ORDER BY (n.key=n.input) DESC,length(n.key) DESC,v.id LIMIT 1
$$;

CREATE OR REPLACE FUNCTION glean_refresh_paper(pid bigint) RETURNS void LANGUAGE plpgsql AS $$
DECLARE fixes jsonb;
BEGIN
    PERFORM 1 FROM papers WHERE id=pid FOR UPDATE;
    SELECT coalesce(jsonb_object_agg(field,value),'{}') INTO fixes FROM
        (SELECT DISTINCT ON (field) field,value FROM field_resolutions WHERE paper_id=pid ORDER BY field,id DESC) f;

    WITH latest AS (
        SELECT DISTINCT ON (source,source_key) * FROM source_observations WHERE paper_id=pid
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
            fetched_at,id),'{}') || fixes AS fields
        FROM observations CROSS JOIN LATERAL jsonb_each(fields) f(k,v)
    ), publication AS (
        SELECT fields,EXISTS(SELECT FROM observations WHERE NOT preprint AND fields->>'published'<>'') AS has_formal_date
        FROM chosen
    ), resolved AS (
        SELECT CASE WHEN fixes ?| ARRAY['online_date','print_date','preprint_date'] AND NOT fixes ? 'published'
            THEN fields || jsonb_strip_nulls(jsonb_build_object('published',coalesce(fields->>'online_date',fields->>'print_date',
                CASE WHEN NOT has_formal_date THEN fields->>'preprint_date' END)))
            ELSE fields END AS fields,has_formal_date
        FROM publication
    ), disagreements AS (
        SELECT DISTINCT k FROM observations a JOIN observations b ON a.source<b.source AND a.source_rank=b.source_rank
        CROSS JOIN unnest(ARRAY['venue','published','online_date','print_date','preprint_date']) k
        WHERE NOT fixes ? k AND btrim(a.fields->>k)<>'' AND btrim(b.fields->>k)<>''
        AND CASE WHEN k='venue' THEN NOT (a.preprint OR b.preprint) AND
            CASE WHEN a.venue_id IS NULL AND b.venue_id IS NULL THEN glean_venue_key(a.fields->>k)<>glean_venue_key(b.fields->>k)
                 ELSE a.venue_id IS DISTINCT FROM b.venue_id END
          ELSE (k<>'published' OR (NOT (a.preprint OR b.preprint)
            AND NOT (coalesce(a.fields->>'published' IN (a.fields->>'online_date',a.fields->>'print_date'),false)
                 AND coalesce(b.fields->>'published' IN (b.fields->>'online_date',b.fields->>'print_date'),false))))
            AND NOT(starts_with(a.fields->>k,b.fields->>k) OR starts_with(b.fields->>k,a.fields->>k)) END
    ), conflicts AS (SELECT ARRAY(SELECT k FROM disagreements ORDER BY k) keys)
    UPDATE papers SET fields=r.fields,has_field_conflict=cardinality(conflicts.keys)>0,conflict_fields=conflicts.keys,
        sources=ARRAY(SELECT DISTINCT source FROM observations ORDER BY source),
        canonical_venue=coalesce((SELECT name FROM venues WHERE id=glean_venue_id(fixes->>'venue')),fixes->>'venue',
            (SELECT v.name FROM observations o JOIN venues v ON v.id=o.venue_id
             ORDER BY o.preprint,o.source_rank,o.fetched_at DESC,o.id DESC LIMIT 1),r.fields->>'venue',''),
        publication_status=CASE WHEN r.fields ? 'print_date' THEN '正式见刊'
            WHEN r.fields ? 'online_date' THEN '在线发表'
            WHEN NOT r.has_formal_date AND (lower(r.fields->>'venue')='arxiv' OR r.fields ? 'preprint_date') THEN '预印本'
            WHEN coalesce(r.fields->>'published','')='' AND EXISTS(SELECT FROM observations WHERE source='openreview') THEN '已录用未出版'
            WHEN r.fields->>'venue'<>'' AND r.fields->>'published'<>'' THEN '正式见刊' ELSE '待核' END,
        public_abstract=coalesce((SELECT jsonb_build_object('text',fields->>'abstract','license',fields->>'license','source',source,'url',link)
            FROM observations WHERE fields ? 'abstract' AND glean_public_license(fields->>'license')
            ORDER BY source_rank,fetched_at DESC,id DESC LIMIT 1),'{}')
    FROM resolved r,conflicts WHERE id=pid;
END $$;
DROP FUNCTION glean_refresh_sources(bigint);

CREATE OR REPLACE VIEW workbench_rows AS SELECT m.*,t.slug,p.title,p.published,p.canonical_venue,p.changed_at,p.fields,p.search_tsv,
    p.has_field_conflict,p.sources,p.publication_status,
    CASE WHEN v.id IS NULL OR coalesce(p.fields->>'track','') ~* 'findings|workshop' OR p.venue ~* '\mfindings\M'
        OR glean_side_venue(concat_ws(' ',p.venue,p.fields->>'track'),concat_ws(' ',v.name,array_to_string(v.aliases,' '))) THEN '特殊轨道或指标待核'
        WHEN v.ccf IS NOT NULL THEN '会议 · CCF ' || v.ccf
        WHEN v.jif>10 THEN '期刊 · JIF > 10' WHEN v.jif>=4 THEN '期刊 · JIF 4–10' WHEN v.jif<4 THEN '期刊 · JIF < 4'
        ELSE '特殊轨道或指标待核' END AS scope,
    coalesce(nullif(m.review->>'depth',''),'仅题录') AS depth,
    coalesce(nullif(m.review->>'paper_type',''),'待核') AS paper_type,
    coalesce(nullif(p.fields->>'track',''),'待核') AS track,
    EXISTS(SELECT FROM adjudication_cards c WHERE (c.topic_id,c.paper_id)=(m.topic_id,m.paper_id) AND NOT resolved) AS pending_card
    FROM topic_memberships m JOIN topics t ON t.id=m.topic_id JOIN papers p ON p.id=m.paper_id
    LEFT JOIN venues v ON v.name=p.canonical_venue WHERE p.merged_into IS NULL;

-- Refresh existing catalogue rows without recording a new publication event.
ALTER TABLE papers DISABLE TRIGGER publication_changed;
SELECT glean_refresh_paper(p.id) FROM papers p WHERE p.merged_into IS NULL
    AND EXISTS (SELECT FROM source_observations o WHERE o.paper_id=p.id);
ALTER TABLE papers ENABLE TRIGGER publication_changed;

ALTER TABLE jobs ADD COLUMN awaiting_publication boolean NOT NULL DEFAULT false CHECK (NOT awaiting_publication OR status='queued');
UPDATE jobs j SET awaiting_publication=true FROM crawl_checkpoints c
WHERE c.id=j.checkpoint_id AND c.path_kind='volume' AND j.status='queued'
    AND j.last_error IN ('指定卷尚未出现在来源目录，稍后复查','等待复查尚未发布的会议卷');
