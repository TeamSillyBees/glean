# Glean 架构、全量走查漏斗与数据模型设计

本文档落地[核心需求](core-requirements.md)对应的技术方案，服务于首轮 `LLM / Agent 知识工程` 全量走查工作台及后续多学科主题扩展。交付阶段划分见[重构路线图](roadmap.md)。

## 架构选型与模块划分

面向“10+ 开放文献源按各自限流并发抓取与断点续跑”以及“数万至数十万篇论文在十余个多选维度下毫秒级组合筛选与实时分组计数”的性能要求，系统采用精简、易部署的单体多角色架构：

- **后端、采集器与 CLI（Go）**：单一二进制按子命令运行 Web API、后台常驻任务器（采集与模型调度）和 CLI 运维命令。利用 Go 轻量协程与源级令牌桶管理高并发多源采集、流式解析大体积会议目录 XML/JSON，内存占用低、故障恢复直接。
- **主存储、检索引擎与任务队列（PostgreSQL 16）**：正规关系表承载主题、文献身份、多源观察、评估记录与用户数据；利用数组与 JSONB 的 **GIN 倒排索引**及 `tsvector` 全文检索索引实现高速多维组合筛选与实时计数；利用事务与 `FOR UPDATE SKIP LOCKED` 构建持久化任务队列和断点进度表，不引入 Redis，减少运维依赖。
- **前端工作台（React + TypeScript + Tailwind + Radix + TanStack Query）**：延续桌面长阅读与手机适配布局，内置浏览器本地存储适配层（IndexedDB / localStorage），使未登录读者可直接保存阅读状态、个人标签与保存视图，登录后无缝提示合并至账号。

```mermaid
flowchart LR
    Sources["多源开放采集池 (DBLP/ACL/OpenReview/Crossref/OpenAlex/S2/PubMed/EPMC/arXiv/bioRxiv/medRxiv/Unpaywall)"] --> Collector["Go 并发采集器 (源级限流与断点续跑)"]
    Collector --> Identity["身份归并引擎 (仅按显式标识链 + 版本关联 + 冲突优先级)"]
    Identity --> L1["L1: 零成本学科与载体分流"]
    L1 -->|纯跨界学科| Ledger["走查过滤台账 (可抽查回看)"]
    L1 -->|目标载体整卷与领域候选| L2["L2: Jev 低成本校准初筛"]
    L2 -->|高置信明确非主题| OutScope["明确非主题 (已审保留可抽查)"]
    L2 -->|相关 / 邻近 / 低置信度| L3["L3: gpt-6.1-terra 精判与全维打标"]
    L3 -->|摘要不足定性| OA["自动补拉合法公开正文 (arXiv/PMC/ACL/Unpaywall)"]
    OA --> L3
    L3 -->|结论明确| Catalog["双层通用筛选目录 (PG16 GIN 实时聚合)"]
    L3 -->|无公开正文或边界冲突| L4["L4: 生成方向性裁决建议卡 -> 人工一键裁决"]
    L4 --> Catalog
    Catalog --> Audit["参照书目查漏面板 (发现找回率 + 纳排一致率)"]
```

## 全量走查、多源整合与四步判读机制

### 1. 三条发现路径与采集边界

1. **重点载体整卷走查（Venue Scan）**：对主题登记的重点会议（通过 DBLP 会议卷、ACL Anthology 卷、OpenReview venue）和核心期刊（通过 Crossref / OpenAlex 按 ISSN 查卷期）**不加关键词过滤**，逐卷全量拉取所有条目进入走查流程，消除上游关键词漏检。
2. **多源宽口检索与预印本目录**。各主题保存按来源编写的检索式。PubMed 按日回溯或补查更新，超限时把剩余 PMID 区间和页内偏移存入游标。Europe PMC 分别按 `FIRST_PDATE` 和 `UPDATE_DATE` 翻页。bioRxiv、medRxiv 的公开日期目录返回当日各学科的初稿与修订，由各主题独立判读。
3. **引文线索补漏（Citation Snowballing，预留表结构）**：围绕种子论文与领域综述拉取参考文献与被引列表，复用同一身份归并与判读入口。

采集器严格限定在公开 API、开放目录 XML/OAI-PMH、会议官方目录导入与合法开放获取链接范围内，**绝不绕过付费墙、登录墙或人机验证码抓取商业出版商详情页**。每个采集任务按`(topic_id, source, path_kind, scope_key)`持久化游标与覆盖水位，遇到 `429` 或网络中断时记录退避时间与断点页码，恢复时从中断页续跑；近期增量窗口保留重叠天数以应对上游延迟索引。

### 2. 跨源身份图谱与字段冲突裁决

- **显式标识合并**：每条来源观察提取规范化后的 `DOI`、`PMID`、`PMCID`、`arXiv ID`（去版本号为主干标识，版本号单存）、`DBLP key`、`OpenReview ID`、`OpenAlex ID`、`S2 Paper ID`。仅当两条记录共享有效主标识时归入同一出版条目（`papers`）；当标识指向相互矛盾的出版物时转入冲突隔离；仅题名高度相似但无共享标识的记录不自动合并，在 `paper_relations` 中标为 `suspected_duplicate` 供人工核对。
- **预印本与正式版关联**。bioRxiv、medRxiv 的 DOI 标识预印本，各版本及其公开日期保留在来源观察中。汇总书目采用最高版本的题录和已观察到的最早公开日期。来源的 `published` DOI、Europe PMC 的发表关联、Crossref 的 `relation` 等可指向另一出版条目。两端被采到后可双向跳转。
- **字段展示优先级**：所有原始字段完整保存在 `source_observations`。展示层汇总（`papers` 与 `field_resolutions`）按以下优先级选取默认值，并在详情页并列列出各来源原值与直达链接：
  1. 维护者人工裁决或书目纠错（保留理由与操作记录）；
  2. 出版方与官方会议目录（Crossref、ACL Anthology、OpenReview、PubMed）；
  3. 综合学术聚合索引（OpenAlex、Semantic Scholar、DBLP、Europe PMC）；
  4. 摘要缺失时按多源互补填充，同时标注摘要来源与完整度；若同级别权威源在发表日期等关键字段上出现实质分歧，标记 `has_field_conflict = true` 供筛选与人工核对。

### 3. 四步高性价比判读流水线与配额保护

- **L1 学科与载体分流**。本主题整卷或 ISSN 命中直接进入 L2。LLM / Agent 的宽口记录仅在各来源给出的学科全部属于配置在代码中的无关物理分支时提前排除。两个生物医学主题和自建主题均进入各自的 Jev 初筛。L1 的判定、原因和来源类目写入该主题的 `screening_evaluations`，可在「全部走查」打开详情核对。[L1 判读](../internal/screen/worker.go)
- **L2 `Jev` 低成本校准初筛**：复用 System One 概率校准问答协议（传入标题、摘要、载体与主题判别口径，校验返回的选项概率分布、置信度 `confidence` 与信息充分度）。当 `明确非主题` 概率达到主题配置阈值（如高置信度阈值可按参照书目校准）时，直接写入`明确非主题`结束流程，省去大模型调用开销；其余相关、邻近或低置信度条目流向 L3。
- **L3 `gpt-6.1-terra` 深度精判与按需正文复判**：通过 OpenAI 兼容结构化 JSON 输出协议，一次调用产出：收录状态、论文类型、全部主题专属维度值（按该主题维度配置严格校验枚举值，无法判定项显式输出 `待核`）、中文对照题名、简明核心方法要点，以及 `needs_fulltext` 标记与需核查问题。当 `needs_fulltext = true` 时，后台自动尝试经 arXiv / PMC / ACL Anthology PDF / Unpaywall 获取合法开放正文（提取方法与实验段），再发起一次 `gpt-6.1-terra` 复判。
- **L4 方向性裁决建议卡与人工裁决**。需要补正文、复判后主题边界仍存疑，或分轨、载体分歧影响纳排时，`gpt-6.1-terra` 给出建议收录状态与维度值、正反判断依据、原文摘录句、需要核查的章节与官方链接。待人工处理的建议存入 `adjudication_cards`。普通书目日期分歧在详情逐字段纠正。维护者可采纳或修改建议，人工决定独立存表。
- **密钥与费用保护**：`Jev` 与 `gpt-6.1-terra` 的接口地址、模型标识和环境变量密钥名由服务端配置注入，绝不落库或写入日志。数据库共享维护调用次数、预留 token 与速率上限；触及配额上限时任务自动进入等待状态并保留断点，调整配额后可原地续跑。

## 核心数据表与索引设计

所有业务表从零设计，不引入旧版历史包袱。主键统一使用 `bigint`（服务端生成有序雪花 ID，JSON 以字符串传输避免前端精度丢失），禁用隐式数据库级联删除，通过服务层事务保证一致性。

| 分组 | 核心表 | 职责与关键字段 |
| --- | --- | --- |
| **主题与载体** | `topics`、`topic_sources`、`venues` | `topics` 存主题名称、说明、默认回溯起点、**专属维度配置 JSONB** 与筛选口径版本；`topic_sources` 存该主题启用的数据源、目标会议卷清单、期刊 ISSN 清单及宽口检索式；`venues` 维护标准会议/期刊名、别名、ISSN、DBLP 前缀、CCF 等级、JIF 数值/年份及出处。 |
| **文献与多源观察** | `papers`、`paper_identifiers`、`paper_relations`、`source_observations`、`field_resolutions` | `papers` 存原题、作者、摘要、标准载体、分轨、三类日期、发表状态和分歧字段。中文译题和核验深度随主题保存在 `topic_memberships.review`。`paper_identifiers` 按标识去重，`paper_relations` 记录版本关联，`source_observations` 留存来源原值与获取时间，`field_resolutions` 保存人工书目纠错历史。 |
| **主题纳排与裁决** | `topic_memberships`、`screening_evaluations`、`adjudication_cards` | `topic_memberships` 存一篇论文在某主题下的当前投影：公共枚举列（`inclusion_status`、`publication_status`、`venue_scope`、`paper_type`、`verification_depth`、`source_count`、`has_conflict`）、**专属维度键值数组 `facet_tags text[]`**、首次发现时间、人工裁决标记；`screening_evaluations` 记录 L1/L2/L3 每次评估的模型版本、概率/置信度与原始结构化输出；`adjudication_cards` 存待人工裁决的方向性建议卡及处理状态。 |
| **走查调度与断点** | `crawl_checkpoints`、`jobs` | `crawl_checkpoints` 按`(topic_id, source, path_kind, scope_key)`记录覆盖起止、分页游标、完成状态与最近失败原因；`jobs` 为 PostgreSQL 持久化队列（`queue`、`status`、`run_after`、`attempts`、`payload`），工作协程用 `SELECT ... FOR UPDATE SKIP LOCKED` 并发领取采集、正文提取与模型判读任务。 |
| **参照查漏** | `reference_sets`、`reference_items`、`reference_runs` | 按主题保存参照项、标识与预期分类。报表根据本主题独立采集命中计算找回、归因和维度分母，可保存同条件汇总供下次比较。 |
| **账号与个人状态** | `users`、`sessions`、`user_paper_states`、`user_saved_views` | `users` 区分 `reader` 与 `maintainer` 两级角色；`sessions` 存 HttpOnly Cookie 服务端会话；`user_paper_states` 存账号级阅读状态（未读/在读/已读/已隐藏）与个人标签数组；`user_saved_views` 存个人保存的组合筛选视图。 |

### 高性能多维筛选与实时计数策略

- **核心投影表直查**：列表查询与左侧筛选计数直接命中 `topic_memberships`（关联轻量 `papers` 排序列），避免每次翻页实时聚合 `source_observations` 和 `screening_evaluations`。
- **倒排与复合索引**：
  - 在 `topic_memberships(topic_id, inclusion_status, published_date DESC, id DESC)` 等高频组合上建 B-Tree 索引，保证默认浏览与翻页走索引扫描；
  - 将某篇论文在当前主题下的所有公共与专属筛选值统一投影为规范键值数组 `facet_tags text[]`（如 `['dir:LLM → 知识构建与治理', 'task:知识抽取', 'task:本体工程', 'llm_role:核心算法', 'medical:是']`），建立 **GIN 倒排索引**。同维度多选（或）编译为 `facet_tags && ARRAY[...]`，跨维度交集（且）由多个 `AND` 条件组合，排除项使用 `NOT (facet_tags && ARRAY[...])`，在数十万条规模下依然可快速过滤并支持动态分组计数；
  - `papers.search_tsv` 索引原题、摘要与作者。原题和当前主题的 `topic_memberships.review->>'title_zh'` 分别使用 `pg_trgm` GIN 索引支持片段检索。疑似同题按 `lower(title)` 查询，显式标识有独立索引。

## 双层筛选模型与 LLM / Agent 知识工程配置结构

第一层 6 组公共筛选项（`收录状态`、`发表状态与日期`、`期刊/会议范围与载体`、`论文类型`、`核验深度与来源`、`个人阅读与个人标签`）由系统统一建模与渲染。第二层领域专属维度由 `topics.facet_schema` 声明，一份配置同时控制前端筛选侧栏渲染（含 `?` 判别说明、选项搜索、二级分组与实时去重计数）与 `gpt-6.1-terra` 输出结构校验，每个维度自动附加 `待核` 选项。

首轮 `LLM / Agent 知识工程` 的专属维度配置结构如下：

```json
{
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
}
```

未登录读者的个人阅读状态、个人自由标签与保存视图通过前端存储适配层读写浏览器本地存储（IndexedDB / localStorage），与后端 API 使用同一套筛选查询模型；一旦登录并检测到本地有未同步记录，界面弹出一次性导入提示，经用户确认后按更新时间合并进 `user_paper_states` 与 `user_saved_views`。

## 跨主题书目、判读与查漏

每个主题独立保存采集检查点。`shared_crawl_pages` 按提供数据的检查点保存各页观察 ID。来源、范围、模式、复查批次及分页位置相同的卷和预印本目录可逐页复用。Crossref 和 OpenAlex 采用临时游标，只有最后一页或已完整保存的整个窗口可复用。整窗复制一次写入接收主题的命中、成员、页数与记录数。任务在领取时区分本地复制和网络读取，只有网络读取会占用 `source_slots` 并推进请求间隔。「从首页重读」让本轮任务重新向上游读取，下一轮定期复查仍可复用相应批次的数据。

论文、显式标识、来源原值和人工书目纠错按论文保存。首次加入主题会创建该主题的 L1 任务。各来源最新观察的学科取并集，新增跨学科分类会更新共享书目。此前仅因学科被分流的论文，后来命中本主题目标卷期时也会重新进入 L1。书目更新只让尚未人工作出结论的主题成员重新排队。机器判读、建议卡和人工决定都携带主题与论文两个 ID。维护者创建主题时，`POST /api/topics` 校验标识、回溯起点、Jev 阈值和维度枚举。[主题接口](../internal/boot/workbench.go) · [目录页复用](../internal/store/shared_pages.go)

历史参照按主题从 `8ddb861` 固定分片读取，归一标识后用 PostgreSQL `COPY` 写入。Europe PMC 链接沿用采集端的 `来源/编号`，MED 与 PMC 记录另取 PMID 或 PMCID。生物医学预印本链接可补入去版本号的 DOI，已给出正式版 DOI 的条目保留正式版标识。报表先按 ISSN、其次按完整刊名或别名识别期刊，再按载体、卷与年份汇总检查点。仅在本主题有独立采集命中的论文参与找回统计。纳排、专属维度和待核值的口径见[历史参照说明](../README.md#历史数据与参照检验集)。

## 后续体验升级预留设计

首轮聚焦核心走查、筛选、核对与查漏闭环，但数据表与接口已为以下进阶体验做好预留，避免后续返工：

1. **全键盘极速裁决台**：`adjudication_cards` 独立存有推荐结论、正反依据与原文高亮句，后续可直接叠加双栏分屏裁决视图（`J/K` 切篇、数字键一键采纳建议或改判、右侧对照展示公开正文片段与多源原值），无需改动后端模型流程。
2. **维度演进后的局部增量重标**。`screening_evaluations` 记录每次判读所用的维度版本和模型版本。保存新的 `facet_schema.version` 会在同一事务内将本主题已通过初筛且仍需机器判读的条目重新排入 L3。人工决定与明确排除的条目保留。
3. **综述参考文献一键转查漏集与引文补漏**：`reference_sets` 与 `paper_relations` 均按统一标识模型设计，后续可直接支持粘贴一篇领域综述的 DOI 或 BibTeX，自动拉取其参考文献生成参照查漏集，并将未收录的引用论文一键送入走查队列。
