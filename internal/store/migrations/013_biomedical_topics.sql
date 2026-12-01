-- 8ddb861: archived topic vocabulary and world-model display taxonomy.
ALTER TABLE topics ADD COLUMN screening_rule text NOT NULL DEFAULT '';
WITH seeds(n,slug,name,since,threshold,rule,schema) AS (VALUES
(1,'biomed-ai','生物医学 AI','2025-01-01',0.97,'研究 AI 在生命科学、医学中的实质作用。正式纳入要求期刊 JIF > 10 或 CCF A 主会正式全文。',
'{
  "version": "2026-12.1",
  "dimensions": [
    {
      "key": "biomedical_domains",
      "label": "生物医学领域",
      "description": "论文实际研究的数据、对象或应用场景。",
      "multiSelect": true,
      "pendingValue": "待核",
      "options": [
        { "value": "患者诊疗与疾病过程" },
        { "value": "组织器官与医学影像" },
        { "value": "分子与药物" },
        { "value": "细胞与多组学" },
        { "value": "医疗工作流与设备" },
        { "value": "非生物医学" },
        { "value": "公共卫生与流行病学" },
        { "value": "跨尺度/综合" },
        { "value": "待核" }
      ]
    },
    {
      "key": "ai_methods",
      "label": "AI 方法",
      "description": "论文实际使用的方法，可多选。",
      "multiSelect": true,
      "pendingValue": "其他/待核",
      "options": [
        { "value": "深度神经网络" },
        { "value": "传统机器学习" },
        { "value": "多模态与基础模型" },
        { "value": "LLM/Agent" },
        { "value": "生成模型" },
        { "value": "Transformer与注意力" },
        { "value": "卷积神经网络" },
        { "value": "因果与可解释AI" },
        { "value": "图神经网络" },
        { "value": "物理机制约束AI" },
        { "value": "强化学习" },
        { "value": "支持向量机" },
        { "value": "集成学习" },
        { "value": "神经架构搜索" },
        { "value": "机器学习" },
        { "value": "逻辑回归" },
        { "value": "对比学习" },
        { "value": "深度学习" },
        { "value": "蛋白质语言模型" },
        { "value": "储备池计算" },
        { "value": "元学习" },
        { "value": "k近邻" },
        { "value": "目标检测" },
        { "value": "可解释AI" },
        { "value": "无监督学习" },
        { "value": "概率神经网络" },
        { "value": "循环神经网络" },
        { "value": "进化算法" },
        { "value": "遗传算法" },
        { "value": "神经网络" },
        { "value": "Transformer" },
        { "value": "状态空间模型" },
        { "value": "联邦学习" },
        { "value": "脉冲神经网络" },
        { "value": "贝叶斯优化" },
        { "value": "PandaOmics靶点优先排序" },
        { "value": "自注意力" },
        { "value": "XGBoost" },
        { "value": "ElasticNet" },
        { "value": "符号回归" },
        { "value": "图神经网络（概念）" },
        { "value": "循环神经网络（概念）" },
        { "value": "基础模型" },
        { "value": "层次聚类" },
        { "value": "随机森林" },
        { "value": "多模态融合（规划）" },
        { "value": "其他/待核" }
      ]
    },
    {
      "key": "technical_tasks",
      "label": "技术任务",
      "description": "研究要解决的问题，可同时涉及多项任务。",
      "multiSelect": true,
      "pendingValue": "其他/待核",
      "options": [
        { "value": "预测与预后" },
        { "value": "识别与诊断" },
        { "value": "评测与资源" },
        { "value": "分割与重建" },
        { "value": "表征与整合" },
        { "value": "生成与设计" },
        { "value": "模型解释与可信性" },
        { "value": "决策与规划" },
        { "value": "动力学与模拟" },
        { "value": "检索问答与交互" },
        { "value": "因果与干预" },
        { "value": "其他/待核" }
      ]
    },
    {
      "key": "ai_leadership",
      "label": "AI 主导程度",
      "description": "区分 AI 主导研究、辅助分析及未使用。",
      "multiSelect": false,
      "pendingValue": "待核",
      "options": [
        { "value": "主导" },
        { "value": "辅助" },
        { "value": "无" },
        { "value": "主题主导但非原创方法/应用评估或方法综述" },
        { "value": "待核" }
      ]
    }
  ]
}'),
(2,'biomed-worldmodel','生物医学世界模型','2025-01-01',0.97,'研究生物医学系统的状态表示、转移与可交互预测，区分静态预测与邻近方法。正式纳入要求期刊 JIF ≥ 4 或 CCF A/B/C 主会正式全文。',
'{
  "version": "2026-12.1",
  "dimensions": [
    {
      "key": "scale",
      "label": "研究尺度",
      "description": "模型描述的生物医学对象及尺度。",
      "multiSelect": true,
      "pendingValue": "领域待核",
      "options": [
        { "value": "分子、蛋白质与基因调控" },
        { "value": "细胞与多组学" },
        { "value": "组织、器官与生理" },
        { "value": "患者、疾病与人群" },
        { "value": "临床行动与医疗决策" },
        { "value": "跨尺度与综合生物系统" },
        { "value": "非生物医学与通用方法" },
        { "value": "领域待核" }
      ]
    },
    {
      "key": "tasks",
      "label": "研究任务",
      "description": "区分动态建模、干预预测、评测及相邻任务。",
      "multiSelect": true,
      "pendingValue": "任务待核",
      "options": [
        { "value": "状态建模、模拟与轨迹" },
        { "value": "干预响应与效应估计" },
        { "value": "规划控制与策略优化" },
        { "value": "构象采样与分子模拟" },
        { "value": "机制网络与因果推断" },
        { "value": "结构性质与生成设计" },
        { "value": "组学与生物功能分析" },
        { "value": "诊断分层与临床预测" },
        { "value": "影像感知与信号处理" },
        { "value": "语言知识与多模态任务" },
        { "value": "表征学习与泛化优化" },
        { "value": "数据资源与模型评测" },
        { "value": "综述观点与方法框架" },
        { "value": "数学计算与工程分析" },
        { "value": "任务待核" }
      ]
    },
    {
      "key": "roles",
      "label": "模型职责",
      "description": "模型在状态表示、转移模拟或条件响应预测中承担的职责。",
      "multiSelect": true,
      "pendingValue": "职责待核",
      "options": [
        { "value": "状态转移与动态模拟" },
        { "value": "干预与条件响应预测" },
        { "value": "状态表征与采样支撑" },
        { "value": "综述、基准与框架" },
        { "value": "邻近任务与静态指标" },
        { "value": "职责待核" }
      ]
    }
  ]
}')
)
INSERT INTO topics(id,slug,name,backfill_from,jev_threshold,screening_rule,facet_schema)
SELECT (SELECT greatest(100,max(id)) FROM topics)+n,slug,name,since::date,threshold,rule,schema::jsonb FROM seeds
ON CONFLICT(slug) DO NOTHING;

INSERT INTO source_slots(source,spacing_ms) VALUES ('biorxiv',1000),('medrxiv',1000)
ON CONFLICT(source) DO NOTHING;
ALTER TABLE topic_sources DROP CONSTRAINT topic_sources_path_kind_check;
ALTER TABLE topic_sources ADD CHECK (path_kind IN ('query','issn','volume','doi','oai','feed'));
ALTER TABLE topic_sources ADD CHECK ((path_kind='feed') = (source IN ('biorxiv','medrxiv'))
    AND (path_kind<>'feed' OR (selector='*' AND update_clock='published' AND venue_id IS NULL)));

INSERT INTO topic_sources(topic_id,source,path_kind,selector,update_clock)
SELECT t.id,src,'feed','*','published' FROM topics t CROSS JOIN (VALUES ('biorxiv'),('medrxiv')) s(src)
WHERE t.slug IN ('biomed-ai','biomed-worldmodel') ON CONFLICT DO NOTHING;

-- Methods and application terms from the historical monitor/search plans.
WITH plans(slug,methods,domains) AS (VALUES
    ('biomed-ai',ARRAY['artificial intelligence','machine learning','deep learning','foundation model','neural network','graph neural network','reinforcement learning','generative model','diffusion model','transformer','self-supervised','representation learning','random forest','gradient boosting','support vector machine']::text[],ARRAY['biomedical','medicine','clinical','biology','medical','patient','disease','cancer','drug','protein','molecular','cell','cellular','genomic','omics','tissue','organ','physiological','neuroscience','brain','imaging','radiology','pathology']::text[]),
    ('biomed-worldmodel',ARRAY['world model','digital twin','virtual cell','generative simulation','JEPA','joint embedding predictive','state transition','perturbation prediction','perturbation response','cell state','latent dynamics','dynamics model','dynamical model','molecular dynamics','cellular simulation','counterfactual simulation','foundation model']::text[],ARRAY['biomedical','biological','biology','clinical','medicine','medical','cell','cellular','protein','molecular','genomic','omics','drug','tissue','organ','physiological','neuroscience','brain','patient']::text[])
), terms AS (
    SELECT id AS topic_id,source,
        (SELECT string_agg(replace(pattern,'TERM',word),' OR ') FROM unnest(methods) word) model_terms,
        (SELECT string_agg(replace(pattern,'TERM',word),' OR ') FROM unnest(domains) word) domain_terms
    FROM plans JOIN topics USING(slug)
    CROSS JOIN (VALUES ('pubmed','"TERM"[tiab]'),('europepmc','TITLE_ABS:"TERM"'),('openalex','"TERM"'),('arxiv','all:"TERM"')) src(source,pattern))
INSERT INTO topic_sources(topic_id,source,path_kind,selector,update_clock)
SELECT topic_id,source,'query','('||model_terms||') AND ('||domain_terms||')',
    CASE WHEN source='openalex' THEN 'published' ELSE 'updated' END FROM terms ON CONFLICT DO NOTHING;

ALTER TABLE user_saved_views ADD COLUMN topic_id bigint NOT NULL DEFAULT 1 REFERENCES topics;
ALTER TABLE user_saved_views DROP CONSTRAINT user_saved_views_pkey;
ALTER TABLE user_saved_views ADD PRIMARY KEY(user_id,topic_id,name);

UPDATE jobs j SET status='queued',attempts=0,last_error='',run_after=now()
FROM crawl_checkpoints c WHERE c.id=j.checkpoint_id AND c.source='pubmed' AND j.status='failed'
    AND j.last_error='PubMed 单次检索超过 9,999 条，请拆分日期范围';
