-- Only successful catalogue/feed pages are reusable. Raw records stay in source_observations.
CREATE TABLE shared_crawl_pages (
    request_key bytea PRIMARY KEY,
    checkpoint_id bigint NOT NULL REFERENCES crawl_checkpoints,
    observation_ids bigint[] NOT NULL,
    next_cursor text NOT NULL,
    page_digest bytea
);

-- Resolve journal names and ISSNs exactly. Only conference labels can be surrounded by
-- proceedings, edition or track text. This avoids e.g. treating any journal containing
-- the word "Research" as the journal of that name.
CREATE TABLE venue_names (
    name_key text NOT NULL, venue_id bigint NOT NULL REFERENCES venues,
    PRIMARY KEY(name_key,venue_id)
);
CREATE FUNCTION glean_index_venue() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM venue_names WHERE venue_id=NEW.id;
    INSERT INTO venue_names SELECT DISTINCT glean_venue_key(x),NEW.id
        FROM unnest(ARRAY[NEW.name] || NEW.aliases || NEW.issns ||
            ARRAY(SELECT replace(s,'-','') FROM unnest(NEW.issns) s)) x WHERE x<>'';
    RETURN NEW;
END $$;
CREATE TRIGGER venue_name_index AFTER INSERT OR UPDATE OF name,aliases,issns ON venues
    FOR EACH ROW EXECUTE FUNCTION glean_index_venue();
INSERT INTO venue_names SELECT DISTINCT glean_venue_key(x),v.id FROM venues v
    CROSS JOIN unnest(ARRAY[v.name] || v.aliases || v.issns ||
        ARRAY(SELECT replace(s,'-','') FROM unnest(v.issns) s)) x WHERE x<>'';
CREATE OR REPLACE FUNCTION glean_venue_id(label text) RETURNS bigint LANGUAGE sql STABLE STRICT AS $$
    WITH input AS (SELECT glean_venue_key(label) AS key)
    SELECT coalesce((SELECT n.venue_id FROM venue_names n WHERE n.name_key=i.key ORDER BY n.venue_id LIMIT 1),
        (SELECT v.id FROM venues v CROSS JOIN LATERAL unnest(ARRAY[v.name]||v.aliases) a
         WHERE v.kind='conference' AND strpos(' '||i.key||' ',' '||glean_venue_key(a)||' ')>0
           AND NOT glean_side_venue(i.key,concat_ws(' ',v.name,array_to_string(v.aliases,' ')))
         ORDER BY length(glean_venue_key(a)) DESC,v.id LIMIT 1)) FROM input i
$$;

CREATE OR REPLACE FUNCTION glean_queue_screen() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO screening_jobs(topic_id,paper_id,status) VALUES(NEW.topic_id,NEW.paper_id,
        CASE WHEN NEW.manual THEN 'done' ELSE 'queued' END) ON CONFLICT DO NOTHING;
    RETURN NEW;
END $$;

-- A paper first found by a broad query may later appear in a target volume with identical
-- metadata. Its earlier discipline-only exclusion no longer applies in that topic.
CREATE FUNCTION glean_recheck_target_hit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    WITH targets AS (
        SELECT DISTINCT c.topic_id,o.paper_id FROM added_hits h
        JOIN crawl_checkpoints c ON c.id=h.checkpoint_id JOIN source_observations o ON o.id=h.observation_id
        WHERE c.path_kind IN ('volume','issn') AND o.paper_id IS NOT NULL
    )
    UPDATE screening_jobs j SET stage='L1',status='queued',claim=NULL,available_at=now(),last_error='',text_failures=0
    FROM targets t JOIN topic_memberships m USING(topic_id,paper_id)
    WHERE (j.topic_id,j.paper_id)=(t.topic_id,t.paper_id) AND NOT m.manual AND
        ((j.stage='L1' AND j.status='running') OR (j.stage='done' AND m.inclusion_status='明确非主题' AND
            (SELECT stage FROM screening_evaluations e WHERE (e.topic_id,e.paper_id)=(t.topic_id,t.paper_id)
             ORDER BY id DESC LIMIT 1)='L1'))
        AND NOT EXISTS (SELECT FROM source_observations o JOIN crawl_hits h ON h.observation_id=o.id
            JOIN crawl_checkpoints c ON c.id=h.checkpoint_id
            WHERE o.paper_id=t.paper_id AND c.topic_id=t.topic_id AND c.path_kind IN ('volume','issn')
            AND NOT EXISTS (SELECT FROM added_hits a WHERE (a.checkpoint_id,a.observation_id)=(h.checkpoint_id,h.observation_id)));
    RETURN NULL;
END $$;
CREATE TRIGGER recheck_new_target AFTER INSERT ON crawl_hits REFERENCING NEW TABLE AS added_hits
    FOR EACH STATEMENT EXECUTE FUNCTION glean_recheck_target_hit();
