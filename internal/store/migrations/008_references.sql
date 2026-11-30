CREATE TABLE reference_sets (
    id bigint PRIMARY KEY,topic_id bigint NOT NULL REFERENCES topics,name text NOT NULL,origin text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(), UNIQUE(topic_id,name)
);
CREATE TABLE reference_items (
    set_id bigint NOT NULL REFERENCES reference_sets, item_key text NOT NULL, title text NOT NULL,
    venue text NOT NULL, year integer NOT NULL, link text NOT NULL, ids jsonb NOT NULL, expected jsonb NOT NULL, reason text NOT NULL,
    PRIMARY KEY(set_id,item_key)
);
CREATE TABLE reference_runs (
    id bigint PRIMARY KEY,set_id bigint NOT NULL REFERENCES reference_sets,checked_at timestamptz NOT NULL DEFAULT now(),
    filters jsonb NOT NULL, totals jsonb NOT NULL
);
INSERT INTO source_slots(source,spacing_ms) VALUES('history',1);
CREATE INDEX observations_link ON source_observations(link) WHERE link<>'';
CREATE INDEX papers_lower_title ON papers(lower(title));
