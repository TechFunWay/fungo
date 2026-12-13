# Fungo 变更索引

> 这是**索引**，不是变更正文。正文（背景、口径、验证细节）以根 [CHANGELOG.md](../CHANGELOG.md) 为准；
> 需求状态见 [requirements.md](requirements.md)；能力清单见 [features.md](features.md)。
> 每次提交后在这里追加一行，写清「哪一天、哪个需求、改了哪些件、提交范围」。

## 未发布（拟 v0.0.7）

| 日期 | 需求 | 变更摘要 | 提交 | 状态 |
|---|---|---|---|---|
| 2026-12-13 | REQ-FUNGO-20261213-007 | 新建 `docs/`：功能清单、需求登记、变更索引、架构决策 | `13789ea` | 已完成 |
| 2026-12-13 | REQ-FUNGO-20261213-006 | `lunar` / `tag` / `ai` / `docx`；前端 DateField、TimeField、Drawer；DataTable 操作列对齐 | `5dfd911` | 已完成 |
| 2026-12-13 | REQ-FUNGO-20261213-005 | `iam` / `attachment` / `csvx` / `zipx`；用户权限管理页与用户级权限覆盖 | `dc1aa0b`、`81310f4` | 已完成 |
| 2026-12-13 | REQ-FUNGO-20261213-004 | `maintenance` / `imagex` / `trash` / `filegc` | `c145ef8`、`7d96927`、`7e8d91c` | 已完成 |
| 2026-12-13 | REQ-FUNGO-20261213-003 | 前端 8 个新模板（PageHeader/StatCard/EmptyState/FormField/TextField/SelectField/Pagination/DataTable） | `fd89334` | 已完成 |
| 2026-12-13 | REQ-FUNGO-20261213-002 | `idempotency` / `money` / `share` / `review` | `3d7477f`、`2fe9d5c`、`ec4e0cd`、`6e1f8c2` | 已完成 |
| 2026-12-13 | REQ-FUNGO-20261213-001 | 通知六渠道、上传三档与安全头、`xlsx` / `importer`、`task` | `ee22417`、`9aefe9e` | 已完成 |
| 2026-12-13 | 工程 | 仓库与模块路径改名 `appforge` → `fungo`；CI 统一走内网 Gitea | `fce796f`、`c7c0d6e` | 已完成 |
| 2026-12-12 | REQ-FUNGO-20261212-002 | `model` 表元数据、`migrate` 跨库迁移、`cmd/dbmigrate`、`preset/dbswitch` | `a42fa70`、`0d76226` | 已完成 |
| 2026-12-12 | REQ-FUNGO-20261212-001 | `kit/` → `core/`、`feature` 按需装配、`dbdriver` 三驱动、治理门禁 | `904ef9c` → `e157320` | 已完成 |
| 2026-12-11 | REQ-FUNGO-20261211-002 | M2+ 六件：refuri/timeline/search/authz 模板/space/apps | `4c542df` | 已完成 |
| 2026-12-11 | REQ-FUNGO-20261211-001 | 双入口、就绪门禁、`daemon`、`businessconfig`、整目录备份、脚手架工具链 | `2143663`、`4c542df` | 已完成 |

## 已发布

| 版本 | 日期 | 变更摘要 | 需求 |
|---|---|---|---|
| v0.0.6 | 2026-11-30 | 六件积木内核 + 模块装配运行面 + 迁移分域 | REQ-FUNGO-20261130-001 |
| v0.0.5 | 2026-11-20 | 逐格权限引擎 | REQ-FUNGO-20261120-001 |
| v0.0.4 | 2026-11-15 | fnpack 全目录派生 | REQ-FUNGO-20261115-001 |
| v0.0.3 | 2026-11-15 | 应用清单单一真源 | REQ-FUNGO-20261115-001 |
| v0.0.2 | 2026-11-13 | 脚手架业务路由挂认证组 | REQ-FUNGO-20261113-001 |
| v0.0.1 | 2026-11-13 | 首个可用底座（压成单一根提交） | REQ-FUNGO-20261113-001 |

## 变更登记模板

```markdown
| YYYY-MM-DD | REQ-FUNGO-YYYYMMDD-NNN | 一句话说明改了哪些件 | `commit` | 已完成 / 已发布 |
```

提交备注格式见根 [AGENTS.md](../AGENTS.md)：`类型(Fungo)：中文备注`，类型恰好两个汉字。
