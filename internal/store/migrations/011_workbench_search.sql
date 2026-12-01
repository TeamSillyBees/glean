CREATE EXTENSION IF NOT EXISTS pg_trgm WITH SCHEMA public;

-- PostgreSQL 16 cannot replace a stored generated expression in place. Keep
-- the view's columns and grants while moving its dependency to the new column.
ALTER TABLE papers ADD COLUMN bibliography_tsv tsvector GENERATED ALWAYS AS (to_tsvector('simple',
    coalesce(fields->>'title','') || ' ' || coalesce(fields->>'authors','') || ' ' || coalesce(fields->>'abstract',''))) STORED;
CREATE OR REPLACE VIEW workbench_rows AS SELECT m.*,t.slug,p.title,p.published,p.canonical_venue,p.changed_at,p.fields,p.bibliography_tsv AS search_tsv,
    p.has_field_conflict,p.sources,p.publication_status,
    CASE WHEN lower(coalesce(p.fields->>'track','')) ~ 'findings|workshop' THEN '特殊轨道或指标待核'
        WHEN v.ccf IS NOT NULL THEN '会议 · CCF ' || v.ccf
        WHEN v.jif>10 THEN '期刊 · JIF > 10' WHEN v.jif>=4 THEN '期刊 · JIF 4–10' WHEN v.jif<4 THEN '期刊 · JIF < 4'
        ELSE '特殊轨道或指标待核' END AS scope,
    coalesce(nullif(m.review->>'depth',''),'仅题录') AS depth,
    coalesce(nullif(m.review->>'paper_type',''),'待核') AS paper_type,
    coalesce(nullif(p.fields->>'track',''),'待核') AS track,
    EXISTS(SELECT FROM adjudication_cards c WHERE (c.topic_id,c.paper_id)=(m.topic_id,m.paper_id) AND NOT resolved) AS pending_card
    FROM topic_memberships m JOIN topics t ON t.id=m.topic_id JOIN papers p ON p.id=m.paper_id
    LEFT JOIN venues v ON v.name=p.canonical_venue
    WHERE p.merged_into IS NULL;
ALTER TABLE papers DROP COLUMN search_tsv;
ALTER TABLE papers RENAME COLUMN bibliography_tsv TO search_tsv;
CREATE INDEX papers_search ON papers USING gin(search_tsv);
DO $$
DECLARE extension_schema regnamespace;
BEGIN
    SELECT extnamespace INTO extension_schema FROM pg_extension WHERE extname='pg_trgm';
    EXECUTE format('CREATE INDEX papers_title_trgm ON papers USING gin(title %s.gin_trgm_ops) WHERE merged_into IS NULL',extension_schema);
    EXECUTE format('CREATE INDEX memberships_title_zh_trgm ON topic_memberships USING gin((review->>''title_zh'') %s.gin_trgm_ops)',extension_schema);
END $$;
CREATE INDEX identifiers_lower_value ON paper_identifiers(lower(id_value));

CREATE OR REPLACE FUNCTION glean_changed_schema() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.facet_schema->>'version' IS DISTINCT FROM NEW.facet_schema->>'version' THEN
        UPDATE screening_jobs j SET stage='L3',status='queued',claim=NULL,attempts=0,
            available_at=now(),last_error='',text_failures=0
        FROM topic_memberships m WHERE (m.topic_id,m.paper_id)=(j.topic_id,j.paper_id)
            AND m.topic_id=NEW.id AND NOT m.manual AND m.inclusion_status<>'明确非主题'
            AND j.stage IN ('L3','L3_TEXT','done');
    END IF;
    UPDATE topic_memberships SET facet_tags=glean_complete_facets(facet_tags,NEW.facet_schema) WHERE topic_id=NEW.id;
    RETURN NEW;
END $$;
