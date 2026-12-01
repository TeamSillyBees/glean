-- Match the request itself across topics. Date differences do not depend on DateStyle.
-- Incremental ISSN queries include the topic's publication cutoff; volumes and feeds do not.
CREATE FUNCTION glean_page_key(src text, kind text, selector text, mode text, basis text,
    start_date date, end_date date, since_date date, venue bigint, epoch date, page_no integer, cursor_value text)
RETURNS bytea LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN kind IN ('volume','issn','feed') THEN sha256(convert_to(jsonb_build_array(
        src,kind,selector,mode,basis,start_date-DATE '2000-01-01',end_date-DATE '2000-01-01',
        CASE WHEN kind='issn' AND mode<>'backfill' THEN since_date-DATE '2000-01-01' END,
        venue,epoch-DATE '2000-01-01',page_no,cursor_value)::text,'UTF8')) END
$$;
ALTER TABLE crawl_checkpoints
    ADD COLUMN request_key bytea GENERATED ALWAYS AS (glean_page_key(source,path_kind,selector,mode,basis,
        window_from,window_to,topic_since,venue_id,refresh_epoch,pages,cursor_value)) STORED,
    ADD COLUMN bypass_shared boolean NOT NULL DEFAULT false;
CREATE INDEX crawl_shared_request ON crawl_checkpoints(request_key) WHERE request_key IS NOT NULL AND NOT bypass_shared;

-- Keep each provider's own pages, including when concurrent readers get different upstream cursors.
-- Earlier cache entries have no page position and cannot supply a verified sequence.
ALTER TABLE shared_crawl_pages ADD COLUMN page_number integer,
    DROP CONSTRAINT shared_crawl_pages_pkey, ADD PRIMARY KEY(request_key,checkpoint_id);
CREATE UNIQUE INDEX shared_pages_by_position ON shared_crawl_pages(checkpoint_id,page_number);

CREATE VIEW reusable_crawl_pages AS
    SELECT dest.id AS receiver,p.checkpoint_id AS provider,
        CASE WHEN src.source IN ('crossref','openalex') AND p.next_cursor<>'' THEN src.pages ELSE 1 END AS page_count,
        CASE WHEN src.source IN ('crossref','openalex') THEN '' ELSE p.next_cursor END AS next_value,
        CASE WHEN src.source IN ('crossref','openalex') THEN NULL ELSE p.page_digest END AS digest
    FROM shared_crawl_pages p JOIN crawl_checkpoints dest ON dest.request_key=p.request_key AND NOT dest.bypass_shared
    JOIN crawl_checkpoints src ON src.id=p.checkpoint_id JOIN jobs j ON j.checkpoint_id=src.id
    WHERE dest.id<>src.id AND dest.pages=p.page_number
        AND (p.next_cursor='' OR src.source NOT IN ('crossref','openalex') OR
            (dest.pages=0 AND j.status='done' AND src.pages=(SELECT count(*) FROM shared_crawl_pages all_pages
                WHERE all_pages.checkpoint_id=src.id AND all_pages.page_number IS NOT NULL)));

ALTER TABLE reference_sets ADD COLUMN archive_ids_loaded boolean NOT NULL DEFAULT false;
