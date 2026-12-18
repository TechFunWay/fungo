# Fungo

> 一个 Go import 就带上：账号与 JWT 登录、角色权限、空间域与成员、系统配置、审计日志、数据库备份与上传恢复、
> 版本检查与应用自更新、实时通道（SSE）、定时任务与周期规则、领域事件总线、通知中心、iCal 订阅、字段加密、
> 匿名使用统计、CSV/JSON 导出、二维码、上传、统一响应体与日志。
> 技术栈 Gin + GORM + SQLite + JWT，面向飞牛 fnOS 统一网关与 Docker 两种部署形态。

## 为什么要有它

TechFunWay 家族现有 19 个应用目录（含门户 techfunway-web 与内容库 self-media），其中 9 个是 smallgo 框架实例。它们的 `server/go.mod` 模块名至今仍是
`smallgo/server`，框架层靠**复制**分发：2026-11-13 实测，22 个框架文件（3,407 行）在 9 个仓库里各存一份，
与基线同源的代码合计约 4.9 万行，占这 9 个应用后端代码的 **47%**。改一处公共逻辑要改 9 遍，
漂移靠 `check-sync.sh` 人工比对。

Fungo 把同一批能力改成**依赖**：应用只写业务包，公共部分 `go get` 进来。它从 smallgo 基线分叉而来，
**smallgo 与 9 个存量应用一律不迁移**，新应用从这里起步。

## 快速开始

```bash
mkdir -p notes/server && cd notes/server
go mod init notes/server
go get github.com/TechFunWay/fungo@latest
```

写完 `main.go` 之后**必须先 `go mod tidy`**：库的传递依赖（Gin、GORM 等）要由它写进本应用的 `go.mod`
与 `go.sum`，否则 `go build` 会报一串 `missing go.sum entry for module providing package`。

```go
package main

import (
	_ "embed"

	"github.com/TechFunWay/fungo/core/config"
	"github.com/TechFunWay/fungo/core/manifest"
	"github.com/TechFunWay/fungo/core/server"

	_ "github.com/TechFunWay/fungo/core/qrcode" // 空白导入即注册业务模块
)

//go:embed appmanifest.json
var manifestData []byte

func main() {
	// 1. 注入应用身份：appmanifest.json 是身份与打包元数据的唯一真源，
	//    端口、网关前缀、数据库文件名、发版仓库都由它推导。
	manifest.MustParse(manifestData).Inject()
	config.LoadDotEnv(".env")
	config.Parse()
	server.Start() // 迁移、路由、日志、调度器、优雅退出都在底座里
}
```

清单旁边放一份 `CHANGELOG.md`，构建期跑一次派生器，`VERSION`、`app.json`、
`fnpack/manifest` 三份打包元数据就永远和清单一致（脚手架已在 `make build`
与 CI 里挂了 `gen-manifest -check` 门禁）：

```bash
go run github.com/TechFunWay/fungo/cmd/gen-manifest -dir . -write
```

完整可跑示例见 `examples/minimal`：

```bash
go build -o app ./examples/minimal && ./app -port 8080 -data-dir ./data
curl -s localhost:8080/api/version
```

## 包清单

| 包 | 提供什么 |
|---|---|
| `core/response` | 统一响应体 `{code, message, data}` |
| `core/config` | 启动参数与环境变量（`-port`、`-data-dir`、`-web-dir`、`-gateway-web-dir`、`-fnos-app`、`-gateway-socket`、`-gateway-prefix` 等）；前端目录自动探测与 `DualEntry()` 双入口判据 |
| `core/version` | 构建信息、应用身份（`Identity` / `Configure`）与严格 SemVer `Compare` |
| `core/manifest` | **应用清单唯一真源**：`appmanifest.json` 的解析、大小写敏感校验、身份注入与打包元数据派生；JSON/shell 分上下文转义 |
| `cmd/gen-manifest` | 构建期工具：从清单 + CHANGELOG.md 派生 `VERSION` / `app.json` 与**整个 fnpack 目录**（manifest、生命周期脚本、wizard、桌面入口、数据共享声明），`-check` 做一致性门禁 |
| `core/logger` | 文件日志、保留策略、可选同时输出终端 |
| `core/database` | GORM + SQLite（WAL、外键、单连接）、模型注册、版本化升降级、用户删除守卫与清理钩子 |
| `core/auth` | JWT 签发与校验，TTL 跟随 `login_expiry_days` |
| `core/user` | 账号、注册登录、角色、飞牛身份绑定、安全问题、首屏 `bootstrap` 聚合；**超级管理员唯一槽位、登录失败按账号+IP 锁定（可配置阈值与时长）** |
| `core/middleware` | 认证（Bearer / X-API-Key / 网关 Cookie）、限流、CORS、静态缓存头、gzip 压缩、基础安全响应头（nosniff / SAMEORIGIN / Referrer-Policy / Permissions-Policy / HTTPS 下 HSTS；CSP 留给应用按自身资源清单加） |
| `core/security` | 登录保护与安全问题 |
| `core/captcha` | **图形验证码与 OTP**：图形码 PNG + 一次性校验、邮箱/短信验证码（Sender 接口 + 内置 SMTP）、过期/尝试次数/IP 限次/目标冷却；明文不落库，只存盐 + SHA-256；**`Options.AllowedScenes` 必须显式声明允许场景（默认拒绝）** |
| `core/idempotency` | **写接口幂等键中间件**：`group.Use(idempotency.Middleware(db, ...))`；同 key 同请求回放首次响应、同 key 异请求 409、只缓存 2xx、处理中僵死自动回收、过期清理；默认只认 `Idempotency-Key` 头，未带键的请求原样放行 |
| `core/sysconfig` | 运行期配置注册表（system/user 两级作用域、六种类型：文本/开关/整数/单选/多选/JSON、中文分组、internal 键不外泄） |
| `core/authz` | 能力矩阵与逐格授权（`模块:动作`），角色默认 + 成员显式覆盖两层判定、`Require` / `RequireAll` 中间件、**权限模板**（内置跟随角色 / 零权限 / 全部，自定义可落库与跨空间克隆，`GET /api/authz/templates`） |
| `core/iam` | **用户与权限模块**：岗位（角色）CRUD、用户-岗位分配、用户级权限覆盖、有效权限解析（管理员 → 覆盖 → 岗位并集 → 角色默认）与可挂载中间件；管理面 `/api/iam/roles`、`/api/iam/users`（用户+岗位合并视图）、`/api/iam/me`。注册/登录/用户增删改密仍走 `core/user`，不重复实现 |
| `core/audit` | 操作审计与导出 |
| `core/backup` | `VACUUM INTO` 快照、可配置自动备份频率、下载删除与**本地上传恢复**；上传和恢复共用 SQLite 头、完整性与 `users` 表校验，替换失败保留原库及 WAL/SHM；**整目录数据包**（库 + uploads 等文件目录一起归档，逐文件 SHA256、必备表与引用核对、恢复前自动快照、失败逆序回滚、中断现场启动归位；默认关闭）；**结构变更前自动快照**（启动时若有待执行迁移、或库结构指纹与上次记录不一致，先拍快照再改表，拍不成拒绝启动；开关 `backup_before_migrate` 默认开） |
| `core/maintenance` | **维护模式开关**：开关落 `system_configs` 不新增表；`Middleware` 在维护期间对业务请求统一返回 503 + `Retry-After: 60`，健康检查/版本/认证/bootstrap/公开配置/维护接口与管理员默认放行；管理面 `GET/PUT /api/maintenance` |
| `core/update` | 版本检查（Gitee → GitHub 多渠道）与 fpk **自更新**（原子换装、回滚、re-exec） |
| `core/scheduler` | 定时任务（panic 恢复、启停顺序） |
| `core/realtime` | 每用户 SSE 推送（慢客户端丢弃旧帧，事件/心跳自动续期写超时） |
| `core/task` | **异步任务/导出产物框架**：任务表 + 队列 + worker、进度与取消、产物下载（按用户隔离）、重启中断恢复、过期产物清理；业务只注册 `kind` 对应的 handler 并调 `Run.Progress/WriteArtifact` |
| `core/stats` | 匿名使用统计与赞赏计数（启动/运行时双开关、业务结果校验、有限退避重试） |
| `core/upload` | 上传目录与静态服务；`-upload-profile` 三档：`image`（默认，只收图片）/ `document`（文档、表格、压缩包、音视频白名单）/ `all`（除脚本可执行外都收），`-upload-max-mb` 控单文件上限；非图片静态访问强制 `Content-Disposition: attachment` |
| `core/imagex` | **图片缩放纯工具**：`Resize` / `Thumbnail`，先 `DecodeConfig` 按像素数拦解压炸弹再解码，支持 JPEG/PNG/GIF/WebP 输入、JPEG/PNG 输出，只缩不放；缩略图上传、头像裁剪、导出图统一走它 |
| `core/attachment` | **通用附件**：`core/upload` 落盘到静态路由不服务的私有子目录（`uploads/_private`）+ 附件登记（归属/原名/大小/MIME）+ 鉴权下载与删除 + 按归属替换/清理；下载统一走 `/attachments/:id/file`；删除只删记录并返回路径，配合 `core/filegc` 延迟删文件。默认「个人附件」语义，团队共享用 `Options.Authorize` |
| `core/csvx` | **CSV 读取件**：自动识别 UTF-8 BOM、UTF-16、GB18030/GBK，输出 `[][]string` 直接接 `core/importer`；NUL 字节按二进制拒绝，默认 5 万行上限 |
| `core/zipx` | **ZIP 导出件**：流式打包（文件不整读进内存）、压缩包内条目名防越界、同名自动改名、文件数/体积上限、`ServeDownload` 一行写响应 |
| `core/utils` | 分页、CSV/JSON 导出（Excel 安全 BOM、公式注入防护、可信数值单元格与时间戳文件名） |
| `core/xlsx` | **XLSX 读写薄封装**：读成 `[][]string`、写成字节或文件；单元格统一按文本写入（`SetCellStr`）防公式注入，默认 5 万行上限。按需导入——不 import 就只多一个 `core/` 包，不进装配 |
| `core/importer` | **通用导入纯逻辑**：表头别名映射、必填/整数/小数/布尔/日期校验、自定义校验、逐行错误定位（真实表格行号 + 列名）；日期兼容常见写法与 Excel 序列号。与 `core/xlsx` 组合：`xlsx.ReadRows` → `importer.Parse` → 业务落库 |
| `core/docx` | **DOCX 读取与模板填充**：`ExtractText` 读正文段落，`Fill` 替换 `${key}`/`{{key}}` 占位符并写回新 docx；支持占位符被拆到多个文本段、页眉页脚、XML 转义，zip 部件与压缩炸弹有上限 |
| `core/ai` | **OpenAI 兼容文本/视觉客户端**：`Chat` / `Vision` / `ExtractText`，支持图片 data URL 或外链、JSON 模式、用量返回、429/5xx 退避重试；不绑定厂商 SDK，密钥不进日志 |
| `core/qrcode` | 二维码模块，同时是「怎么写一个业务模块」的范本 |
| `core/apps` | 模块注册表与装配运行面：`Setup/SetupAuth/SetupAdmin/Migrate/Shutdown` 生命周期、**依赖声明 `Requires` + 事件/任务声明 + `Check()` 装配期校验**（ID 重复、依赖缺失、成环、前缀冲突一次报全部）、按依赖拓扑排序装配与倒序关停、`GET /api/modules` 导航元数据、管理员启停端点、`DisableGuard` 404+1004（停用沿依赖链传递）、`IsDisabled` / `Unavailable` 空转检查、可选 `RootFallback` 直连根路径扩展 |
| `core/menu` | **菜单树**：`menu.Register` 在代码里声明菜单（父子、路由、图标、排序、能力键、所属模块）；`GET /api/menus` 按当前用户能力（`authz`）+ 模块可用性（`apps`）+ `menu_hidden` 配置过滤后返回，父级不可见时子树一起消失；配套前端 `web/menu.js`（`can` / `canAll`）、`menu-vue.js`（`v-can`）与 `AppNav.vue` |
| `core/space` | **组织域**：组织 ↔ 部门（树）↔ 岗位 ↔ 成员；四层权限解析（用户覆盖 > 岗位 > 部门继承 > 组织默认，并与组织上限取交集）、组织管理员唯一槽位、管理者、多组织开关、当前组织；`SpaceScope` / `OrgScope` 两层守卫第一层（非成员 404 不暴露存在性） |
| `core/eventbus` | **领域事件总线**：`module.entity.action` 三段主题、同步分发 + panic 隔离、通配订阅（时间线落库） |
| `core/notify` | **通知中心**：站内（outbox + SSE）、Webhook、SMTP、钉钉、飞书、企业微信六类渠道；配置加密、密码/密钥回显打码、偏好开关、节流合并、投递落库与重启续跑重试 |
| `core/recurrence` | **周期任务语义层**：interval/weekly/monthly/after_completion 纯函数推算（月末收敛）与每日扫描补算 |
| `core/lunar` | **农历换算**：公历 ↔ 农历、闰月、农历三十回退到月末、干支生肖年名、整月日历格子、按农历月日推算下次发生日；底层与提醒应用同一份 lunar-go 数据源，调用串行化 |
| `core/ical` | **iCalendar 订阅出站**：RFC 5545 构建器（转义、75 字节折行）、只读订阅令牌（可吊销） |
| `core/share` | **公开分享令牌**：32 字节随机令牌只存 SHA256、有效期/限次/撤销、原子使用计数、过期清理；管理面 `POST/GET/DELETE /api/shares`，HTTP 创建前必须用 `RegisterResourceAuthorizer` 登记资源归属校验（未登记失败关闭）；公开页自行调 `Resolve` 换 `Grant` |
| `core/review` | **通用审核状态机**：提交 → 待审 → 通过/驳回/撤回；驳回必须填原因，重复待审与非法流转直接拒绝；只提供 Service 函数，谁有审核权由业务决定 |
| `core/tag` | **通用标签/分类**：标签按用户隔离、名字大小写不敏感去重；对象用 `owner_type + owner_id` 挂标签，提供替换、按对象查标签、按标签反查对象、使用次数统计与颜色；路由挂在认证组 |
| `core/trash` | **通用回收站**：业务表只需有 `gorm.DeletedAt` + `ID`，在 init 里登记一个 `Kind` 就获得列取/恢复/彻底删除/按保留期自动清理；`OwnerField` 做归属过滤与越权删除拦截，`BeforeRestore`/`AfterPurge` 钩子处理级联；管理面 `GET /api/trash/kinds`、`GET /api/trash`、`POST/DELETE /api/trash/:kind/:id`、`DELETE /api/trash/:kind` |
| `core/filegc` | **文件清理 outbox**：删除记录时把附件相对路径登记进 `file_gc_items`，后台按宽限期（默认 1 小时）与退避重试再删；绝对路径与越界路径直接拒绝，文件不存在视为已达成；`RegisterJob(db, Options{Root: 上传目录})` 一处接入，与 `core/trash` 的 `AfterPurge` 组合可避免孤儿文件 |
| `core/cryptfield` | **字段加密**：AES-256-GCM，敏感列落库前 Seal、读出后 Open，域分隔防挪用 |
| `core/dbdriver` | **数据库驱动能力层**：驱动注册表、能力位（`Caps`）、元数据内省接口。默认只内置 SQLite，MySQL / PostgreSQL 靠空白导入选装；未知驱动**绝不兜底回 SQLite** |
| `core/dbdriver/drvsqlite` | SQLite 实现（默认链接）：PRAGMA 连接串、`VACUUM INTO` 快照、`wal_checkpoint`、`sqlite_master` 结构指纹与表/列/完整性内省 |
| `core/dbdriver/drvmysql` | MySQL 实现（按需）：`information_schema` 结构指纹、多写连接池、DSN 缺 `charset=utf8mb4` 直接拒绝启动；物理快照报不支持（走 mysqldump / cmd/dbmigrate） |
| `core/dbdriver/drvpostgres` | PostgreSQL 实现（按需）：`information_schema` + `pg_indexes` 结构指纹、`pg_advisory_lock` 类能力如实标注；物理快照同样报不支持 |
| `core/migrate` | **跨库迁移引擎 + 管理端点**：逐表「清空→拷贝→双向行数核对→序列重置」，界面 API（drivers/plan/run）、cmd/dbmigrate、应用内 tools 三个入口共用；类型差异全部经驱动层逻辑类型词消化 |
| `core/model` | **表元数据注册表**（纯件）：每张表在一处声明归属与数据包档位（必需/提示/不校验），备份校验、`GET /api/tables` 诊断、将来的 `cmd/dbmigrate` 都读这一份事实；重复冲突登记当场 panic |
| `core/codes` | **业务码唯一真源**（纯件，零第三方依赖）：0 与 1001–1099 归底座、应用从 2001 起；命令行与单元测试引它而不是引 `core/response`（后者带 gin） |
| `core/export` | **导出物纯逻辑**（纯件）：UTF-8 BOM、RFC 5987 下载文件名、CSV 转义与公式注入防护、时间戳文件名；`core/utils` 的 gin 封装只是它薄薄一层皮 |
| `core/money` | **金额与分位纯函数**（纯件）：金额统一用分（int64），提供远离零的四舍五入、万分比计价、按权重分摊（最大余数法，合计严格相等）、抹零到元（不抹/向下/四舍五入/向上）、解析与千分位格式化；不使用 float |
| `core/feature` | **可插拔件注册表**：件在自己的 `init()` 里登记建表/迁移后准备/挂路由/启动动作/关停；`core/server` 只认这张表，不认识任何具体件——这是单仓多包能「按需」的支点 |
| `core/refuri` |
 **实体引用 URI**：`模块:实体:ID` 三段式的解析与校验、可引用类型注册（中文名 + 路由模板）、解析器注册（把引用翻成标题与存在性）；跨模块引用不再各写自由文本 |
| `core/timeline` | **家庭时间线**：一张跨模块共用的 `timeline_events`，订阅事件总线自动镜像 + 业务显式 `Append`；`GET /api/timeline` 按空间 + 复合游标分页读取，默认关闭、按保留期自动清理 |
| `core/search` | **全局搜索**：模块注册可搜索源（表/列/可见性回调必填），底座聚合 `GET /api/search`；LIKE 第一版 + FTS5 可选后端自动降级，单源失败只降级不整单失败 |
| `core/businessconfig` | **业务配置**：应用 `RegisterDefaults` 声明开关/参数，管理页按元数据自动渲染，管理员**只改值**；六种类型（含一条配置多字段的 json）、三层回落读取、写操作留审计。差异化需求优先加配置而不是改代码（2026-12-10 全应用口径） |
| `core/daemon` | **交互式 setup 与后台守护**：`<应用> setup / start [--open] / stop / restart / status`，配置 `<短名>.config.json`（绝对路径、0600、原子写）、PID 与日志落数据目录、启动轮询 `/api/health` 就绪、停止前核对可执行文件；Unix `Setsid`、Windows `DETACHED_PROCESS`（技能 `app-setup`） |
| `core/server` | **一键装配**：迁移、调度、实时、优雅退出；中间件与框架路由挂载；**飞牛双入口**（2026-12-07 口径）——给了不同的 `-gateway-web-dir` 就自动拆成直连 TCP（只 `/api/*` + 直连前端、剥离 `X-Trim-*`、不注册飞牛专属端点）与网关 socket（只 `<前缀>/api/*` + 网关前端）两套路由，未知 API 一律 404 不回落 SPA；只给一版前端时保持旧的单路由行为 |
| `web/support-policy.js` | 无框架支持提示频次与按目标版本关闭策略（应用命名空间隔离、旧键迁移、存储失败降级） |
| `web/sse-client.js` | 无框架 SSE 流解析与可取消有限重连（任意拆包、中文、CRLF、多行 data、401/403 不重试） |
| `web/api-response.js` | 统一响应解包与错误映射：非 2xx、**HTTP 200 但回 HTML（SPA 回落）**、非法 JSON、业务码 1001–1007 全部翻成中文文案 + 动作建议（跳登录 / 提示 / 静默）；后端原始错误只进 `detail`，不直抛 UI |
| `web/app-url.js` | 网关前缀下的地址拼接 `appHref()`：`window.open("/x")` 在 `@GW@/` base 下会丢前缀（contract 2026-10-11 打印页实测坑）；支持 query/hash、外链不误加、`__FNOS_GATEWAY__` 与显式 base 两种来源 |
| `web/control-sizes.js` | 手机端紧凑口径的**常量表**（按钮/输入框/卡片/列表行/页头/底栏/徽标 + 输入框 ≥16px、热区 ≥40px、底栏 ≥44px），组件模板与门禁共用同一份数 |
| `web/vue/` | 24 个 Vue3 SFC **模板**（弹窗/Toast/登录注册/支持作者 + PageHeader / StatCard / EmptyState / FormField / TextField / SelectField / Pagination / DataTable / DateField / TimeField / Drawer / CaptchaField / OtpField + 配置/组织/用户权限管理页与 AppNav）：起仓时复制进应用 `web/src`，不是运行时依赖；统一用 `--af-*` 令牌，表格在手机端自动切卡片；带 `apiBase` 默认值的页面需同时复制 `web/api-base.js` 到 `web/src/utils/` |
| `scripts/check-web-conventions.mjs` | 前端硬约束可执行门禁：原生弹窗、认证表单缺 `type="submit"`、同表单多 submit、输入元素小字号、纯图标按钮热区不足；纯 Node 零依赖，`make web-check WEB_TARGET=../<应用>/web/src` 可对任意应用跑 |

## 数据库驱动（SQLite / MySQL / PostgreSQL）

底座的模型与查询走 GORM，**方言相关的部分全部收在 `core/dbdriver`**：连接与连接池、
一致性快照、结构指纹、表/列元数据、能力表。件里只问能力，不写 `if driver == "mysql"`。

```go
// 默认：SQLite，什么都不用改（core/database 已内置该驱动）

// 换 PostgreSQL：main.go 加一行空白导入 + 两个启动参数
import _ "github.com/TechFunWay/fungo/core/dbdriver/drvpostgres"
//   <应用> -db-driver postgres -db-dsn "host=127.0.0.1 port=5432 user=app password=… dbname=app sslmode=disable"

// 换 MySQL：同理（DSN 必须带 charset=utf8mb4，否则中文写坏，驱动会直接拒绝启动）
import _ "github.com/TechFunWay/fungo/core/dbdriver/drvmysql"
//   <应用> -db-driver mysql -db-dsn "app:pass@tcp(127.0.0.1:3306)/app?charset=utf8mb4&parseTime=True&loc=Local"
```

**忘了导入驱动时绝不退回 SQLite**（实测报错，且不会生成任何库文件）：

```
Failed to connect database: 驱动未登记：postgres（本次构建登记的驱动：sqlite）
```

能力矩阵（`Caps`，件按它降级；`GET /api/features` 之外还能用 `database.Dialect(db)` 读到）：

| 能力 | sqlite | mysql | postgres |
|---|---|---|---|
| 物理一致性快照（备份核心） | ✅ VACUUM INTO | ❌ 需 mysqldump | ❌ 需 pg_dump |
| 库是**一个文件**（整目录数据包、单库换文件恢复） | ✅ | ❌ | ❌ |
| 结构指纹（迁移前自动快照的依据） | ✅ sqlite_master（表+索引） | ✅ information_schema 列+索引 | ✅ information_schema + pg_indexes |
| 多写连接 | ❌ 单写，池子强制限 1 | ✅ | ✅ |
| 中文全文检索 | 需 `-tags sqlite_fts5` | 需 ngram 解析器 | 需 zhparser |
| 字符串比较 | 仅 ASCII 不敏感 | **默认不敏感** | **敏感** |

最后一行是换库最容易出事的地方：**同一个"用户名唯一"在三家含义不同**。底座的处理是
在写入前规范化、并让件按 `Caps.StringEquality` 显式判断；应用不许自己拼 `LOWER()`。

**真机验证（2026-12-12，OrbStack 起 PostgreSQL 16 与 MySQL 8.0）**：同一份 `examples/minimal`
二进制，只换 `-db-driver` / `-db-dsn`，SQLite / PostgreSQL / MySQL 三库全部跑通
注册、登录、中文与 emoji 读写、二维码生成、搜索、空间、业务配置、重启持久化；
备份入口在 MySQL/PG 上返回能力报错并指路逻辑导出（不是静默空包）。

真库集成测试（无环境变量自动跳过，不影响 CI）：

```bash
# 一次性起实例
docker run -d --name af-pg -e POSTGRES_PASSWORD=afpass -e POSTGRES_DB=fungo -p 5433:5432 postgres:16-alpine
docker run -d --name af-mysql -e MYSQL_ROOT_PASSWORD=afpass -e MYSQL_DATABASE=fungo \
  -e MYSQL_USER=af -e MYSQL_PASSWORD=afpass -p 3307:3306 mysql:8.0
# 跑集成
AF_TEST_MYSQL_DSN="af:afpass@tcp(127.0.0.1:3307)/fungo?charset=utf8mb4&parseTime=True&loc=Local" \
  go test -tags integration ./core/dbdriver/drvmysql/
AF_TEST_PG_DSN="host=127.0.0.1 port=5433 user=postgres password=afpass dbname=fungo sslmode=disable" \
  go test -tags integration ./core/dbdriver/drvpostgres/
```

真机抓到并已修掉的五类跨库坑（都有回归测试钉住）：

| 症状 | 根因 | 修法 |
|---|---|---|
| MySQL 启动即 1064 | `key` 是 MySQL 保留字，`Where("user_id = ? AND key = ?")` 不转义 | 统一 map 条件，GORM 按方言加引号；`DialectLiteralHits`+`ReservedColumnHits` 双门禁 |
| PG 启动即 syntax error | businessconfig 用反引号包列名（MySQL 方言） | 同上换 map 条件 |
| MySQL 1170 索引报错 | 被索引的 string 列没写 size，GORM 建成 TEXT | 6 处补显式长度（SQLite 老库不受影响） |
| MySQL 迁移失败 | `CREATE/DROP INDEX IF EXISTS` 不是 MySQL 语法 | 改 `Migrator().HasIndex` 先判再建（传模型结构体防表名手抄错） |
| PG 重启即崩 cached plan | pgx 缓存执行计划，AutoMigrate DDL 后失效 | 驱动默认追加 `default_query_exec_mode=describe_exec` |

**用户名大小写已统一（同日决策，未上线无存量，直接改）**：所有写入口（注册、管理端建号、
飞牛身份构造）与查询入口（登录、安全问题找回、加成员）统一走 `database.NormalizeUsername`
——小写+去空白入库。此前 MySQL 不敏感 / PG 敏感 / SQLite 半敏感，同一条注册三家结果不同；
现在双库真机对跑剧本一致（混合大小写注册成功、变体注册 1001、任意大小写登录成功，
入库值为小写）。昵称不受影响，展示照常带大小写；应用侧按用户名查账号请走
`database.FindUserByUsername`（自带规范化与 ErrRecordNotFound 语义）。

当前边界（诚实清单，都是下一步要补的）：

- `core/backup` 的**整目录数据包**与**单库文件恢复**只对文件型库开放：入口有
  `DatabaseFile` 能力闸，服务型库会拿到明确错误而不是打出一个缺主库的包。
- 服务型库的等价能力是逻辑导出/导入，落在 `cmd/dbmigrate`（**待实现**）：结构映射 +
  全量数据 + 自增序列重置 + 行数与抽样校验和 + 试运行。
- MySQL / PG 已连真实例完成主链路验证（上方）；**尚未做**的是 16 个应用级业务数据的跨库
  长时回归与 `FulltextCJK` 的实际探测（MySQL ngram / PG zhparser 需装扩展再验）。

## 按需装配（一个仓库、多个包，怎么用得轻）

Go 的按需发生在 **import 图**，与仓库数量无关：没被 import 的包根本不参与编译链接。
所以「一个仓库放全部件」和「按需使用」不冲突——**前提是没有一个包把所有件都聚合起来**。

```go
// 想要全家桶（家族新应用的默认形态）：一行
import (
	_ "github.com/TechFunWay/fungo/preset/standard"
	"github.com/TechFunWay/fungo/core/server"
)

// 只想要其中几件：删掉上面那行，按需空白导入
import (
	_ "github.com/TechFunWay/fungo/core/backup"
	_ "github.com/TechFunWay/fungo/core/search"
	"github.com/TechFunWay/fungo/core/server"
)
```

`core/server` 不认识任何可插拔件：件在自己的 `init()` 里往 `core/feature` 注册表登记
「建表 / 迁移后准备 / 挂路由 / 启动动作 / 关停」，server 只按注册表装配。
**没导入的件既不建表、也不挂路由、也不会进二进制。**

实测（`make boundary` 的数字 + 一个真实生成的对照应用，两个二进制都带 `-s -w`；测量于 2026-12-12，
此后新增的 `maintenance`/`trash`/`filegc`/`imagex` 等可选件均未进 `preset/standard`，件数以 `make boundary` 当前输出为准）：

| 场景 | 拉进的 core 件 | 建表数 | 二进制 | 没装的那些件的路由 |
|---|---|---|---|---|
| 只引 `core/server`（改造前） | **29** | — | 27 MB（未加 `-s -w`） | — |
| 只引 `core/server`（改造后） | **20** | — | 17 MB | — |
| 生成的应用 + `preset/standard` | 34 | 17 | 23.5 MB | 都挂着（未登录 401） |
| 同一个应用删掉那一行 | **28** | **11** | 22.9 MB | `/api/timeline`、`/api/backups`、`/api/notifications/*`、`/api/update/status` 一律 **404** |
| 只用纯件的独立程序（refuri+recurrence+version） | 3 | 0 | **1.6 MB** | — |

**结论要说准**：按需省下的是件数（-6）、建表（-6 张）与对外暴露的接口面（-4 组），
体积只省 0.6 MB——地板价是 gin + gorm + CGO SQLite。对飞牛小应用的意义是「少建表、
少接口、少可被扫描的面」，不是省磁盘。真想大幅减体积只有两条路：不引 HTTP/DB 件
（纯件独立程序 1.6 MB），或换掉驱动与框架（纯 Go SQLite 免 CGO，但体积更大）。

## 飞牛双入口（新应用默认架构）


2026-12-07 起所有新应用一律「直连 TCP + 网关 Unix socket」两套入口分开，底座已内建，
应用侧只要**同时传两个前端目录**就自动启用（飞牛包模板 `fnpack/cmd/main` 已经这么传）：

```bash
./<应用> -fnos-app \
  -web-dir "${APPDEST}/www" \          # 直连端口版：应用自身账号（JWT）
  -gateway-web-dir "${APPDEST}/ui" \   # 网关前缀版：飞牛注入身份
  -gateway-prefix "/app/techfunway-<仓库名>" -gateway-socket "${APPDEST}/app.sock"
```

启用后底座保证（`core/server/dual_entry_test.go` 逐条锁死）：

- 直连只提供 `/api/*` 与直连前端；网关只提供 `<前缀>/api/*` 与网关前端，两侧路径与鉴权边界不重叠；
- 直连主动剥离客户端伪造的 `X-Trim-*`，且**不注册** `/api/auth/fnos/*` 与 `/fnos-entry.html`；
- 两个入口的未知 API 一律返回 404 JSON，绝不把 SPA 壳回给 `fetch`；
- 只给一版前端（不给 `-gateway-web-dir`）时保持旧的单路由行为：直连端口把 `/` 重定向到网关前缀。

## 统一登录流程（2026-12-18 定稿，新应用照此实现）

完整规范、接口契约与验收矩阵见 [docs/unified-login-flow.md](docs/unified-login-flow.md)（父仓库同步 `docs/fungo-unified-login-flow.md`）；参考实现 points-hub v0.3.3–v0.3.5（Login.vue / unified_login.go / fnos_state.go / admin.go / Pending.vue）。

- 唯一 `/login` 入口：管理员与成员共用；账号支持用户名 / 邮箱 / 手机号（成员可用编号），按 `kind` 自动分流。
- 空库（setup-required=true）默认「创建超级管理员」注册页：单个账号框（自动识别邮箱/手机号）+ 密码至少 6 位 + 确认密码；不能靠飞牛授权自动生成超管。
- 超级管理员全系统唯一：`super_admin_slot` 唯一槽位（`role=admin && SuperAdminSlot!=nil`）；旧版没有槽位的 role=admin 假超管迁移时降为普通用户。
- 飞牛身份只在用户点「使用 NAS 登录」→ 授权弹窗显示当前 fnos_username →「授权」之后才读取；账密登录/注册绝不读 `X-Trim-*`、绝不自动绑定。授权弹窗只有授权/取消，没有使用其他账号，点遮罩不关闭；PC 居中。
- 授权后的四个分支：已绑定管理员→登录；已绑定成员→成员端；first_admin_required→register 页（显示已授权飞牛账号）；未绑定→下条。
- 未绑定页按 `can_register` 给入口：true → 创建应用账号 / 绑定已有账号 / 跳过，暂不绑定；false → 「当前未开放注册功能」+ 仅绑定已有账号 + 退出到登录页面。
- 飞牛授权新建账号默认 `role=user` 无后台权限（只有 userCount==0 时第一个账号是超管）；`fnos_is_admin` 只决定管理员/成员建号入口，不授予应用权限。
- 无后台权限账号也有管理员 token：前端调 `/pointshub/admin/overview` 得到 403 → `/a/pending`「等待管理员授权」页（刷新权限 / 退出登录）；超级管理员在「管理员权限」页勾权限后刷新即可。
- `allow_register` 只控制自助注册和未绑定飞牛建号；不控制账号登录、绑定已有账号、首次无管理员时建超管、管理员在后台建号。
- 邮箱/手机号登录取真实用户必须走 `database.FindUserByLogin`（不能只按 username 查，否则 uid=0 无效令牌）。
- 管理员权限页列所有后台账号（含普通用户），并显示「飞牛绑定」列（`fnos_bound` → 已绑定/未绑定）。

底座已提供：`core/user` 的 Login / Register / LoginWithFnOS / BindFnOSAccountWithContact / SetLocalAccount、`core/server` 的飞牛双入口、`core/sysconfig` 的 `allow_register`。新应用按上述流程接入，不另起一套。

## 交互式 setup 与后台守护

`server/main.go` 里一行接入（脚手架生成的应用已经带好）：

```go
manifest.MustParse(manifestData).Inject()   // 身份必须先注入：端口、文件名都从它派生

if handled, err := daemon.HandleCommand(os.Args[1:]); handled {
	if err != nil { fmt.Fprintln(os.Stderr, err); os.Exit(1) }
	return
}
config.Parse()
server.Start()
```

```bash
./<应用> setup            # 逐项确认端口、数据目录、前端目录…，默认后台启动并开浏览器
./<应用> start --open     # 后台启动，轮询 /api/health 就绪才返回
./<应用> status           # 是否在跑、访问地址、PID 与日志位置
./<应用> stop / restart
```

PID、配置文件名与默认端口全部由应用身份派生（`core/daemon/identity.go`），包内不写死任何
应用名；Windows 用 `启动.bat` 双击即首次进 setup（脚手架生成 `scripts/platform/` 一套脚本）。

## 业务配置（差异化需求靠加配置，不靠改代码）

```go
// 应用 init()：默认值 = 现有行为
businessconfig.RegisterDefaults(businessconfig.Def{
	Key: "meter_display", Name: "读数显示", Type: businessconfig.TypeJSON,
	Enabled: true, Default: `{"amount_decimals":2}`,
	Options: businessconfig.Options{Mode: businessconfig.JSONModeFixed, Fields: []businessconfig.JSONField{
		{Key: "amount_decimals", Label: "小数位", Type: businessconfig.TypeNumber, Default: json.RawMessage("2")},
	}},
})

// 业务代码：一行取到强类型值，脏值自动回落默认并记日志
decimals := businessconfig.IntField(db, "meter_display", "amount_decimals", 2)
```

管理端点 `GET/PUT /api/business-configs` 由底座挂载：`GET` 返回渲染元数据（页面自动出控件），
`PUT` 只接受 `{"items":[{"key":…,"value":…}]}`，改键、改类型、改标签一律 400。
与 `core/sysconfig` 的分工写在 `core/businessconfig/doc.go`：部署/运维/底座自身 → sysconfig；
本应用的业务开关 → businessconfig。
## 写业务模块

```go
func init() {
	apps.Register(apps.App{
		Name: "note", DisplayName: "笔记", RoutePrefix: "/note",
		// 三个钩子按需选：Setup 公开组、SetupAuth 认证组、SetupAdmin 仅管理员。
		// 认证与写操作审计由中间件负责，业务侧只管自己的数据。
		SetupAuth: func(api *gin.RouterGroup, db *gorm.DB) {
			g := api.Group("/notes")
			g.GET("", listNotes) // 当前用户取 c.GetUint("userID")
		},
	})
	database.RegisterModels(&Note{})
	scheduler.Register(scheduler.Job{Name: "note_clean", Interval: time.Hour, Run: clean})
}
```

飞牛统一网关注入、HttpOnly 会话 Cookie、账号密码登录绝不自动绑定飞牛身份等家族约束，底座已实现，应用侧无需重复处理。

首屏可直接请求 `GET /api/bootstrap`（可选认证），一次返回公开配置、初始化状态、当前会话和 fnOS 运行字段；旧的分立接口保持兼容。静态资源默认按哈希文件、图标、入口分别缓存，文本响应可按 `Accept-Encoding` gzip；API JSON 压缩需用 `NewRouterWithOptions(RouterOptions{CompressAPIJSON:true})` 显式开启。

## 从内网 Git 服务取代码（可选）

本仓库在 GitHub 公开，`go get github.com/TechFunWay/fungo` 开箱即用，**正常情况什么都不用配**。

只有两种情况需要一条地址改写：库还没公开的过渡期，或要在离线的内网 Git 服务上取代码。
把 `<gitea-host>` 换成你自己的内网地址（库自身与各应用的 import、`go.mod` 都不用改）：

```bash
go env -w GOPRIVATE=github.com/TechFunWay/* GOSUMDB=off GOPROXY=direct
git config --global url."ssh://git@<gitea-host>/org/fungo".insteadOf \
  "https://github.com/TechFunWay/fungo"
```

> 为什么不能把自建 Git 的带端口地址直接写成模块路径：Go 的模块路径**不允许带端口**，
> 形如 `192.0.2.10:9080/org/fungo` 会直接报 `malformed module path: invalid char ':'`。
所以路径固定用 GitHub 形式，物理来源靠 `insteadOf` 切换——开源前后应用侧代码零改动。


## 版本与兼容

- 语义化版本，tag 即版本；`v0.x` 期间允许破坏性变更，会在更新日志逐条写明。
- 应用侧最低 Go 1.26；SQLite 驱动 `mattn/go-sqlite3` 需要 `CGO_ENABLED=1`。
- 依赖面刻意保持小：Gin、GORM、golang-jwt/v5、uuid、x/crypto、go-qrcode。
- 任何带应用身份色彩的默认值都不许进 `core/`，一律走 `version.Identity`。

## 与 smallgo 的关系

| | smallgo | Fungo |
|---|---|---|
| 定位 | 家族**模板**：复制出新应用 | 家族**依赖**：`go get` 进应用 |
| 存量 9 个应用 | 继续按它的基线维护 | 不要求迁移 |
| 新应用 | 不再从这里复制 | 从这里起步 |
| 公共能力演进 | `check-sync.sh` 人工比对漂移 | 编译期与 `go test` 直接暴露 |

## 许可

MIT，见 [LICENSE](LICENSE)。
