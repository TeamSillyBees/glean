CREATE TABLE topics (
    id bigint PRIMARY KEY,
    slug text NOT NULL UNIQUE,
    name text NOT NULL,
    backfill_from date NOT NULL,
    facet_schema jsonb NOT NULL DEFAULT '{}'
);

-- One slot per upstream, shared by all workers and topics.
CREATE TABLE source_slots (
    source text PRIMARY KEY,
    spacing_ms integer NOT NULL CHECK (spacing_ms > 0),
    last_mode text NOT NULL DEFAULT 'backfill' CHECK (last_mode IN ('backfill','incremental')),
    available_at timestamptz NOT NULL DEFAULT '-infinity',
    claim_id bigint
);

CREATE TABLE venues (
    id bigint PRIMARY KEY,
    name text NOT NULL UNIQUE,
    kind text NOT NULL CHECK (kind IN ('conference','journal')),
    issns text[] NOT NULL DEFAULT '{}'
);

CREATE TABLE topic_sources (
    topic_id bigint NOT NULL REFERENCES topics,
    source text NOT NULL REFERENCES source_slots,
    path_kind text NOT NULL CHECK (path_kind IN ('query','issn','volume')),
    selector text NOT NULL CHECK (selector <> ''),
    venue_id bigint REFERENCES venues,
    edition_year integer,
    enabled boolean NOT NULL DEFAULT true,
    PRIMARY KEY (topic_id, source, path_kind, selector),
    CHECK ((path_kind = 'volume') = (edition_year IS NOT NULL))
);

CREATE TABLE crawl_checkpoints (
    id bigint PRIMARY KEY,
    topic_id bigint NOT NULL REFERENCES topics,
    source text NOT NULL REFERENCES source_slots,
    path_kind text NOT NULL,
    selector text NOT NULL,
    venue_id bigint REFERENCES venues,
    mode text NOT NULL CHECK (mode IN ('backfill','incremental')),
    window_from date NOT NULL,
    window_to date NOT NULL CHECK (window_to >= window_from),
    topic_since date NOT NULL,
    cursor_value text NOT NULL DEFAULT '',
    pages integer NOT NULL DEFAULT 0,
    records bigint NOT NULL DEFAULT 0,
    last_page_digest bytea,
    UNIQUE (topic_id, source, path_kind, selector, mode, window_from, window_to, topic_since)
);

CREATE TABLE jobs (
    id bigint PRIMARY KEY,
    checkpoint_id bigint NOT NULL UNIQUE REFERENCES crawl_checkpoints,
    queue text NOT NULL DEFAULT 'crawl',
    status text NOT NULL DEFAULT 'queued'
        CHECK (status IN ('queued','running','paused','failed','done')),
    run_after timestamptz NOT NULL DEFAULT now(),
    attempts integer NOT NULL DEFAULT 0,
    claim_id bigint,
    lease_until timestamptz,
    last_error text NOT NULL DEFAULT '',
    CHECK ((status = 'running') = (claim_id IS NOT NULL)),
    CHECK ((status = 'running') = (lease_until IS NOT NULL))
);
CREATE INDEX jobs_due ON jobs (queue, run_after, id) WHERE status = 'queued';
CREATE INDEX jobs_expired ON jobs (lease_until) WHERE status = 'running';

CREATE TABLE papers (
    id bigint PRIMARY KEY,
    fields jsonb NOT NULL DEFAULT '{}',
    title text GENERATED ALWAYS AS (coalesce(fields->>'title','')) STORED,
    venue text GENERATED ALWAYS AS (coalesce(fields->>'venue','')) STORED,
    published text GENERATED ALWAYS AS (coalesce(fields->>'published','')) STORED,
    first_seen_at timestamptz NOT NULL DEFAULT now(),
    search_tsv tsvector GENERATED ALWAYS AS (to_tsvector('simple',
        coalesce(fields->>'title','') || ' ' || coalesce(fields->>'title_zh','') || ' ' ||
        coalesce(fields->>'authors','') || ' ' || coalesce(fields->>'abstract',''))) STORED
);
CREATE INDEX papers_search ON papers USING gin (search_tsv);

CREATE TABLE paper_identifiers (
    id_type text NOT NULL,
    id_value text NOT NULL CHECK (id_value <> ''),
    paper_id bigint NOT NULL REFERENCES papers,
    PRIMARY KEY (id_type, id_value)
);
CREATE INDEX paper_identifiers_paper ON paper_identifiers (paper_id, id_type);

CREATE TABLE source_observations (
    id bigint PRIMARY KEY,
    paper_id bigint REFERENCES papers,
    source text NOT NULL REFERENCES source_slots,
    source_key text NOT NULL,
    link text NOT NULL,
    fields jsonb NOT NULL,
    version text NOT NULL DEFAULT '',
    source_rank smallint NOT NULL,
    raw jsonb NOT NULL,
    raw_digest bytea NOT NULL,
    identity_issue text NOT NULL DEFAULT '',
    fetched_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (source, source_key, raw_digest),
    CHECK ((paper_id IS NULL) = (identity_issue <> ''))
);
CREATE INDEX observations_paper ON source_observations (paper_id, source_rank, fetched_at DESC);

-- The same source record can be discovered through several scopes.
CREATE TABLE crawl_hits (
    checkpoint_id bigint NOT NULL REFERENCES crawl_checkpoints,
    observation_id bigint NOT NULL REFERENCES source_observations,
    PRIMARY KEY (checkpoint_id, observation_id)
);

CREATE TABLE topic_memberships (
    topic_id bigint NOT NULL REFERENCES topics,
    paper_id bigint NOT NULL REFERENCES papers,
    first_seen_at timestamptz NOT NULL DEFAULT now(),
    inclusion_status text NOT NULL DEFAULT '待核实',
    facet_tags text[] NOT NULL DEFAULT '{}',
    PRIMARY KEY (topic_id, paper_id)
);
CREATE INDEX memberships_browse ON topic_memberships (topic_id, first_seen_at DESC, paper_id DESC);
CREATE INDEX memberships_facets ON topic_memberships USING gin (facet_tags);

-- Keep the explicit link even when the other paper has not been found yet.
CREATE TABLE paper_relations (
    paper_id bigint NOT NULL REFERENCES papers,
    kind text NOT NULL CHECK (kind IN ('preprint_of','has_preprint')),
    target_type text NOT NULL,
    target_value text NOT NULL,
    PRIMARY KEY (paper_id, kind, target_type, target_value)
);
CREATE VIEW related_papers AS
    WITH resolved AS (
        SELECT r.paper_id, r.kind, i.paper_id AS other_id
        FROM paper_relations r JOIN paper_identifiers i
          ON (r.target_type, r.target_value) = (i.id_type, i.id_value)
        WHERE r.paper_id <> i.paper_id
    )
    SELECT paper_id, kind, other_id FROM resolved
    UNION
    SELECT other_id, CASE kind WHEN 'preprint_of' THEN 'has_preprint' ELSE 'preprint_of' END, paper_id
    FROM resolved;
