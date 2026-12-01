# Glean

Glean 是面向研究者的领域论文全量走查与持续追踪工作台。重构聚焦同一领域下的全量覆盖与长期追踪：并行推进重点载体整卷走查与多源宽口检索、跨源核对书目与版本关联、通过分级模型与带建议的人工裁决完成高性价比纳排打标，并提供跨领域通用的双层多维组合筛选；未登录即可浏览与本地保存个人阅读记录，登录后同步至账号。遇到一篇本应出现的论文，读者和维护者应能查出它漏在哪个环节。

工作台内置 LLM / Agent 知识工程、生物医学 AI 和生物医学世界模型三个研究主题。论文书目和来源原值共享，每个主题有自己的采集范围、判读结果和参照书目。产品目标与核对场景见以下文档。

- [核心需求与验收场景](docs/core-requirements.md)：以 `LLM / Agent 知识工程` 为首轮主领域，说明研究者如何全量追踪一个领域、如何筛选与跨源核对，以及如何用参照书目核验找回率与分类一致性。
- [架构、走查漏斗与数据模型](docs/architecture.md)：说明 Go + PostgreSQL 16 + React/TypeScript 技术选型、多源采集与四步判读流水线、核心数据表与 GIN 索引、双层筛选引擎配置结构以及后续体验升级预留。
- [重构路线图与体验规划](docs/roadmap.md)：列出首轮 P0 的递进交付模块，以及 P1 的多学科扩展、引文补漏和交互升级方向。

## 启动采集

使用 Go 1.26+、PostgreSQL 16 和支持 Vite 的 Node.js 22.12+。在仓库根目录运行命令。设置 `GLEAN_DATABASE_URL` 指向专用数据库，例如 `postgres://glean@127.0.0.1:5432/glean?sslmode=disable`。密码从本机 PostgreSQL 密码文件或运行环境读取。

```powershell
go run ./cmd/glean migrate
npm ci --prefix web
npm run build --prefix web
$env:GLEAN_NODE_ID = '11'
go run ./cmd/glean plan -source acl -selector 2025.acl-short -from 2025-01-01 -to 2025-12-31
go run ./cmd/glean worker -once
go run ./cmd/glean serve
```

在浏览器打开 [本机工作台](http://127.0.0.1:8080)。可直接查论文、核对各来源、添加个人标签和保存视图。登录后可把本机记录合并到账号，同一记录保留较新的修改。开发时也可运行 `npm run dev --prefix web`，前端会把 API 请求转发给本机 8080 端口的 Go 服务。

每个同时运行的写入进程应使用独立的 `GLEAN_NODE_ID`（0–1023）。用 `account -name 名称 -role maintainer` 建立维护者，`-role reader` 建立读者。密码至少 12 个字符，通过 `GLEAN_ACCOUNT_PASSWORD` 提供。PowerShell 7 中可以隐藏输入。

```powershell
$env:GLEAN_ACCOUNT_PASSWORD = Read-Host -MaskInput '新账号密码'
try { go run ./cmd/glean account -name curator -role maintainer }
finally { Remove-Item Env:GLEAN_ACCOUNT_PASSWORD }
```

### 走查与断页恢复

工作台顶部可展开「采集覆盖」，按来源和载体查看已完成任务涉及的时段、无命中任务数和中断数。点击中断提示可直接查看待补任务。维护者可在「采集覆盖」安排回溯或增量，暂停任务，或从已保存的下一页续跑。退避中的任务也可立即恢复排队，实际请求仍遵守该来源的共享间隔和 `Retry-After`。游标过期时可从该范围首页重读。在另一个终端运行常驻 worker。网页和 CLI 使用同一份队列。

```powershell
$env:GLEAN_NODE_ID = '12'
go run ./cmd/glean plan -mode backfill
go run ./cmd/glean plan -mode incremental
go run ./cmd/glean worker -workers 4
```

- 默认回溯从主题起点 `2025-01-01` 到今天。每日可再次执行 `plan -mode incremental`。两个模式共享来源请求间隔，轮流处理已经打开的分页。
- Crossref 按索引更新时间查近期补录，ISSN 整刊与宽口检索分开。宽口检索组合模型与知识工程词组。Crossref 的书目相关性排序可能返回只匹配部分词的条目。`query_allowances` 默认给回溯和增量每天分别保留 200 和 100 次宽口查询，到次日 UTC 自动续页。
- OpenAlex 普通访问与 Semantic Scholar 的批量检索按发表日期查询。每日默认增量同时复查最近七天和一个轮换的历史月份，早发表、晚入索引的论文可以在历史月份轮到时补入。OpenAlex 具备更新时间筛选权限时可将其配置改为 `updated`。可设置 `GLEAN_OPENALEX_KEY`、`GLEAN_S2_KEY` 和联系邮箱 `GLEAN_CONTACT_EMAIL`。[OpenAlex 筛选说明](https://help.openalex.org/api/filtering/)
- arXiv 回溯按提交时间，增量按 `lastUpdatedDate` 从新到旧读取。已跟踪预印本另按 OAI-PMH 元数据更新时间检查后补 DOI。预印本与正式版分别保留题录，标识关联后可双向跳转。[arXiv 收割协议](https://info.arxiv.org/help/oa/index.html)
- ACL Anthology 取官方卷 XML，DBLP 按目录偏移、OpenReview 按录用 `venueid` 和固定排序的整数 `offset` 翻页。已完成的会议卷按月复查，会重看上一年的会议卷。尚未发布的卷在采集覆盖中单列为「待发布复查」，任务明细显示下次复查时间，默认间隔一天。[OpenReview API v2](https://docs.openreview.net/reference/api-v2/openapi-definition)
- 两个生物医学主题均启用 PubMed、Europe PMC、bioRxiv 和 medRxiv。可用 `go run ./cmd/glean plan -topic biomed-ai -source pubmed -from 2025-04-01 -to 2025-04-07` 安排回溯。PubMed 按日检索，若某个窗口超过 9,999 条，按互不重叠的 PMID 区间细分并保存翻页位置。Europe PMC 回溯按首次发表日期，增量按更新日期。
- bioRxiv、medRxiv 按公开日期目录翻页，同一 DOI 的修订保留版本号和各次公开日期。详情展示已采到的最早公开日期，并用该日期核对其他来源的预印本首发日。正式版 DOI 用于关联独立的出版记录。按来源所给许可决定是否展示摘要。取得可复用许可和官方 JATS 地址时才尝试提取正文。[bioRxiv / medRxiv API](https://api.biorxiv.org/)
- 两个主题遇到相同的卷、ISSN 窗口或预印本目录时，可从本地复制已采记录。Crossref 和 OpenAlex 的多页期刊窗口读完且每页均已完整入库后才可整窗复用。复制期间仍可处理该来源的其他网络请求，已有的退避时间继续有效。「从首页重读」会重新向来源读取该范围。
- Unpaywall 只对已发现的 DOI 寻找开放获取链接，需要真实的 `GLEAN_CONTACT_EMAIL`。
- 进度中的记录数是来源返回量。论文列表按显式标识归并，每篇只计一次。同题名且缺共享标识的条目可以分别核对。大卷分批入库，中途退出后已写入部分可浏览，恢复时按标识重读。个别异常记录单独保留，覆盖面板显示异常数。限流、空卷与成功走查零条有不同状态。
- `status`、`papers`、`show 论文ID`、`pause 任务ID` 和 `resume [-restart] 任务ID` 可在终端使用。只读接口包括 `GET /api/checkpoints`、`GET /api/papers` 和 `GET /api/papers/{id}`。旧调用可继续按 `before` 翻页，筛选接口返回的游标包含排序值与 ID，可独立于上一页的末条记录继续查询。

生物医学 AI 的期刊门槛为 JIF > 10，会议为 CCF A 主会正式全文。世界模型的期刊门槛为 JIF ≥ 4，会议为 CCF A/B/C 主会正式全文。两个主题初始 Jev 阈值均为 0.97。历史字典中仅用于发现、缺指标或指标年份的载体保留相应空值。[主题与检索式](internal/store/migrations/013_biomedical_topics.sql) · [期刊、会议与指标出处](internal/store/migrations/014_biomedical_venues.sql)

LLM / Agent 来源见[初始配置](internal/store/migrations/002_llm_agent.sql)和[扩展配置](internal/store/migrations/004_sources.sql)。详情保留作者、明确标识、各来源原值、许可与获取时间。公开摘要带出处。arXiv 的描述性元数据许可涵盖摘要，ACL 的近年自办会议使用其公布的 CC BY 条款，第三方会议须依据实际授权。[arXiv API 条款](https://info.arxiv.org/help/api/tou.html) · [ACL 材料许可](https://aclanthology.org/faq/)

### 分级判读与人工纠错

`screen` 独立消费数据库中的判读队列。L1 将整卷与 ISSN 条目送入初筛，对带明确无关学科的宽口条目记录分流原因。L2 校验 Jev 的选择、概率分布、置信度与信息充分度；只有高度确定且信息充分的排除结论可以跳过 L3。L3 使用主题的同一份枚举配置校验打标结果。需要补正文时尝试 arXiv、Europe PMC、ACL 或 Unpaywall 的公开地址，截取供复判的文本。PDF 提取需在 PATH 中提供 Poppler 的 `pdftotext`，或安装可由 `python`（Windows）或 `python3` 运行的 `pypdf`。正文缺失或复判仍有争议的条目保留建议、正反依据、核查章节与直达链接。

在服务端为两种提供方分别设置以下配置。Jev 的 URL 指向 System One 问答端点，Terra 的 URL 指向兼容的 chat completions 端点。所有模型地址、标识和密钥均来自进程环境。

| 配置 | 用途 |
| --- | --- |
| `GLEAN_JEV_URL`、`GLEAN_JEV_KEY`、`GLEAN_JEV_MODEL` | Jev 接口、密钥和模型名 |
| `GLEAN_TERRA_URL`、`GLEAN_TERRA_KEY`、`GLEAN_TERRA_MODEL` | 精判接口与密钥，模型默认 `gpt-6.1-terra` |
| 每个前缀下的 `_RPM`、`_DAILY_CALLS`、`_DAILY_TOKENS` | 必须配置正数。所有判读进程在请求前共享预留次数、速率和 token 预算。token 按请求字节数及输出余量保守预留 |
| `GLEAN_MODEL_BACKFILL_PERCENT` | 回溯占每日调用及 token 预算的比例，默认 70%，余量给增量 |

```powershell
$env:GLEAN_NODE_ID = '13'
go run ./cmd/glean screen
```

缺模型配置时判读等待，网页检索和采集可继续。修改环境配置后重启判读进程，等待中的条目会重试。在「待人工裁决」打开建议卡，可采纳或修改各项后保存。人工结论和书目纠错分别保存，来源原值仍可查看。使用非本机地址提供登录服务时启用 HTTPS，反向代理可设置 `GLEAN_COOKIE_SECURE=true`。

详情分别列出预印本公开、在线发表、正式见刊的日期，保留来源给出的年、月或日精度。载体按走查范围、标准名和别名归并。可通过「跨源信息待核」找到书目分歧，在详情纠正对应字段，最后一项分歧处理后列表标记消失。日期分歧本身不要求人工裁决。迁移会将此前标有书目冲突、机器判读已结束且建议卡仍待处理的非人工条目排入 L3，重新判断是否需要裁决。

纠正上述日期后，列表、排序、日期筛选与详情使用同一发表日期。正式出版条目优先取在线日期，其次取见刊日期。预印本取公开日期。直接纠正「发表日期」优先于这项推算。载体纠错支持字典别名，例如填写 TKDE 后即可按该期刊的 JIF 范围筛选。宽口检索只给出载体原文时，Findings、Workshop 和 Companion 等分轨也能在「特殊轨道或指标待核」中找到。

在「采集覆盖 → 主题口径与回溯起点」可编辑当前主题，或用维护者账号新建主题，再添加采集范围。更新维度版本后，本主题已通过初筛且仍需机器判读的条目重新排入 L3。两个生物医学主题将跨学科候选送入 L2。各次 L1 分流的原因可在「全部走查」的论文详情查看。

### 工作台与查漏

- 在顶栏「研究主题」切换，登录会话继续有效。每个主题分别记住上次访问时间，同一浏览器标签页还保留各主题的筛选和退回步骤。保存的视图归属创建时的主题，个人阅读状态和标签随同一篇论文跨主题共享。维护者对书目字段的纠错对各主题生效。主题链接可使用 `?topic=biomed-worldmodel`，默认打开 `llm-agent`。
- 「近期发表」「本次新发现」「版本变化」分别按发表、首次入库和版本变化时间排列。公共条件可叠加主题的方向、技术任务、LLM 角色、医学关联。同一条件的多个值取并集，不同条件取交集。可排除单项、核对待核项及去重篇数。打开保存的视图会重新查询，停留在列表时每分钟更新一次，后续采到的匹配论文会出现在结果里。
- `POST /api/search` 接收 `filters`、`limit`、`cursor`，返回 `papers`、`total`、`counts` 和下一页 `next`。例如 `{"filters":{"include":{"venue":["ACL","EMNLP"],"task":["知识抽取","本体工程"]},"from":"2025-01-01"}}`。`GET /api/papers?venue=ACL&task=知识抽取` 也支持筛选。载体指标保留历史字典的年份和出处；缺可靠数值的载体进入待核桶。
- 同组计数显示保留其他筛选条件时各选项的篇数。零结果可退回上一步。列表同时显示发表状态、论文类型和已判定的主题维度。登录后检索从账号读取个人标记，游客可随查询提交最多 5,000 条本机标记。原题和当前主题的中文译题支持片段检索，数据库迁移使用 `pg_trgm` 扩展。
- 维护者在当前主题的「参照查漏」点击「载入历史参照书目」，或在含旧 Git 对象的仓库中运行 `go run ./cmd/glean reference -topic biomed-ai`。升级后首次重新载入会在原参照集补入 Europe PMC 标识、预印本链接中的 DOI 和历史期刊 ISSN，保留已保存的报表。后续载入直接打开同一套书目。加 `-import-history` 会另外生成历史导入任务，由采集 worker 写入目录。仅有历史导入记录的论文不计入找回。
- 报表将范围外条目单列。分子只认本主题独立采集命中的论文，经明确标识或官方条目链接匹配。当前筛选隐藏的条目仍计入找回。仅题名相同的列作标识差异。会议按对应届次与卷核对，期刊按 ISSN 或名称、别名核对。只有来源走完相关卷或覆盖该年回溯范围，且相关检查点均已完成、没有异常记录时，才标记「来源未收录（已查指定卷/期）」。
- 纳排一致率只统计已独立找回、完成机器判读且有可比历史结论的论文。历史「已核相关或参考」结合发表资格判定，历史「范围外／方法对照」可对应本轮「明确非主题」或「邻近工作或方法对照」。本轮「明确非主题」只比较纳排。其余论文按主题逐维比较，双方都给出具体值才计入该维分母，任一侧含该维的待核值就跳过该维。「分类分歧」列出可比结论不同的论文。[对照计算](internal/store/compare.go)
- 报表保留历史字段供核对，零分母显示「暂无可比项」。用「复算并保存对照」保留同条件上次结果。
- 启用的 arXiv、bioRxiv、medRxiv 来源计入本主题预印本覆盖。已识别来源、尚未找回的预印本按当年的宽口采集中断情况归入「采集中断待补」或「待查」。

### 开发验证

`go test ./... -count=1`、`go vet ./...`、`go build ./cmd/glean` 和 `npm run build --prefix web` 分别检查服务与前端。设置 `GLEAN_TEST_DATABASE_URL` 指向独立 PostgreSQL 16 测试库后，集成测试在各自的临时 schema 中运行。可设置 `GLEAN_TEST_ACL_FULLTEXT=2025.acl-short.1` 验证实际开放 PDF 的下载与文字提取。判读业务测试使用本地协议响应，不需要付费密钥。

已有业务数据时，先用 `pg_dump -Fc` 创建可恢复副本，用 `pg_restore` 恢复到另一空库，在该库运行迁移并核对已有 DOI、下一页位置和来源原值。若正式迁移后需要恢复，应停止写入，将原备份恢复到新的空库，核对后再切换连接。

## 历史数据与参照检验集

本次重构从零设计干净的 PostgreSQL 表结构、多源抽取、分级纳排与筛选引擎，不背负旧版线上数据库的表结构兼容限制。

清理前的完整代码、数据分片与旧版说明保存在[提交 `8ddb861`](https://github.com/TeamSillyBees/glean/tree/8ddb86164e7f84bd9b263245f7d3b15e51a6ad4c)，其中保留了三个历史主题共 39,495 条主题成员记录（`biomed-ai`、`llm-agent`、`biomed-worldmodel`）。

三个主题默认均从 2025 年起回溯。下表按 2025–2026 年计算范围内的参照条数。

| 主题 | 历史条数 | 默认范围内 | 比较的专属维度 |
| --- | ---: | ---: | --- |
| `llm-agent` | 4,059 | 4,055 | 方向、技术任务、LLM 角色、医学关联 |
| `biomed-ai` | 31,399 | 31,398 | 生物医学领域、AI 方法、技术任务、AI 主导程度 |
| `biomed-worldmodel` | 4,037 | 4,031 | 研究尺度、研究任务、模型职责 |

生物医学 AI 的历史「范围外」结合主题判定、研究领域、文类和发表门槛拆分，信息不足时跳过纳排比较。世界模型使用历史纳排状态和当时展示的归类值。载入参照集后，机器判读结果来自本主题另行执行的判读任务。[历史字段读取](internal/store/references.go) · [对照计算](internal/store/compare.go)
- 系统另提供可选的历史记录导入工具，方便按需将旧书目灌入新库浏览。核对原始分片与字段结构可查阅[书目分片与清单](https://github.com/TeamSillyBees/glean/tree/8ddb86164e7f84bd9b263245f7d3b15e51a6ad4c/data/baselines)和[旧版导入说明](https://github.com/TeamSillyBees/glean/blob/8ddb86164e7f84bd9b263245f7d3b15e51a6ad4c/docs/guides/baseline.md)，本地也可用 `git show 8ddb861:docs/guides/baseline.md` 查看。
