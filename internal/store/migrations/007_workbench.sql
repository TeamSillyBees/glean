CREATE TABLE user_paper_states (
    user_id bigint NOT NULL REFERENCES users, paper_id bigint NOT NULL REFERENCES papers,
    reading text NOT NULL CHECK(reading IN ('未读','在读','已读','已隐藏')),
    tags text[] NOT NULL DEFAULT '{}', updated_at timestamptz NOT NULL, PRIMARY KEY(user_id,paper_id)
);
CREATE TABLE user_saved_views (
    user_id bigint NOT NULL REFERENCES users, name text NOT NULL, filters jsonb NOT NULL,
    updated_at timestamptz NOT NULL, PRIMARY KEY(user_id,name)
);
ALTER TABLE venues ADD COLUMN ccf text, ADD COLUMN jif numeric, ADD COLUMN metric_source text, ADD COLUMN metric_year integer;
CREATE INDEX papers_publication ON papers(published DESC,id DESC) WHERE merged_into IS NULL;
CREATE INDEX papers_changes ON papers(changed_at DESC,id DESC) WHERE changed_at IS NOT NULL;
CREATE INDEX memberships_status ON topic_memberships(topic_id,inclusion_status,paper_id);

CREATE VIEW workbench_rows AS SELECT m.*,t.slug,p.title,p.published,p.canonical_venue,p.changed_at,p.fields,p.search_tsv,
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
