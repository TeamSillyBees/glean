-- Re-index ampersands in both supplied names and exact aliases. Keep the full NLM title
-- when a qualifier distinguishes editions (e.g. Angewandte Chemie International Edition).
CREATE OR REPLACE FUNCTION glean_venue_key(label text) RETURNS text LANGUAGE sql IMMUTABLE STRICT AS $$
    SELECT trim(regexp_replace(replace(replace(lower(label),'&amp;','&'),'&',' and '),'[^[:alnum:]]+',' ','g'))
$$;
UPDATE venues v SET name=f.clean_name
FROM (VALUES ('Computers &amp; Education','Computers & Education'),
             ('Computers and Electronics in Agriculture.','Computers and Electronics in Agriculture')) f(old_name,clean_name)
WHERE v.kind='journal' AND v.name=f.old_name AND NOT EXISTS (SELECT FROM venues known WHERE known.name=f.clean_name);
UPDATE venues SET aliases=aliases WHERE name LIKE '%&%' OR array_to_string(aliases,' ') LIKE '%&%';

WITH common(nlm,labels) AS (VALUES
    ('Angewandte Chemie (International ed. in English)', ARRAY['Angewandte Chemie International Edition']),
    ('BMJ (Clinical research ed.)', ARRAY['BMJ','The BMJ']),
    ('Cancer communications (London, England)', ARRAY['Cancer Communications']),
    ('Cell communication and signaling : CCS', ARRAY['Cell Communication and Signaling']),
    ('Clinical cancer research : an official journal of the American Association for Cancer Research', ARRAY['Clinical Cancer Research']),
    ('Critical care (London, England)', ARRAY['Critical Care']),
    ('European respiratory review : an official journal of the European Respiratory Society', ARRAY['European Respiratory Review']),
    ('Innovation (Cambridge (Mass.))', ARRAY['The Innovation','Innovation']),
    ('Journal of controlled release : official journal of the Controlled Release Society', ARRAY['Journal of Controlled Release']),
    ('Journal of experimental & clinical cancer research : CR', ARRAY['Journal of Experimental & Clinical Cancer Research']),
    ('Lancet (London, England)', ARRAY['The Lancet','Lancet']),
    ('Lancet Neurology', ARRAY['The Lancet Neurology']),
    ('Lancet Child & Adolescent Health', ARRAY['The Lancet Child & Adolescent Health']),
    ('Med (New York, N.Y.)', ARRAY['Med']),
    ('Metabolism: clinical and experimental', ARRAY['Metabolism']),
    ('Microbiology and molecular biology reviews : MMBR', ARRAY['Microbiology and Molecular Biology Reviews']),
    ('Molecular therapy : the journal of the American Society of Gene Therapy', ARRAY['Molecular Therapy']),
    ('Physiology (Bethesda, Md.)', ARRAY['Physiology']),
    ('Phytomedicine : international journal of phytotherapy and phytopharmacology', ARRAY['Phytomedicine']),
    ('Small (Weinheim an der Bergstrasse, Germany)', ARRAY['Small']),
    ('Sports medicine (Auckland, N.Z.)', ARRAY['Sports Medicine']),
    ('Topics in current chemistry (Cham)', ARRAY['Topics in Current Chemistry']),
    ('Trends in endocrinology and metabolism: TEM', ARRAY['Trends in Endocrinology and Metabolism']),
    ('Trends in genetics : TIG', ARRAY['Trends in Genetics']),
    ('World psychiatry : official journal of the World Psychiatric Association (WPA)', ARRAY['World Psychiatry'])
)
UPDATE venues v SET aliases=ARRAY(SELECT DISTINCT a FROM unnest(v.aliases||common.labels) a ORDER BY a)
FROM common WHERE v.kind='journal' AND lower(v.name)=lower(common.nlm);

-- Keep the original public date while displaying the latest numbered preprint revision.
CREATE OR REPLACE FUNCTION glean_refresh_paper(pid bigint) RETURNS void LANGUAGE plpgsql AS $$
DECLARE fixes jsonb;
BEGIN
    PERFORM 1 FROM papers WHERE id=pid FOR UPDATE;
    SELECT coalesce(jsonb_object_agg(field,value),'{}') INTO fixes FROM
        (SELECT DISTINCT ON (field) field,value FROM field_resolutions WHERE paper_id=pid ORDER BY field,id DESC) f;

    WITH latest AS (
        SELECT DISTINCT ON (source,source_key) *,
            CASE WHEN source IN ('biorxiv','medrxiv') THEN
                min(fields->>'preprint_date') OVER (PARTITION BY source,source_key) END first_post
        FROM source_observations WHERE paper_id=pid
        ORDER BY source,source_key,CASE WHEN version ~ '^v[0-9]{1,8}$' THEN substring(version,2)::integer END DESC NULLS LAST,fetched_at DESC,id DESC
    ), observations AS MATERIALIZED (
        SELECT o.id,o.source,o.source_rank,o.fetched_at,o.link,
            CASE WHEN first_post IS NULL THEN o.fields
                 ELSE o.fields || jsonb_build_object('preprint_date',first_post,'published',first_post) END AS fields,
            coalesce((SELECT c.venue_id FROM crawl_hits h JOIN crawl_checkpoints c ON c.id=h.checkpoint_id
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
            fetched_at,id),'{}') || jsonb_strip_nulls(jsonb_build_object('categories',(
                SELECT jsonb_agg(DISTINCT category ORDER BY category) FROM observations o
                CROSS JOIN LATERAL jsonb_array_elements_text(o.fields->'categories') category
            ))) || fixes AS fields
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

-- Refresh existing journal aliases and papers with disciplines supplied by several sources.
SELECT glean_ingest_refresh(p.id) FROM papers p
WHERE p.merged_into IS NULL AND (p.has_field_conflict OR p.sources && ARRAY['biorxiv','medrxiv'] OR EXISTS (SELECT FROM venue_names n JOIN venues v ON v.id=n.venue_id
    WHERE n.name_key=glean_venue_key(p.canonical_venue) AND p.canonical_venue<>v.name)
    OR p.canonical_venue IN ('Computers &amp; Education','Computers and Electronics in Agriculture.')
    OR p.id IN (SELECT paper_id FROM source_observations WHERE fields ? 'categories'
        GROUP BY paper_id HAVING count(DISTINCT source)>1));
