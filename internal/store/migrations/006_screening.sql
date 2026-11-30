ALTER TABLE topics ADD COLUMN jev_threshold real NOT NULL DEFAULT 0.97 CHECK (jev_threshold BETWEEN 0 AND 1);
ALTER TABLE topic_memberships ADD COLUMN review jsonb NOT NULL DEFAULT '{}',
    ADD COLUMN machine jsonb NOT NULL DEFAULT '{}',
    ADD COLUMN manual boolean NOT NULL DEFAULT false,
    ADD COLUMN discovery_mode text NOT NULL DEFAULT 'backfill';
ALTER TABLE papers ADD COLUMN sources text[] NOT NULL DEFAULT '{}',
    ADD COLUMN canonical_venue text NOT NULL DEFAULT '', ADD COLUMN publication_status text NOT NULL DEFAULT '待核';
CREATE INDEX papers_published ON papers(published DESC,id DESC);
CREATE INDEX papers_changed ON papers(changed_at DESC,id DESC) WHERE changed_at IS NOT NULL;
CREATE TABLE screening_jobs (
    topic_id bigint NOT NULL REFERENCES topics, paper_id bigint NOT NULL REFERENCES papers,
    stage text NOT NULL DEFAULT 'L1', status text NOT NULL DEFAULT 'queued',
    claim_id bigint, available_at timestamptz NOT NULL DEFAULT now(), attempts int NOT NULL DEFAULT 0,
    last_error text NOT NULL DEFAULT '', claim bigint, PRIMARY KEY(topic_id,paper_id)
);
CREATE INDEX screening_due ON screening_jobs(available_at,paper_id) WHERE status IN ('queued','running','waiting');
CREATE TABLE screening_evaluations (
    id bigint PRIMARY KEY, topic_id bigint NOT NULL REFERENCES topics, paper_id bigint NOT NULL REFERENCES papers,
    stage text NOT NULL, model text NOT NULL, schema_version text NOT NULL,
    result jsonb NOT NULL, created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX screening_history ON screening_evaluations(paper_id,topic_id,id DESC);
CREATE TABLE adjudication_cards (
    topic_id bigint NOT NULL REFERENCES topics, paper_id bigint NOT NULL REFERENCES papers,
    recommendation jsonb NOT NULL, resolved boolean NOT NULL DEFAULT false,
    PRIMARY KEY(topic_id,paper_id)
);
CREATE TABLE human_decisions (
    id bigint PRIMARY KEY, topic_id bigint NOT NULL REFERENCES topics, paper_id bigint NOT NULL REFERENCES papers,
    user_id bigint NOT NULL REFERENCES users, result jsonb NOT NULL, reason text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE field_resolutions (
    id bigint PRIMARY KEY, paper_id bigint NOT NULL REFERENCES papers, user_id bigint NOT NULL REFERENCES users,
    field text NOT NULL, value jsonb NOT NULL, reason text NOT NULL, created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX resolutions_latest ON field_resolutions(paper_id,field,id DESC);
CREATE TABLE model_usage (
    provider text NOT NULL, mode text NOT NULL, day date NOT NULL, calls int NOT NULL DEFAULT 0,
    reserved bigint NOT NULL DEFAULT 0, PRIMARY KEY(provider,mode,day)
);
CREATE TABLE model_rate (provider text PRIMARY KEY, next_call timestamptz NOT NULL);
CREATE FUNCTION glean_queue_screen() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO screening_jobs(topic_id,paper_id) VALUES(NEW.topic_id,NEW.paper_id) ON CONFLICT DO NOTHING;
    RETURN NEW;
END $$;
CREATE TRIGGER screen_new_membership AFTER INSERT ON topic_memberships FOR EACH ROW EXECUTE FUNCTION glean_queue_screen();
INSERT INTO screening_jobs(topic_id,paper_id) SELECT topic_id,paper_id FROM topic_memberships;
ALTER FUNCTION glean_refresh_paper(bigint) RENAME TO glean_refresh_sources;
CREATE FUNCTION glean_refresh_paper(pid bigint) RETURNS void LANGUAGE plpgsql AS $$
DECLARE fixes jsonb;
BEGIN
    PERFORM glean_refresh_sources(pid);
    SELECT jsonb_object_agg(field,value) INTO fixes FROM
        (SELECT DISTINCT ON (field) field,value FROM field_resolutions WHERE paper_id=pid ORDER BY field,id DESC) f;
    UPDATE papers SET fields=fields || coalesce(fixes,'{}'),
        sources=ARRAY(SELECT DISTINCT source FROM source_observations WHERE paper_id=pid ORDER BY source)
        WHERE id=pid;
    UPDATE papers p SET canonical_venue=coalesce(fixes->>'venue',(
        SELECT v.name FROM source_observations o JOIN crawl_hits h ON h.observation_id=o.id
        JOIN crawl_checkpoints c ON c.id=h.checkpoint_id JOIN venues v ON v.id=c.venue_id
        WHERE o.paper_id=pid ORDER BY o.source_rank,v.id LIMIT 1),p.venue),
        publication_status=CASE WHEN p.fields ? 'print_date' THEN '正式见刊'
          WHEN p.fields ? 'online_date' THEN '在线发表'
          WHEN lower(p.venue)='arxiv' OR p.fields ? 'preprint_date' THEN '预印本'
          WHEN 'openreview'=ANY(p.sources) AND p.published='' THEN '已录用未出版'
          WHEN p.venue<>'' AND p.published<>'' THEN '正式见刊' ELSE '待核' END
        WHERE p.id=pid;
END $$;
UPDATE source_observations SET source_rank=1 WHERE source='pubmed';
SELECT glean_refresh_paper(id) FROM papers WHERE merged_into IS NULL;

UPDATE topics SET facet_schema=$config${
  "version": "2026-11.1",
  "dimensions": [
    {
      "key": "dir",
      "label": "构建/应用方向",
      "description": "区分 LLM/Agent 用于知识构建与治理、图谱用于增强 LLM，或两者兼有。",
      "multiSelect": false,
      "pendingValue": "作用方向待核",
      "options": [
        { "value": "LLM → 知识构建与治理" },
        { "value": "图谱 → LLM 应用" },
        { "value": "构建与图上应用兼有" },
        { "value": "综述与方法评测" },
        { "value": "非 LLM 知识构建方法" },
        { "value": "非知识工程／其他应用" },
        { "value": "作用方向待核" }
      ]
    },
    {
      "key": "task",
      "label": "技术任务",
      "description": "论文实际解决的知识工程或图上应用任务，支持多选。",
      "multiSelect": true,
      "searchable": true,
      "pendingValue": "待核",
      "groups": [
        {
          "label": "知识获取、构建与治理",
          "options": [
            "知识抽取", "KG 构建", "结构化知识表示", "实体对齐", "验证纠错",
            "本体工程", "KG 补全", "知识融合", "增量更新", "规则归纳"
          ]
        },
        {
          "label": "图上能力与下游协同",
          "options": [
            "基于图的推理与生成", "基于图的预测与推荐", "基于图的检索增强",
            "基于图的模型训练", "基于图的工具编排", "其他下游应用"
          ]
        },
        {
          "label": "评测、对照与待核",
          "options": ["知识工程评测", "非知识工程任务", "待核"]
        }
      ]
    },
    {
      "key": "llm_role",
      "label": "LLM 角色",
      "description": "大语言模型或智能体在方法中所处的实际位置。",
      "multiSelect": false,
      "pendingValue": "待核",
      "options": [
        { "value": "核心算法" },
        { "value": "子模块" },
        { "value": "辅助工具" },
        { "value": "仅下游使用" },
        { "value": "评测对象／对照" },
        { "value": "无实质使用" },
        { "value": "不适用（综述）" },
        { "value": "待核" }
      ]
    },
    {
      "key": "medical",
      "label": "医学关联",
      "description": "方法、数据集或实验是否涉及生物医学或临床知识场景。",
      "multiSelect": false,
      "pendingValue": "待核",
      "options": [
        { "value": "是" },
        { "value": "否" },
        { "value": "未见明确实证" },
        { "value": "待核" }
      ]
    }
  ]
}$config$ WHERE slug='llm-agent';
