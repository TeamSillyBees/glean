# Glean

Glean 是面向研究者的领域论文追踪工作台。重构要让研究者在同一处跟进新作、回溯旧文、组合筛选条件，并核对不同出处的书目信息。遇到一篇本应出现的论文，读者应能查出它漏在了哪里。

本分支是重构起点，目前只包含文档。

- [核心需求与验收场景](docs/core-requirements.md)说明研究者怎样追踪一个领域，以及如何用具体论文检验结果。
- [重构路线图](docs/roadmap.md)列出首轮要交付的功能，以及哪些后续工作取决于实际发现的漏项。

## 重构时要接续的旧数据

旧版 Git 仓库保存了三个主题共 39,495 条论文与主题的关联。同一篇论文可以属于多个主题。历史书目按主题保留了原始条目编号。核对这批数据时可查阅[书目分片与清单](https://github.com/TeamSillyBees/glean/tree/8ddb86164e7f84bd9b263245f7d3b15e51a6ad4c/data/baselines)和[旧版导入说明](https://github.com/TeamSillyBees/glean/blob/8ddb86164e7f84bd9b263245f7d3b15e51a6ad4c/docs/guides/baseline.md)。

已分享的论文链接、后续采集的来源记录、用户的阅读状态、各主题的审核决定和人工书目纠错也要接续。迁移时需在旧数据库的副本中核对论文 ID 和这些记录。表结构和保存规则见[旧版数据库迁移](https://github.com/TeamSillyBees/glean/tree/8ddb86164e7f84bd9b263245f7d3b15e51a6ad4c/db/migrations)和[旧版管理说明](https://github.com/TeamSillyBees/glean/blob/8ddb86164e7f84bd9b263245f7d3b15e51a6ad4c/docs/guides/management.md)。

清理前的完整代码、数据文件和文档保存在[提交 `8ddb861`](https://github.com/TeamSillyBees/glean/tree/8ddb86164e7f84bd9b263245f7d3b15e51a6ad4c)。本地也可用 `git show 8ddb861:docs/guides/baseline.md` 查阅当时的导入说明。
