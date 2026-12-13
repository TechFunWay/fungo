# Fungo 需求登记

> 规则：编号 `REQ-FUNGO-YYYYMMDD-NNN` 按提出日期分配，**不可复用**；取消/暂缓保留编号并改状态。
> 「来源」写清是谁提出、原话或场景；「证据」写可复现的命令、测试名、截图或链接。
> 状态口径：`已发布`（有 tag）/ `已完成未发版`（main 上）/ `进行中` / `暂缓` / `取消`。
> 本文是需求状态的唯一真源；具体改了什么见 [changes.md](changes.md) 与根 [CHANGELOG.md](../CHANGELOG.md)。

## 总表

| 编号 | 提出 | 需求摘要 | 状态 | 对应能力 | 版本 / 提交 |
|---|---|---|---|---|---|
| REQ-FUNGO-20261113-001 | 2026-11-13 | 把 smallgo 框架层抽成独立公共库，新应用改用依赖 | 已发布 | 基线 21 包、身份注入、清单前置 | v0.0.1–v0.0.2 |
| REQ-FUNGO-20261115-001 | 2026-11-15 | 应用元数据单一真源 + fnpack 全目录派生 | 已发布 | `core/manifest`、`cmd/gen-manifest` | v0.0.3–v0.0.4 |
| REQ-FUNGO-20261120-001 | 2026-11-20 | 逐格权限引擎（角色默认 + 成员覆盖） | 已发布 | `core/authz` | v0.0.5 |
| REQ-FUNGO-20261130-001 | 2026-11-30 | M0 积木内核件与 v0.0.6 发布 | 已发布 | space/eventbus/notify/recurrence/ical/cryptfield | v0.0.6 |
| REQ-FUNGO-20261211-001 | 2026-12-11 | 全应用约定下沉：双入口、守护、业务配置、整目录备份、就绪门禁 | 已完成未发版 | `core/server/config/daemon/businessconfig/backup` | 2143663、4c542df |
| REQ-FUNGO-20261211-002 | 2026-12-11 | M2+ 六件：引用、时间线、搜索、权限模板、空间、模块协议 | 已完成未发版 | refuri/timeline/search/authz/space/apps | 4c542df |
| REQ-FUNGO-20261212-001 | 2026-12-12 | 按需装配 + 数据库驱动层（SQLite/MySQL/PG） | 已完成未发版 | feature/preset/dbdriver | 904ef9c → b4fa245 |
| REQ-FUNGO-20261212-002 | 2026-12-12 | 表元数据注册表 + 跨库迁移引擎与界面 API | 已完成未发版 | model/migrate/dbmigrate | a42fa70、0d76226 |
| REQ-FUNGO-20261213-001 | 2026-12-13 | P0 起仓必备：通知六渠道、上传档位、安全头、XLSX/导入、异步任务 | 已完成未发版 | notify/upload/middleware/xlsx/importer/task | ee22417、9aefe9e |
| REQ-FUNGO-20261213-002 | 2026-12-13 | P1 业务增强：幂等、金额分位、分享令牌、审核状态机 | 已完成未发版 | idempotency/money/share/review | 3d7477f、2fe9d5c、ec4e0cd、6e1f8c2 |
| REQ-FUNGO-20261213-003 | 2026-12-13 | 前端组件库：表格/分页/表单/指标卡等 | 已完成未发版 | `web/vue` 8 个新模板 | fd89334 |
| REQ-FUNGO-20261213-004 | 2026-12-13 | P2 治理件：维护模式、图片缩放、回收站、文件清理 | 已完成未发版 | maintenance/imagex/trash/filegc | c145ef8、7d96927、7e8d91c |
| REQ-FUNGO-20261213-005 | 2026-12-13 | 用户与权限做成一个模块（角色=岗位） | 已完成未发版 | iam/attachment/csvx/zipx + UserPermission | dc1aa0b、81310f4 |
| REQ-FUNGO-20261213-006 | 2026-12-13 | 继续补齐：农历、标签、AI、DOCX、日期时间/抽屉 | 已完成未发版 | lunar/tag/ai/docx + 4 个前端件 | 5dfd911 |
| REQ-FUNGO-20261213-007 | 2026-12-13 | 仓库需要文档目录，记录功能/需求/变更以便追溯 | 已完成未发版 | `fungo/docs/` 四份文档 | 13789ea |

## 明细

### REQ-FUNGO-20261113-001 抽基线为独立公共库

- **来源**：用户 2026-11-13 定调——9 个框架实例各存一份，改一处要改 9 遍，「太费劲」。
- **结论**：新建 `fungo` 独立库；smallgo 与 9 个存量应用不迁移；新应用 `go get`。
- **范围**：基线框架 22 文件；新增 `version.Identity` 去掉端口/库名/仓库硬编码。
- **证据**：`go build ./...`、`go test ./...`；真实消费者 `go get` 后接口实测（CHANGELOG v0.0.1 小节）。
- **状态**：已发布 v0.0.1 / v0.0.2。

### REQ-FUNGO-20261115-001 清单真源与 fnpack 派生

- **来源**：家族「包名 6 处同步」痛点；用户要求元数据只声明一次。
- **结论**：`appmanifest.json` 为唯一真源，`cmd/gen-manifest` 派生 VERSION / app.json / fnpack 17 件；`-check` 进门禁。
- **证据**：`make golden` 金样逐字节对照；`internal/manifest` 测试；CHANGELOG v0.0.3/v0.0.4。
- **状态**：已发布。

### REQ-FUNGO-20261120-001 逐格权限引擎

- **来源**：用药管理 2026-11-14 的家庭成员分工差异，三档角色不够用。
- **结论**：能力矩阵「模块:动作」，角色给默认、成员可显式覆盖；空串跟随默认、`[]` 零权限、脏数据不锁人。
- **证据**：`core/authz` 测试与 61 断言验收记录；CHANGELOG v0.0.5。
- **状态**：已发布。

### REQ-FUNGO-20261130-001 M0 积木内核与 v0.0.6

- **来源**：家庭系统规划 M0 出口。
- **范围**：`space` / `eventbus` / `notify` / `recurrence` / `ical` / `cryptfield`，模块装配运行面，迁移分域。
- **证据**：v0.0.6 tag；公网 `go get` 实测；coredemo 验收。
- **状态**：已发布。

### REQ-FUNGO-20261211-001 全应用约定下沉

- **来源**：用户要求「先完善底座，按全应用约定下沉」。
- **范围**：飞牛双入口、启动就绪门禁、`core/daemon`、`core/businessconfig`、整目录数据包、脚手架发行工具链。
- **口径**：双入口 opt-in，只给一版前端时保持旧行为；就绪必须读健康体 `code:0`+`status:"ok"`。
- **证据**：CHANGELOG「未发布（拟 v0.0.7）」；`core/server/dual_entry_test.go`、`core/manifest/fnpack_lifecycle_test.go`；脚手架生成 demoapp 端到端。
- **状态**：已完成未发版。

### REQ-FUNGO-20261211-002 M2+ 六件

- **来源**：familyhub/个人系统规划里反复要的跨模块能力。
- **范围**：`refuri` 实体引用、`timeline` 时间线、`search` 全局搜索、`authz` 权限模板、`space` 当前空间、`apps` 依赖/事件/任务声明。
- **证据**：全量 `-race` 测试；真实生成应用 demom2 端到端；CHANGELOG 第五、六节。
- **状态**：已完成未发版。

### REQ-FUNGO-20261212-001 按需装配与驱动层

- **来源**：用户要求「换数据库不改业务代码」「一个仓库放全部件但要按需」。
- **范围**：`kit/` → `core/`、`core/feature` 注册表、`preset/standard`、`core/dbdriver` 三驱动、方言门禁。
- **口径**：未知驱动绝不兜底；物理快照能力缺失必须如实报 false；`preset/` 纳入治理。
- **证据**：三库真机验证；`make boundary`；CHANGELOG 第三批。
- **状态**：已完成未发版。

### REQ-FUNGO-20261212-002 表元数据与跨库迁移

- **来源**：备份校验、迁移计划、诊断各写一份表清单导致漂移。
- **范围**：`core/model` 注册表、`core/migrate` 引擎、`/api/migrate/*`、`cmd/dbmigrate`、`preset/dbswitch`。
- **证据**：19003 实例把 SQLite 全库迁进 PG16；双真库集成测试；coredemo 迁移面板。
- **状态**：已完成未发版。

### REQ-FUNGO-20261213-001 P0 起仓必备

- **来源**：对照 15 个 89 段应用的共性缺口（通知只有站内/Webhook、上传只有图片档、异步导出各写一份）。
- **范围**：notify 六渠道、upload 三档 + 单文件上限、安全响应头、xlsx/importer、task 异步任务。
- **证据**：`go test ./core/notify/ ./core/upload/ ./core/xlsx/ ./core/importer/ ./core/task/` 与 `-race`；CHANGELOG 第四批。
- **状态**：已完成未发版。

### REQ-FUNGO-20261213-002 P1 业务增强

- **来源**：重复提交、金额精度、公开分享、审核流转四类业务重复实现。
- **范围**：`idempotency`、`money`、`share`、`review`。
- **证据**：各包单测（回放/409、分摊合计相等、限次/撤销、非法流转）；CHANGELOG 第四批。
- **状态**：已完成未发版。

### REQ-FUNGO-20261213-003 前端组件库

- **来源**：确认弹窗/Toast/Modal 在 10 个仓库各存一份；列表页重复写表格分页。
- **范围**：`PageHeader`、`StatCard`、`EmptyState`、`FormField`、`TextField`、`SelectField`、`Pagination`、`DataTable`。
- **证据**：真实 Vite 预览 + 1440/375 截图；`make test-web` 102 项；`check-web-conventions` 0 命中。
- **状态**：已完成未发版。

### REQ-FUNGO-20261213-004 P2 治理件

- **来源**：备份/升级期间业务请求、图片缩略图、误删恢复、附件孤儿文件四类运维缺口。
- **范围**：`maintenance`、`imagex`、`trash`、`filegc`。
- **证据**：各包单测（503 放行/拦截、解压炸弹、恢复/清空/保留期、越界路径/退避）；CHANGELOG 第四批。
- **状态**：已完成未发版。

### REQ-FUNGO-20261213-005 用户与权限模块

- **原始需求**（用户，2026-12-13）：「用户权限那块，做成一个模块（注册、登录、用户管理、权限管理，权限包括角色和用户，角色就是岗位吧）」。
- **结论**：
  - 注册、登录、退出、改密、飞牛身份、用户增删改密仍由 `core/user`（不复制第二份账号体系）；
  - 新增 `core/iam` 负责岗位（角色）CRUD、用户-岗位多对多、用户级权限覆盖、有效权限解析与中间件；
  - 判定顺序：全局管理员 → 用户覆盖 → 岗位并集 → authz 角色默认；
  - 前端 `UserPermission.vue` 覆盖用户/岗位/岗位权限/用户单独权限。
- **范围**：`iam_roles`、`iam_user_roles`、`iam_user_caps` 三张表；`/api/iam/*`；同批补 `attachment`、`csvx`、`zipx`。
- **证据**：
  - `go test ./core/iam/ ./core/attachment/ ./core/csvx/ ./core/zipx/` 与 `-race`；
  - 无头浏览器真实点击 6 项（建岗位、勾权限、分配、删除在用被拒、解绑后删除、重复编码报错）
    与 7 项（用户单独权限的跟随/单独/回显/恢复）；
  - 桌面 1440、手机 375 截图自审，无 JS 报错、`scrollWidth == clientWidth`；
  - `make web-check` 30 文件 0 命中。
- **提交**：`dc1aa0b`（后端）、`81310f4`（用户级覆盖 UI）。
- **状态**：已完成未发版。

### REQ-FUNGO-20261213-006 继续补齐农历/标签/AI/DOCX/前端

- **来源**：用户 2026-12-13「继续做啊，别剩了，每次都说还剩什么」。
- **范围**：
  - `lunar`（复用提醒应用 lunar-go 数据源）、`tag`（通用标签）、`ai`（OpenAI 兼容文本/视觉）、`docx`（读取 + 占位符填充）；
  - 前端 `DateField`、`TimeField`、`Drawer`，`web/vue` 到 18 个；
  - `DataTable` 操作列对齐修复。
- **证据**：四包单测与 `-race`；组件页 1440/375 截图；`make web-check` 30 文件 0 命中；CHANGELOG 第七批。
- **提交**：`5dfd911`。
- **状态**：已完成未发版。

### REQ-FUNGO-20261213-007 文档目录与追溯体系

- **原始需求**（用户，2026-12-13）：「仓库需要有个文档目录，记录功能列表，需求列表，变更记录等，以便后期还追溯」。
- **结论**：新建 `fungo/docs/`：`README.md`（索引与维护规则）、`features.md`（能力清单）、
  `requirements.md`（本文件）、`changes.md`（变更索引）、`decisions.md`（架构决策）。
- **口径**：变更正文仍以根 `CHANGELOG.md` 为准，`changes.md` 只做索引；需求状态只在本文件维护。
- **证据**：文档自查（包数 59、清单与 `make boundary` 一致）；根 README / AGENTS 已加入口。
- **提交**：`13789ea`（见 [changes.md](changes.md)）。
- **状态**：已完成未发版。

## 新需求模板

```markdown
### REQ-FUNGO-YYYYMMDD-NNN 一句话标题

- **来源**：谁在什么场景提出；尽量保留原话。
- **结论**：做/不做/怎么做；与其他模块的边界。
- **范围**：涉及哪些件、表、接口、前端件。
- **兼容**：默认行为是否变化；旧数据/旧配置/旧备份如何处理。
- **验收**：可复现的命令、测试名或截图路径。
- **提交**：commit hash（完成后回填）。
- **状态**：进行中 / 已完成未发版 / 已发布 / 暂缓 / 取消。
```
