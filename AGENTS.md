# Fungo（fungo）

- 定位：TechFunWay 家族的 **Go 应用底座库**，不是可部署应用；不监听端口、不打飞牛包、不发 Docker 镜像。
- 模块：`github.com/TechFunWay/fungo`，Go 1.26，公共 API 全在 `core/` 下。
- 来源：2026-11-13 从 `smallgo/server` 基线分叉（**分叉时点**数字：21 个包、7,020 非测试行；
  2026-12-13 实际为 60 个 `core/*` 包（含驱动层 4 个与迁移引擎）），除下表外代码原样保留；
  **`smallgo` 仓库本身不做任何改动**，9 个存量应用也不迁移。

## 相对 smallgo 基线的改动

| 位置 | 改动 | 原因 |
|---|---|---|
| `core/version/identity.go` | 新增 `Identity` 与 `Configure` | 库不内置应用身份：端口、网关前缀、数据库文件名、发版仓库改由应用注入 |
| `core/version/version.go` | `AppName` 默认值由 `smallgo` 改为 `fungo-app` | 同上；仍可用 ldflags 覆盖 |
| `core/config/config.go` | 三处默认值改读 `version.Ident`；帮助文案参数化 | 去掉 8900、`/app/techfunway-smallgo`、`smallgo.db` 硬编码 |
| `core/backup/backup.go` | 回退库文件名改用 `version.Ident.DBFileName()` | 同上 |
| `core/update/update.go` | `CheckURL` 由身份推导，推不出时返回空串 | 库不该假装自己有发版仓库 |
| `core/sysconfig` | `ConfigDef.DefaultFunc` + `DefaultValue()`，四处读取点改用 | **包 init() 早于应用 Configure**，`site_title` 会把占位身份写进数据库（已复现并修复） |
| `core/manifest` + `cmd/gen-manifest` | 新增（2026-11-15） | 应用清单 `appmanifest.json` 做身份与打包元数据唯一真源；VERSION / app.json / fnpack/manifest 派生 + CI 一致性门禁 |
| 2026-11-27 审查改进 | 安全、备份、统计、SSE、迁移配置、自更新与脚手架成组修复 | 依据现有应用实测与公开 API 探针；完整清单见父仓库 `docs/fungo-review-2026-11-27.md`，当前未发布 |
| `core/qrcode` | 2026-12-11 改掉「逐请求永久留存原文」：默认只存 sha256 前 8 位指纹 + 字节数 + 尺寸，原文留存改成 `qrcode_retain_content` 开关（默认关；打开后也有默认 7 天、硬上限 30 天），并按 `core/audit` 模式挂清理任务 | 仍是「怎么写业务模块」的范本，且顺手示范「留存必须有保留期」 |
| `examples/minimal` | 新增 | 演示注入身份 + 空白导入注册模块 |
| 全仓 | `gofmt -w` | 基线有 3 个文件未过 gofmt，本仓库要求为零 |

## 常用命令

```bash
export GOCACHE=/tmp/gocache GOMODCACHE=/Users/<用户名>/go/pkg/mod   # 本机 HOME 被重定向，指到真实家目录的缓存
make vet && make build && make test-race && make test-web
make golden            # fnpack 模板与线上金样逐字节对照（GOLDEN_REF=../medcare/fnpack）
make boundary          # 底座治理门禁：分层方向 / 依赖白名单 / 纯件零第三方 / 裸业务码 / 装配预算
make tidy-check        # go.mod / go.sum 与源码一致
node scripts/check-web-conventions.mjs ../<应用>/web/src   # 对某个应用前端跑家族硬约束门禁
gofmt -l core examples cmd scripts   # 必须为空
make run                     # 起 examples/minimal，默认 8080
```

## 约定

- 提交备注：全中文 `类型(Fungo)：备注`，两字类型，按父仓库 `commit-notes` 技能。
- 新增公共能力先判「业务无关吗」，无关才进 `core/`，同时更新 README 包清单与根 `CHANGELOG.md`；
  内部管理文档（功能清单 / 需求登记 / 变更索引 / 架构决策）统一放在父仓库 `docs/fungo/`，改完同步。
- 需求编号 `REQ-FUNGO-YYYYMMDD-NNN` 不可复用；取消/暂缓保留编号并在父仓库
  `docs/fungo/requirements.md` 追加状态。
- 任何默认值涉及应用身份（名字/端口/前缀/仓库）一律走 `version.Identity`，不许写死。
- **应用元数据唯一真源是 `appmanifest.json`**（`core/manifest`）：运行时 `MustParse().Inject()`，
  构建期 `cmd/gen-manifest` 派生 VERSION / app.json / fnpack/manifest。
  新字段进清单结构体与渲染器，禁止再开第四个身份声明入口。字段名大小写敏感（白名单反射生成），
  `encoding/json` 的大小写不敏感匹配已被 Parse 显式拦截。
- 默认值可能在 `Configure` 之前被读取的，一律用 `DefaultFunc` 延迟解析。
- `core/*` 导出符号遵守 semver；破坏性变更必须升主版本并在 CHANGELOG 写明迁移方法。
- 本仓库不产飞牛包；CI 做 gofmt / vet / build / `go mod tidy` 漂移检查 / **`go test -race -count=1`** /
  Windows 与 darwin、linux 交叉编译 / 前端公共模块 Node 测试 / 外网脱敏 grep 门禁。

## 依赖分层（硬规矩，新增包先对号入座）

```
T0  无内部依赖（15 件）  ai · auth · codes · cryptfield · docx · export · feature · importer · logger ·
     model · money · realtime · recurrence · refuri · version
T1  驱动能力层（9 件）   config · daemon · dbdriver（注册表 + Caps + 内省）· eventbus · manifest ·
     response · scheduler · utils · zipx
T2  驱动实现（8 件）     dbdriver/drvsqlite（默认内置）· drvmysql · drvpostgres（后两个按需空白导入）·
     csvx · imagex · lunar · upload · xlsx
T3  底座基础件（1 件）   database
T4  平台服务件（5 件）   authz · ical · middleware · security · sysconfig
T5  领域能力件（14 件）  apps · attachment · audit · captcha · filegc · idempotency · maintenance ·
     notify · review · share · space · stats · tag · trash
T6  业务与聚合件（11 件，可插拔件都在这里）  backup · businessconfig · iam · menu · migrate · qrcode ·
     search · task · timeline · update · user
T7  装配件（3 件）       server（只认 core/feature 注册表，一律不许直接 import T6 的可插拔件）·
     preset/standard · preset/dbswitch
```

（分层与实际件数以 `make boundary` 输出为准；本表 2026-12-13 与 `internal/corecheck` 对齐。）

**表由 `internal/corecheck` 用真实 import 图校验**（`make boundary` 或 `go test ./internal/...`）：
依赖必须严格向下、每个件允许引谁写死在白名单里（新增内部依赖默认拒绝，要显式登记）、
纯件不得引入任何第三方（判定口径：import 路径含点即第三方）、业务码不得裸写、
`core/server` 的件数与第三方数有预算上限。层级数字是这么算出来的，不是手拍的——
改依赖方向请先改这张表并写理由。

- **只允许上层 import 下层，禁止向上 import、禁止成环**；同层之间尽量不 import——改名与注册制改造后已经没有例外了，
  以前写在文档里的「L3 两个聚合件例外」随着 `kit/`→`core/` 一并作废。
- `core/*` 一律不许 import 任何应用仓库代码；业务示例只放 `examples/` 与 `core/qrcode`。
- 新增包先判「业务无关吗」，无关才进 `core/`，并按上表放对层级，同时更新 README 包清单。
- 违反分层等于给未来「某包毕业成独立模块仓」埋雷（父仓库口径：包→仓便宜，仓→包昂贵）。

## 发版与推送

**双远端与发版门禁全部写在 [RELEASE.md](RELEASE.md)**（2026-11-30 用户更正过：GitHub 是发版库，
非发版绝不推送；发版时在 `github/main` 上合并 Gitea 链，不许强推；已推 tag 不可移动；
发版必须同步 `scripts/new-app.sh` 的 `LIB_VERSION`）。

## 全应用约定在底座的落点（改动前先确认别破坏）

| 约定 | 底座落点 |
|---|---|
| 飞牛双入口（2026-12-07） | `core/config`（`-gateway-web-dir` + `DualEntry()`）与 `core/server`（`entryRouters`、直连剥离 `X-Trim-*`、未知 API 一律 404）；`tmpl/fnpack/cmd/main` 同时传 www 与 ui |
| 启动必须等就绪（2026-12-07） | `tmpl/fnpack/cmd/main` 的 `probe_ready`/`wait_ready`（判 `code:0`+`status:"ok"`，socket 存在不算就绪，僵尸态算已退出）；`core/daemon.WaitForHealthy`；有 `core/manifest/fnpack_lifecycle_test.go` 三条脚本级回归 |
| 交互式 setup 与守护（2026-12-09） | `core/daemon` + 脚手架 `scripts/platform/`；文件名用身份**短名**（`<短名>.config.json`），别退回包名 |
| 备份可恢复 + 整目录保护（2026-12-09；2026-12-12 补改表前自动快照） | `core/backup` 单库恢复 + bundle 数据包（逐文件 SHA256、必备表、引用核对、恢复前快照、失败回滚、启动归位）+ 件的 `BeforeMigrate` 钩子在改表前按「待执行迁移 / 结构指纹变化」自动拍快照，拍不成即拒绝启动（`backup_before_migrate` 默认开） |
| 差异化用业务配置（2026-12-10） | `core/businessconfig`（默认值 = 现有行为；PUT 只改值）；与 `core/sysconfig` 的分工见 `core/businessconfig/doc.go` |
| 跨模块引用（M2+） | `core/refuri`（`模块:实体:ID` 三段式 + 类型注册表 + 解析器），时间线与搜索的 `subject_ref`/`route` 都走它 |
| 模块装配与依赖（M2+） | `core/apps` 的 `Requires`/`Events`/`Jobs` + `Check()`（`core/server` 启动即校验）+ `Unavailable` 依赖链停用传递 |
| 权限模板（M2+） | `core/authz` 模板注册表与 `authz_templates` 落库；展开结果与手工勾选逐字节等价（`Encode`/`ParseOverride` 同一套原语） |
| 业务码分段 | `core/response` 统一登记 1001–1099 归底座，应用从 2001 起；core 包内不得再写裸字面量或硬编码业务身份词 |
| 前端硬约束（禁原生弹窗、手机紧凑、登录回车） | `web/` 纯模块 + `web/vue/` 模板 + `scripts/check-web-conventions.mjs` 门禁（应用 CI 需自行指向底座脚本） |

## 模块装配协议（M2+，新增业务模块必读）

```go
apps.Register(apps.App{
	Name:     "chores", DisplayName: "家务", RoutePrefix: "/chores",
	Summary:  "家务轮值与积分",            // 模块管理页直接展示
	Requires: []string{"space"},          // 依赖：装配顺序按它拓扑排序，依赖停用则本模块不可用
	Events: []apps.EventSpec{             // 声明对外主题，排查联动时不必翻代码
		{Topic: "chores.task.created", Publish: true, Description: "新建任务"},
	},
	Jobs: []apps.JobSpec{                 // 声明定时任务（名字与 scheduler.Job.Name 对齐）
		{Name: "chores_daily", Schedule: "每天 03:30", Description: "生成当日任务"},
	},
})
```

- 事件主题必须是 `模块.实体.动作` 三段（与表前缀、路由前缀同用一个模块 ID，设计口径「模块 ID 是单一真源」）。
- ID 重复、依赖不存在、自我依赖、成环、路由前缀冲突：`apps.Check()` 一次全报，`core/server` 启动即失败。
- 需要引用别的模块的对象时用 `core/refuri`（`chores:task:42`），不要再发明自由文本格式。
- 想让模块的行为在时间线里留痕：发事件即可（`eventbus.Publish`），底座 `core/timeline` 会镜像；
  不要自己在业务表上攒「操作历史」再各自开一个查询接口。
- 搜索的可见性回调 `Spec.Visible` 必填、全员可见要显式 `Public: true`；空间上下文用
  `space.CurrentSpaceOptional`（尽力解析），不要用会 404 的硬守卫，否则单租户应用入口被打死。
- **组织模式（2026-12-13）**：`core/space` 是组织域（组织 / 部门树 / 岗位 / 成员），业务路由挂
  `space.OrgScope`（或 `SpaceScope`），角色判断用 `space.RoleFromContext(c)`，不要依赖
  `authz.CtxRole`（组织模式用 `authz.PutCaps` 写最终能力）。有效权限按「用户覆盖 > 岗位 > 部门继承 > 组织默认」
  解析，再与组织上限取交集；组织管理员每组织唯一、超级管理员全进程唯一，变更都走移交接口。
  全局岗位（`core/iam`）只服务非组织应用，同一路由不要同时挂 `iam.Middleware` 与组织守卫。
- 数据包表档位现在住在 `core/model` 注册表：业务新增表在模块 init（或迁移时机）`model.Register`，
  提示档 `BundleAdvisory`（缺了只 WARN）；硬必备 `BundleRequired` 只留给本应用首日就该有的表——
  否则老备份包恢复会被拒。`backup.RegisterBundle*Table` 是转发注册表的兼容入口。

## 数据库驱动纪律（换库不改代码靠这几条）

- **方言字面量只许写在 `core/dbdriver/` 下**：`VACUUM INTO`、`PRAGMA`、`sqlite_master`、
  `journal_mode(`、`busy_timeout(`、`AUTOINCREMENT`、`wal_checkpoint`。
  `make boundary` 有一条 `DialectLiteralHits` 在钉（只扫代码不扫注释，避免文档里的解释被误报）。
- 唯一的例外是 `core/backup/bundle*.go`、`backup/upload.go`、`search/fts5.go`，理由写在
  `internal/corecheck` 的 `dialectExceptions` 里：前三个只在**文件型库**上可达（入口有
  `requireDatabaseFile` 的 `DatabaseFile` 能力闸），fts5 整个文件在 `//go:build sqlite_fts5` 之后。
  新驱动要支持整目录数据包，得先落 `cmd/dbmigrate` 的逻辑导出，再回来消掉这条例外。
- 件里只问能力：`database.Capable(db, func(c dbdriver.Caps) bool { return ... })`；
  **不许**写 `if driver == "mysql"`。缺能力时按功能重要性决定降级还是拒绝（备份类必须拒绝）。
- 新登记驱动要做三件事：`core/dbdriver/<名字>` 一个包（init 里 `dbdriver.Register`）、
  `Caps` 如实填（没实测过的能力一律 false，谎报比没有更坏）、在 `internal/corecheck` 治理表里
  登记层级与白名单。
- **未知驱动绝不兜底**：`-db-driver` 打错字或忘了空白导入必须报错退出。兜底成 SQLite 会把
  数据写进另一个库，事后查不清写过什么。
- **列名一律走 GORM 转义**：`key`/`value` 是 MySQL 保留字，`Where("... key = ?")` 字符串条件
  不转义（真机 1064）；反引号包列名（`Where("`key` = ?")`）在 PostgreSQL 必炸。正确写法是
  `Where(map[string]interface{}{"key": v})` 或结构体条件，GORM 按方言自动加引号。
  `make boundary` 的 `ReservedColumnHits` 在钉这条。
- **被索引的 string 列必须写 `size:`**：GORM 对无 size 的 string 建 TEXT/longtext，MySQL 报
  1170「BLOB/TEXT column used in key specification」。新增索引列先补 size 再提交。
- **索引 DDL 不许写 `IF (NOT) EXISTS`**：MySQL 8 两种都不支持；用 `db.Migrator().HasIndex(模型, 名)`
  先判再建/删。传**模型结构体**而不是表名字符串——手抄表名抄错会静默漏删（qrcode 真机踩过）。
- PG 的连接由 drvpostgres 默认补 `default_query_exec_mode=describe_exec`：pgx 缓存执行计划，
  AutoMigrate 的 DDL 会让同连接旧计划报 cached plan。不要在应用侧改这个参数，除非明白后果。
- **登录名一律 `database.NormalizeUsername` 后入库与查询**（小写+去空白，2026-12-12 定，
  未上线无存量直接改）：三家库大小写语义不同，写入侧不统一，「换库不改代码」就是空话。
  新增涉及用户名的入口必须接；按用户名查账号用 `database.FindUserByUsername`。昵称不管。
- 真库集成测试带 `//go:build integration` 标签（drvpostgres/drvmysql），无 DSN 环境变量自动跳过；
  OrbStack 起实例的一行命令在 README「数据库驱动」一节。改驱动相关代码后应带上真库跑一次。

## 表元数据纪律（core/model）

- **每张表在一处声明**：`model.Register(model.Spec{Table, Owner, Bundle, Comment})`。
  数据包必备/提示档位以注册表为准——backup 的 `RegisterBundleRequiredTable/AdvisoryTable`
  现在只是转发注册表的兼容入口（Owner 记 app）。
- 档位选择口径：`BundleRequired` 只留给「缺了就说明这不是本应用的库」的表（users、
  system_configs、业务首日表），**一旦发布不可回退**（会把老备份判成废文件）；
  底座每轮新增的表一律 `BundleAdvisory`（缺失只 WARN 不拦恢复，2026-12-11 定的教训）。
- **表名可变的件在迁移时机登记，不在 init**：如 businessconfig 的表带应用前缀，
  身份 Configure 之前拿不到最终表名——这类件把 model.Register 放在 AfterMigrate
  （businessconfig 范例见其 feature.go）；固定表名（authz_templates、timeline_events）
  放 init，件被 import 即登记、不 import 连声明都不存在（与按需装配同一原则）。
- 同表冲突登记（换 Owner 或换档位）直接 panic；同档同主重入幂等放行。
- 新增表时同步声明，别再回到「散在 backup 切片 + feature 回调 + 手抄表名」三处漂移的
  老路（qrcode 手抄错表名静默漏删索引是本轮真机教训）。
- 诊断：`GET /api/tables`（管理员）看全部声明；测试里污染性登记用
  `model.Snapshot()/Restore()` 做用例隔离（业务禁用 Restore）。

## 跨库迁移纪律（core/migrate）

- 迁移引擎只搬数据不造 DDL：目标表结构永远由应用模型 AutoMigrate 产生（结构单一真源）。
- 引擎里**不许出现方言字面量**：跨库差异全部经 `dbdriver.SchemaIntrospector` 的逻辑类型词
  （text/integer/bool/datetime/bytes/json/serial…）表达；新驱动必须实现 Columns/AllTables，
  否则迁移对它是关闭的（宁可拒绝不可猜）。
- serial 判定要同时认 pg 的 nextval 默认值与 identity 列（is_identity）——只认 nextval
  会漏掉 GORM 新版建的 identity 表，迁移后第一条插入必撞主键（真机实测）。
- MySQL 的 DATETIME 不接受零值时间：迁移后的应用插数据要写真实时间（测试数据同理），
  这是数据库的约束不是引擎的锅，文档要写明。
- 管理端点三条挂在 admin 组（前缀是 /api 本身：`/api/migrate/{drivers,plan,run}`，
  与 backups 同层）；DSN 绝不留存——不回显、不落库、不进日志，错误消息统一 redact。
- 目标非空一律拒绝；源库迁移期间被写过则该表回滚重跑——**宁可失败，不交半致数据**。
- preset/dbswitch 是「换库能力」的一行开关（migrate + 两个服务型驱动），与 preset/standard 正交；
  preset 两个包都已纳入 corecheck 治理（go list 扫 ./core/... ./preset/...，白名单登记依赖边）。
