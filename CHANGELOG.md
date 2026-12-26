# Fungo 更新日志

## v0.0.7（2026-12-26）

> **仓库改名（2026-12-13）**：AppForge 改名为 **Fungo**，Go 模块路径从
> `github.com/TechFunWay/appforge` 改为 `github.com/TechFunWay/fungo`；
> 本文件的历史条目保留当时的 AppForge 名称。
>
> **破坏性变更（目录改名）**：公共 API 目录 `kit/` 全部改为 `core/`，import 路径从
> `github.com/TechFunWay/fungo/kit/<件>` 变成 `.../core/<件>`；同时 `core/server` 不再
 > 自动装配可插拔件（见下）。这两条是 v0.0.7 的目录迁移改动；另有「全量代码审查修复」
 > 带来的行为变更（captcha 场景白名单、share 归属校验、附件私有目录、安全找回响应等），
 > 一并见下：
> 把 `fungo/kit/` 批量替换成 `fungo/core/`，再在 main.go 加一行
> `_ "github.com/TechFunWay/fungo/preset/standard"` 即完成迁移。
> 决策依据：v0.0.7 之前只有 kitdemo 与 points-hub 消费底座、familyhub 尚未接入，
> 现在改一次的成本远低于以后改（2026-12-12 用户明确「现在还没投入使用，不管 tag」）。

### 应用子模块独立启停（2026-12-26）

- `core/apps` 的 `App` 增加 `Locked`（核心模块不可停用）与 `SubModules`（子模块声明），新增 `SubID(appName)` 生成 `应用:子模块` 形式的模块 ID；`SubModule` 含 Key/名称/描述/默认启用。
- `DisableGuard` 支持按 `应用:子模块` 匹配第二段子模块，未声明子模块的旧应用走原来的整应用匹配，行为不变；`handleToggleModule` 接受带冒号的子模块 ID，并拒绝停用 `Locked` 模块（400）。
- 新增 `core/apps/submodules_test.go` 覆盖整应用停用、子模块独立停用/恢复、锁定模块拒绝停用与守卫放行；`go test ./core/apps/` 与 `make boundary` 通过。

### 备份目录可配置（2026-12-20）

- `core/backup` 新增 `backup_dir` 系统配置：只接受绝对路径，空串与非法值回落默认 `data-dir/backups`；备份列表、新建、上传、恢复、删除、清理、自动备份与整目录数据包统一跟随所选目录，迁移前快照（`BeforeMigrate`）同样落该目录。

### 飞牛登录与账号流程（2026-12-18）

- `core/database` / `core/user`：`users` 增加可空唯一 `email`、`phone`；新增 `NormalizeEmail`、`NormalizePhone`、`FindUserByLogin`，账号登录按 用户名 → 邮箱 → 手机号 依次匹配；`RegisterWithContact` 与 `BindFnOSAccountWithContact` 接收邮箱/手机号；新增 `POST /api/auth/fnos/account`（`SetLocalAccount`），纯飞牛账号可补用户名、密码、邮箱、手机号。
- 注册与绑定支持单个输入框自动识别邮箱/手机号/普通账号；绑定已有账号也支持邮箱/手机号。
- 飞牛登录口径：空库返回 `first_admin_required`（首次必须显式创建超级管理员）；已有账号时未绑定的飞牛身份自动落一条纯飞牛账号（无密码）；`/api/auth/fnos/identity` 补充 `can_register`、`has_accounts`、`auto_username`、`first_admin_required`、`bound`，供登录页选择分支。
- 飞牛授权新建账号默认普通用户 `role=user`，不再按 `X-Trim-Isadmin` 授予 `admin`；关闭注册时飞牛管理员同样不建号，只有首次安装（库里无用户）的第一个账号是超级管理员。
- 兼容性：`/api/auth/register` 仍可只传用户名与密码；已绑定飞牛账号登录不变。

### 统一登录流程规范（2026-12-18）

- 新增 `docs/unified-login-flow.md`：记录积分管家 v0.3.3–v0.3.5 定稿的统一登录/权限规范（用户确认「今晚做的登录流程和逻辑没有问题了」「以后的应用都照着逻辑来做」）。
- 规范要点：唯一 `/login` 入口；空库默认创建超级管理员；超管唯一槽位；飞牛授权显式确认 + 授权弹窗 + 未绑定分支；飞牛授权新建默认普通用户；无权限进 `/a/pending`；`allow_register` 开关语义；邮箱/手机号登录用 `FindUserByLogin`。
- 同步更新 README「统一登录流程」一节与 `web/vue/README.md`（LoginView/RegisterView 只是视觉骨架，流程以规范为准）。
- 同日的运行时实现改动见下面「飞牛登录与账号流程」一节。

### 默认监听收敛为局域网 IPv4，显式 0.0.0.0 仍可公开（2026-12-16）

- **飞牛应用中心审核指出 IPv6 全地址监听暴露风险**：`-host` 留空（新默认）时，`core/server` 不再用
  `net.Listen("tcp", ":端口")` 双栈，而是用 `tcp4` 逐个绑定 `127.0.0.1` + 各网卡局域网 IPv4
  （私网 / 链路本地 / 100.64.0.0/10），不监听任何 IPv6 地址。`-host` 的 flag 默认值从 `0.0.0.0` 改为空。
- **`-host 0.0.0.0` 仍是「全部地址」开关**（用户口径：IPv6 用 0.0.0.0，不用 ::）：显式填它恢复
  `net.Listen("tcp", "0.0.0.0:端口")` 原来的 IPv4+IPv6 双栈监听，公网 IPv6 可直连；
  `127.0.0.1` 只允许本机，其它具体 IP 照旧。`::` 仅保留兼容、文档不再推荐。
- `core/daemon.DefaultHost` 也改为空（setup 默认写安全口径）。启动日志的 Listen 改为列出真实绑定地址
  （`listenSummary`）；`ListenAddress` 只保留兼容用途。
- 兼容提醒：默认监听地址在启动时枚举，网卡 IP 变化后需重启服务；`points-hub`、`familyhub`、
  `fundemo` 通过本地 replace 自动受益。fnOS 包「运行配置 → 监听地址」（wizard_host）留空=安全默认，
  填 `0.0.0.0`=公开（含 IPv6）。
- 新增/更新 `core/server` 监听范围回归测试（含 `-host 0.0.0.0` 双栈）；`go test ./...` 全绿。

### 备份自动计划（2026-12-15）

- **自动备份支持多种定时计划**：`core/backup` 新增 `backup_schedule_*` 配置与 `PUT /backups/schedule`，支持每天 / 每隔 N 天 / 每周 / 每月（小月按最后一天）/ 每隔 N 小时五种模式，可设时间与保留份数；`GET /backups` 增加 `schedule` 字段（含 `next_run_at`）。旧 `backup_interval_hours` 配置在未写新键时继续走原逻辑，familyhub 等调用方不受影响；新增 `core/backup/schedule_test.go` 覆盖到点计算与接口保存。

### 全量代码审查修复（2026-12-15）

对 60 个 `core/*` 包、`preset`、`cmd`、`internal/corecheck`、`scripts`、`web` 全量复查后进行的修复，
完整问题清单、未修复风险与验证证据见父仓库 `docs/fungo-review-2026-12-15.md`。

#### 数据库、备份与迁移

- **SQLite 连接 PRAGMA 真正生效**：`drvsqlite` 把 mattn 不认识的 `_pragma=...` 改为
  `_journal_mode=WAL&_busy_timeout=5000&_synchronous=NORMAL&_foreign_keys=on`，恢复 WAL 与外键约束；
  补 PRAGMA 与外键违例断言。
- **单库恢复崩溃续命**：`replaceDatabaseFile` 增加原子 `journal.json`，启动前 `RecoverInterruptedSingleRestore`
  对未提交的 `.restore-*` 现场回滚旧主库与 sidecar、对已提交现场清理旧文件；接在 backup 的 `BeforeDatabase`。
- **旧数据包引用规则兼容**：引用校验先判断表/列是否存在（旧包缺新模块表跳过），再要求目录树存在。
- **备份排序与清理**：`List` / `ListBundles` 按时间戳+序号数值排序，修复同秒 `backup_x.db` 与 `backup_x-1.db`
  倒序错误导致 `Prune` 误删最新备份；bundle 换库适配 WAL 关库后 sidecar 可能消失。

#### 认证、账号与权限

- **安全问题找回**：按账号失败计数/锁定（`security_answer_attempts`，复用登录阈值与时长，429 + `Retry-After`）；
  用户不存在/未设问题/答案错误统一文案与近似 bcrypt 耗时，不再返回内部 `user_id`；支持 md5-only 旧协议。
- **用户名与密码**：统一 `ValidateUsername`（2–32 字节字符集）覆盖注册/飞牛开户/绑定注册/管理员建号；
  历史 >72 字节密码登录验证通过后跳过 bcrypt 升级并告警；改密/重置同时轮换 API Key；
  飞牛开户首管理员正确占用 `SuperAdminSlot`；`/auth/fnos/bind` 接入登录失败锁定。
- **验证码 `core/captcha`**（行为变更）：`Options.AllowedScenes` 必填声明允许场景，默认拒绝；OTP 目标校验
  邮箱/手机号；尝试次数条件更新防并发突破；OTP 冷却串行化且发送成功后才作废旧码；发送带超时与
  请求上下文；邮件正文按实际 TTL；`SMTPSender` 支持超时与 `TTLSender`。
- **分享令牌 `core/share`**（行为变更）：新增 `RegisterResourceAuthorizer`，HTTP `POST /shares` 强制调用归属校验，
  未登记类型失败关闭；负数/超大 `expires_hours` 400；服务函数 `Create` 仍供已校验业务调用。
- **菜单与组织**：`/api/menus` 无权限中间件时按用户角色回退矩阵角色默认/超管全量（真实装配生效）；
  `Build` 对菜单环安全；管理者不能改自己或同级管理者/提权；全局超管作为普通成员仍为组织管理员；
  `authz.ParseOverride` 对 `null` 跟随默认；HTTP 模板 caps 按矩阵校验；IAM caps `null` 400；
  家庭成员唯一性校验移入事务；`space.Configure` 加读写锁。
- **凭据与请求安全**：CORS 允许 `X-App-Token`；审计写库失败仍落文件日志且不吞 MutationLogger 兜底；
  idempotency 请求指纹包含实际路径与查询串。

#### 通知、任务与领域能力

- **通知 `core/notify`**：钉钉/飞书/企微 HTTP 200 业务错误码按失败处理（限流类重试）；重试查询纳入
  `next_retry_at IS NULL` 与崩溃遗留 pending；重投前重查用户偏好/渠道启用；重试次数统一为首次+2次。
- **任务与回收站**：任务 Cancel 与 worker 认领竞态修复（取消后不再执行 handler）；`trash.Empty` 分批、
  带 `deleted_at IS NOT NULL`、仅在真实删除后执行 `AfterPurge`；审核 `Submit` 用 `pending_key` 唯一索引防并发重复。
- **搜索 `core/search`**：标识符按方言加引号（MySQL 反引号）；PostgreSQL 用 ILIKE；长字段用完整原值打分、
  展示再截断；FTS5 UPDATE 触发器改标准 `'delete'` 命令；FTS5 建表 SQL 标识符校验。
- **上传/附件**（行为变更）：上传新增保留私有目录 `uploads/_private`，附件默认存私有目录并由 `ServeUpload`
  拒绝静态访问；`attachment.Replace` 校验文件存在/大小/嗅探 MIME；上传内容类型用 `ParseMediaType` 拦 HTML/SVG/XML。
- **工具件**：`ical` 表名改 `ical_tokens` 并登记 model；`qrcode` 统计 CAST 按方言（MySQL `SIGNED`）；
  `lunar` 年度重复按锚点年对齐相位、每月重复正确进入闰月；`importer` 自定义 `Validate` 覆盖所有类型。

#### 配置、更新、装配与前端

- **配置**：`businessconfig` 数字精度改十进制字面量判断（修正 0.29/1.15 误拒）、Migrate 同步 Type/Options/Enabled/System、
  PUT 成功响应复用列表容错并记录事务错误；`sysconfig` 同步 `Public` 并以注册定义与 `user_id=0` 取交集。
- **自更新与清单**：`FetchLatest` 失败缓存 5 分钟、网络请求移出锁并合并并发；`/api/version/check` 尊重
  `update_channel`；apply 的 `writePending` 失败中止并回滚、回滚失败合并返回；manifest 严格 SemVer 与
  控制字符校验；fnpack 模板 PID 文件清理与进程启动标记校验；`config.Parse` 报告非法环境变量/目录错误并补齐帮助。
- **启动与运行**：`server.Start` 实际调用 `apps.Check()`；`-reset-admin-password` 也先执行 `RunBeforeDatabase` 并关连接；
  `daemon` 识别 Linux `(deleted)` 可执行路径；`scheduler.Stop` 等待运行中任务；`maintenance` 放行前缀按路径段匹配；
  `feature.Statuses` 报告依赖链停用；事件主题统一三段非空；`DisableGuard` 精确豁免启停端点；`dbmigrate` 执行 `RunModels`。
- **前端与脚手架**：Vue 组件默认 API 前缀由 `import.meta.env.BASE_URL` / 网关路径推导（`web/api-base.js`），
  修复网关模式下 `/api` 丢前缀；`api-response` 拒绝 `code:null/""` 误判、先解析 JSON 再判 HTML；`menu.js` 非数组 keys 默认拒绝；
  `sse-client` 消费端异常不重试并取消流；`check-web-conventions --json` 空目标失败、增强可选链/方括号弹窗与多 submit 判定；
  `gen-manifest` Windows 权限位兼容；`new-app.sh` 修复平台脚本根目录、默认 LIB_VERSION 兼容门禁、SHA256SUMS 收尾重算、
  未签名 fpk 默认拒绝（需 `FNPACK_ALLOW_UNSIGNED=1`）。

### 网关域会话通道（core/middleware）

- **`authenticate` 令牌顺序补上 `X-App-Token`**：Authorization → `X-App-Token` → `token` Cookie。
  飞牛统一网关的接入层会把 `Authorization` 当成它自己的会话凭证，应用 JWT 认不出直接回
  200 纯文本 `invalid token`（请求根本到不了应用），网关域前端只能把 JWT 放自定义头或靠
  Cookie；缺这条通道时，部署在网关后的应用即便服务端已种 Cookie，客户端不带 Cookie
  （如飞牛 App 手机 WebView）就整站 401。与家族参考实现（记事本 1.5.2、租房管理 f0df3f0）同口径。
  测试见 `core/middleware/auth_channel_test.go`（三通道 + 停用账号 + X-API-Key 优先级）。
  应用侧参考实现：points-hub `server/pointshub/session_channel.go` 与 `web/src/gateway.js`。

### 菜单树与按钮级守卫（core/menu / web）

- **`core/menu`**：`Register` 在代码里声明菜单（父子、路由、图标、排序、能力键、所属模块），
  启动时 `Validate` 检查父级存在、父子成环、能力键是否已在 `authz` 矩阵登记；
  `GET /api/menus` 按「当前用户能力 + 模块可用性（`apps.Unavailable`）+ `menu_hidden` 配置」
  过滤后返回，父级不可见时整棵子树一起消失。
- **不建菜单表**：菜单是能力矩阵与模块开关的展示投影，键与结构仍写在代码里；
  管理员通过授权页勾能力、通过系统配置 `menu_hidden`（逗号分隔 ID）隐藏整块菜单。
- **前端件**：`web/menu.js`（`normalizeMenus` / `can` / `canAll` / `findMenuByPath`）、
  `web/menu-vue.js`（`installCan` 注册 `v-can`，能力异步加载后可恢复）、
  `AppNav.vue`（接口驱动导航，`#link` 插槽可换 `RouterLink`）。
- **装配预算**：`core/server` 常驻件 23 → 25（menu + authz），上限随实测调到 27，
  理由是导航必须按当前用户能力过滤，不能再让每个应用各写一套。

### JSON 配置支持固定字段与动态键（core/sysconfig / web/vue）

- **系统配置的 JSON 结构**：`TypeJSON` 增加 `JSONMode`（`fixed` / `dynamic` / `hybrid`）与
  `JSONFields`（`key` / `label` / `type` / `options` / `default` / `readonly` / `unit` / `min` / `max`）。
  `fixed` 只允许声明字段、`hybrid` 固定字段之外可按 key 语法新增动态键、`dynamic` 任意对象；
  只读字段必须等于默认值，写不进去。
- **注册期校验**：JSON 模式、字段 key、字段类型、字段默认值写错直接在 `RegisterConfig` panic，
  不会等到管理员打开页面才暴露。
- **页面按结构渲染**：`ConfigSettings.vue` 对 `fixed` / `hybrid` 渲染字段表单（整行展开，
  文本 / 开关 / 整数 / 单选各用对应控件，只读字段给标记），`hybrid` 可增删动态键值，
  `dynamic` 保留原始 JSON 文本域；业务配置沿用已有的 `options.mode` / `options.fields`。

### 系统配置补齐多选与 JSON 类型（core/sysconfig）

- **类型对齐业务配置**：新增 `TypeMultiselect`（候选项多选，落库 JSON 数组）与 `TypeJSON`
  （对象，落库紧凑 JSON 文本）；整数类型新增 `Min` / `Max` 约束。系统配置与业务配置现在都覆盖
  文本 / 开关 / 整数（数字）/ 单选 / 多选 / JSON 六种类型。
- **写库前规范化**：新增 `sysconfig.Normalize`，PUT 与默认值写入都先走它——开关只认
  `true`/`false`、整数落标准形式（`007` → `7`）、多选去重并按候选项顺序落库、JSON 去掉多余空白；
  非法值 400 且不落库，错误文案改为中文（带配置名）。
- **默认值也校验**：`InitDefaultConfigs` 先规范化再补种，注册时写错默认值会在启动阶段暴露。
  顺带修正两处漏写默认值的开关（`maintenance_mode` 补 `false`、`org_multi_enabled` 补 `true`，
  与既有运行语义一致）。
- **接口**：`ConfigMeta` 增加 `min` / `max`，配置页据此做数字范围校验；`items` 结构不变。

### 配置分组与分组清单（core/sysconfig / core/businessconfig / web/vue）

- **分组即类型**：系统配置与业务配置的 `Group` 统一为**中文显示名**（基础 / 访问 / 外观 /
  备份 / 更新 / 登录 / 组织…），空串在注册时归一成「未分组」。内建项全部补齐中文分组与
  `Sort`，同一分组的项连号，分组顺序取组内最小 `Sort`。
- **接口直接给分组清单**：`GET /api/configs/meta`、`GET /api/configs/user/meta` 返回体改为
  `{items, groups}`；`GET /api/business-configs` 的返回体新增 `groups`。
  `groups` 是 `[{name, count}]`，顺序与 `items` 一致，前端不再像积分管家那样硬编码
  `['场景','身份',…]`。`items` 结构不变。
- **旧库跟上代码**：业务配置 `Migrate` 除了补种缺失 key，还会把代码里的名称 / 分组 / 排序 /
  说明同步到已存在的行（值一律不动）；只写真正变化的字段，避免每次启动刷新 `updated_at`。
- **前端模板**：新增 `web/vue/ConfigSettings.vue`，按 `groups` 分区渲染，一份模板同时支持
  业务配置与系统配置；支持 text/switch/number/select/multiselect/json，改动后才出现吸底保存条，
  业务配置走批量保存、系统配置逐项保存并在失败时指出具体项。

### 组织管理前端模板与组织列表可见范围（core/space / web/vue）

- **组织管理页模板**：新增 `web/vue/OrgPermission.vue`，一块页覆盖成员（邀请、角色、部门、
  岗位、单独权限、移出）、部门树（增删改、父级调整、部门权限）、岗位（编码/名称、所属部门、
  岗位权限）与设置（组织权限上限、移交组织管理员、多组织开关）。非组织管理员自动收起
  部门/岗位写入口、权限上限与移交；能力矩阵未配置时成员与部门仍可管理，权限入口隐藏并说明。
- **能力矩阵组件**：新增 `web/vue/CapsMatrix.vue`，`v-model` 直接收 `string[]`（与后端
  `caps` 同形）；`UserPermission.vue` 的两处内联矩阵收敛到它，模板里只留一份勾选实现。
- **组织列表可见范围**：`GET /api/orgs` 只返回组织，不再混入家庭/个人空间；超级管理员带
  `?all=1` 可列出全部组织——跨组织修权限从此有界面入口。新增 `TestListOrgsVisibility`
  锁住「只列组织」与「`all=1` 只对超级管理员生效」。

### 数据库唯一约束与登录失败锁定（core/user / core/space）

- **超级管理员唯一槽位**：`users` 增加 `super_admin_slot`（唯一索引，普通用户为 NULL）。
  三种数据库都允许多个 NULL、只允许一个 1，因此并发提升也不会出现两个超级管理员；
  服务层同时保留友好错误 `ErrSuperAdminExists`，冲突时回退到它。
- **组织管理员唯一槽位**：`space_members` 增加 `org_admin_slot`，与 `space_id` 组成
  复合唯一索引；一个组织最多一个管理员。移交、停用、归一都会同步槽位。
- **旧数据归一**：启动时先清空槽位，再按「保留 ID 最小管理员、其余降级」的规则写回；
  旧库里多个管理员/多个槽位不会再撞唯一索引。
- **登录失败锁定**：新增 `login_attempts`（账号 + IP 唯一），连续失败达到阈值后锁定。
  默认 5 次锁 15 分钟，可用系统配置 `login_lock_threshold` / `login_lock_minutes` 调整；
  锁定时返回 429 + `Retry-After`，成功登录清零，锁过期自动重置；`Login` 的凭据错误
  统一成 `ErrInvalidCredentials` 哨兵。失败与锁定写审计日志，每日 05:20 清理 30 天前记录。
- **测试**：槽位唯一约束、归一修复、登录阈值/锁定/换 IP/过期重置/成功清零。

### 组织模式与唯一超级管理员（core/space / core/user）

- **空间升级为组织**：`spaces` 仍是租户表（时间线/搜索/分享的 `space_id` 不变），
  对外语义改为「组织」；新增 `space_departments`（部门树）与 `space_positions`（岗位），
  `space_members` 增加 `department_id` / `position_id`，`spaces` 增加组织级 `permissions`。
- **四层权限解析**：用户覆盖 > 岗位 > 部门（沿祖先链继承）> 组织默认，结果再与组织权限
  取交集——组织没有的能力，下面任何人都不能有。组织权限为空串（老数据）按「全部能力」
  处理，`"[]"` 表示组织显式关闭全部能力。
- **组织角色**：组织管理员（每组织唯一，`admin`）、管理者（可多个，`manager`）、
  普通成员（`member`）；旧的 `restricted` 按「不带组织默认权限」处理。管理员变更只能走
  `POST /api/orgs/:spaceId/admin/transfer`，移除唯一管理员会被拒绝；启动时会把旧数据里
  的多个管理员归一为一个，其余降为管理者。
- **超级管理员唯一**：不能再直接提升第二个管理员；新增
  `PUT /api/users/:id/super` 做原子移交，原管理员降为普通用户；启动时归一旧数据，
  重新启用被禁用的管理员也会被唯一性检查拦住。
- **多组织开关**：`org_multi_enabled`（系统配置，默认开启，保持老部署行为）。
  关闭后整个部署只能有一个组织，且只有超级管理员能创建；还有多个组织时不能关闭。
- **组织管理面**：新增 `POST/GET /api/orgs`、`/api/orgs/settings`、
  `/api/orgs/:spaceId/{me,permissions,caps,admin/transfer,members,departments,positions}`；
  旧的 `/api/spaces/*` 保留兼容。`SpaceScope` / `CurrentSpaceScope` 现在按组织模式解析
  有效权限，并通过 `authz.PutCaps` 写入最终能力；角色用 `space.RoleFromContext(c)` 读取，
  `authz.Require` 不会再被矩阵里的 `admin` 超管角色放大。
- **质量收口**：新增 `authz.PutCaps` / `CtxCaps` 取代过去用假角色名（`"iam"` / `"org"`）
  绕过角色默认的写法；能力集合工具（`Decode` / `KeepKnown` / `Union` / `Intersect`）下沉
  `authz`，iam 与 space 共用；唯一键判断下沉 `database.IsUniqueViolation`；旧 `/spaces`
  与新 `/orgs` 的默认类型分开，升级后不会把家庭空间悄悄建成组织。
- **边界收口**：组织名称/类型先 trim + 限长；单组织模式只数组织，不被家庭/个人空间误伤；
  部门 10 层限制同时约束创建与移动（移动按整棵子树高度算）；退出再入清空旧部门/岗位/
  权限覆盖；昵称/头像/电话按库列宽校验；名称、编码、权限等输入错误统一
  `ErrInvalidInput` / `ErrInvalidCaps` 映射 400（不再误报 500）；悬空部门/岗位降级为空权限
  并记 WARN；禁用账号不能被直接提升为超级管理员。
- **矩阵共享**：`authz.SetDefault` / `authz.Default` 提供进程级默认矩阵，
  `iam.Configure` 与 `space.Configure` 共用一份，避免两套配置漂移；`iam.Middleware`
  检测到组织解析已写入上下文时自动让位。
- **测试**：部门继承、岗位覆盖、用户覆盖、组织上限、显式零权限、组织管理员唯一与移交、
  多组织开关、组织作用域中间件、超级管理员唯一与移交归一，全部补充用例。

### 全量代码复查修复（2026-12-13）

按父仓库七维复查把 60 个 core 件、命令与前端模板过了一遍，修掉会导致真实故障的那批：

- **空间授权**：已退出成员带 `X-Space-Id` 仍能续用退出前角色（含 admin）。头部路径与
  `SetCurrentSpace` 现在只认 `left_at IS NULL` 的在册成员，并补回归用例。
- **模块启停**：落库失败的回滚路径在写锁内又调 `load()` 自死锁，会把整站请求挂住；
  改为直接还原上一份内存快照，并用超时用例守住。
- **双入口副作用**：双入口让 `Mount` 执行两次，同名定时任务（通知重试、各类清理、
  自动备份）会跟着跑两遍、任务管理器建两份；`scheduler.Register` 改为按名字去重并加锁，
  `task` 已有管理器时只补挂路由。
- **验证码**：`Verify` 不校验挑战类型，OTP 挑战可被当作图形码通过；补 `KindImage` 断言。
- **压缩包**：`SafeName` 只剥一个前导斜杠，`//etc/passwd` 这类条目可越界；改为直接拒绝
  绝对路径并拦 NUL 字节。
- **附件上传**：multipart 在大小校验前已被框架落临时盘；入口先加 `MaxBytesReader`。
- **自更新**：发行版资产名未校验，`../` 可把下载写到目录外；下载前只允许单段文件名。
- **时间线 / 日历**：镜像补零值发生时间兜底（否则会被清理任务立即删掉）；iCalendar 的
  UID/RRULE 剥离 CRLF，防注入额外属性行。
- **金额**：`math.MinInt64` 取负溢出会输出非法金额；格式化改用无符号绝对值，
  `Allocate` 对 MinInt64 直接报错。
- **跨库迁移**：目标驱动名的大小写、首尾空格、空串可绕过「不能选 sqlite」；归一化后再判。
- **全局搜索**：MySQL 上 `ESCAPE '\'` 是非法字符串字面量；按方言生成转义片段，
  转义符与 `EscapeLike` 保持同一个反斜杠。
- **前端**：支持作者弹窗的「其他金额」从不生效、确定按钮不置发送态、自动提示被重复计成
  手动打开；门禁脚本在「路径写错 / 扫到 0 个文件」时静默返回 0，现在返回 2。
- **治理**：`make boundary` 只打印装配预算、超限仍退出 0，现在纳入失败判定；README 的
  authz 中间件名与实际导出对齐；`-db-dsn` 帮助文案不再提不存在的 `-db-path`。

验证：`gofmt`、`go vet ./...`、`go test ./...`、受影响包 `go test -race -count=1`、
`make boundary`、`make web-check`、`make test-web` 全绿。

### 图形验证码与 OTP（core/captcha）

- 新增 `core/captcha`（T5）：图形验证码与邮箱/短信验证码共用一张 `captcha_challenges` 表。
  库里只存随机盐 + SHA-256，明文不落库、不进日志；一次性使用、默认 5 分钟过期、
  失败 5 次锁定，比较用常量时间。
- 图形码：`CreateImage` 返回挑战 ID 与 PNG（浅色底、深色字符、随机位置与干扰线，
  先小图绘制再放大），`Verify(db, id, code)` 在业务提交时校验；按 scene + IP 每分钟限次。
- OTP：`CreateOTP` 生成 6 位数字并交给 `Sender` 发送，`VerifyOTP(db, scene, target, code)`
  校验最近一条；同 scene + target 60 秒冷却、重发即让旧码失效；内置 `SMTPSender`
  （net/smtp，From 支持 `名称 <邮箱>`），短信等通道实现 `Sender` 接口即可。
- HTTP：公开组 `POST /api/captcha/image`（返回 data URL、ID、有效期）与
  `POST /api/captcha/otp`；校验不单独开公开接口，由业务 handler 调服务函数，少一个刷次数入口。
- 业务码新增 `CodeTooManyRequests=429`；前端新增 `CaptchaField.vue`（输入 + 点击换图）与
  `OtpField.vue`（输入 + 获取验证码 + 60 秒倒计时），`web/vue` 到 20 个。
- 测试：图形码 PNG 可解码、一次性与尝试次数/过期、OTP 发送/冷却/重发失效/发送失败回滚、
  限次、清理、HTTP 路由、SMTP 配置校验；真实 Vite 预览 1440/375 截图与点击换图/倒计时断言通过。

### 农历、标签、AI 客户端、DOCX 与前端补件

- 新增 `core/lunar`（T2）：公历 ↔ 农历、闰月、农历三十回退月末、干支生肖年名、
  整月日历格子与「按农历月日推算下次发生日」。底层与提醒应用同一份
  `github.com/6tail/lunar-go v1.4.6`，全包调用串行化（该库全局缓存读路径非并发安全）。
- 新增 `core/tag`（T5，可选件不进 preset）：通用标签，表 `tag_items` / `tag_links`；
  标签按用户隔离、名字大小写不敏感去重，对象用 `owner_type + owner_id` 挂标签；
  提供 `Ensure`/`SetForOwner`/`TagsForOwner`/`OwnersByTag`/`List`/`Delete`/`SetColor`
  与 `/api/tags*` 路由。
- 新增 `core/ai`（T0 纯件）：OpenAI 兼容的文本/视觉客户端 `Chat`/`Vision`/`ExtractText`，
  支持图片 data URL 或外链、JSON 模式、用量返回、429/5xx 退避重试与超时；
  不绑定厂商 SDK，错误里带状态码与厂商 message，不含密钥。
- 新增 `core/docx`（T0 纯件）：`ExtractText` 读正文，`Fill` 把 `${key}`/`{{key}}`
  占位符替换后写回新 docx；支持占位符被拆到多个 `<w:t>`、页眉页脚、XML 转义，
  zip 部件与压缩炸弹有上限；旧版 .doc 给出明确提示。
- 前端 `web/vue/` 由 14 个扩到 **18 个**：新增 `DateField`（原生日期）、
  `TimeField`（原生时间，分钟/秒粒度）、`Drawer`（桌面侧滑/手机底部 sheet）、
  `UserPermission`（配套 `core/iam` 的完整管理页：用户列表 + 岗位增删改 + 权限矩阵 +
  分配岗位 + **用户级权限覆盖**——关闭跟随岗位、打开单独勾选，对应 `PUT /iam/users/:id/caps`）。
  `DataTable` 修正操作列标题与单元格的右对齐（`.af-table th.af-th-actions`
  选择器优先级不足）。用真实 Vite 预览页做桌面 1440 与 375 手机截图自审，并用
  无头浏览器真实点击走完「建岗位 → 勾权限 → 分配 → 删除在用岗位被拒 → 解绑后删除 →
  重复编码报错」以及「用户单独权限：跟随岗位 → 单独设置 → 回显 → 恢复跟随」全流程，
  无 JS 报错、无横向溢出。
- `internal/corecheck` 登记 `lunar`（T2）、`tag`（T5）、`ai`/`docx`（T0 纯件）。
- 测试：农历已知节日与闰月、标签去重/隔离/替换/反查/HTTP、AI 请求形状/视觉 data URL/
  错误重试/超时/图片上限、DOCX 读取/单段与跨段替换/转义/页眉/缺键保留/超大输入。

### 用户与权限模块（core/iam）

- 新增 `core/iam`：把「岗位（角色）管理 + 用户挂岗位 + 用户级权限覆盖 + 有效权限解析」
  收成一个可插拔域模块。注册、登录、用户增删改密仍由 `core/user` 提供，本件不重复实现。
- 三张表（均 `BundleAdvisory` 提示档）：`iam_roles`（编码/名称/说明/能力 JSON）、
  `iam_user_roles`（用户-岗位多对多，唯一键去重）、`iam_user_caps`（用户级覆盖，
  无行=跟随岗位、`[]`=显式零权限）。用户删除时由底座清理钩子一并清掉关联行。
- 判定顺序：全局管理员/超管角色 → 用户级覆盖 → 岗位能力并集 → authz 角色默认。
  没挂岗位的用户与旧行为完全一致，引入本件不会突然把人锁在门外。
- 管理面：`GET/POST/PUT/DELETE /api/iam/roles`、`PUT /api/iam/roles/:id/caps`、
  `GET /api/iam/users`（用户+岗位合并视图，不返回密码/API Key）、`GET /api/iam/users/:id`、
  `PUT /api/iam/users/:id/roles`、`PUT /api/iam/users/:id/caps`（`null` 清除覆盖）、
  `GET /api/iam/me`（任何登录用户看自己的岗位与有效能力）、`GET /api/iam/permissions`。
- `iam.Middleware(db)` 解析当前用户权限并写入 `authz` 上下文，业务守卫继续用
  `matrix.Require("bill:create")`；未配置矩阵时原样放行，解析失败按无权限处理（失败关闭）。
- `core/authz` 新增 `IsSuperRole`，上层模块不必猜管理员角色名。
- 测试：岗位 CRUD/编码与能力校验、重复编码、用户挂多岗位的并集与矩阵顺序、
  覆盖优先与清除、管理员全权限、越权分配拒绝、删除在用岗位拒绝、中间件放行/拒绝、
  HTTP 全链路、用户删除清理、未配置矩阵行为。

### 附件、CSV 与 ZIP（core/attachment / core/csvx / core/zipx）

- 新增 `core/attachment`：上传落盘沿用 `core/upload`，本件登记归属（`owner_type/owner_id`）、
  原名、大小、MIME，并提供鉴权下载/删除、按归属替换与清理。删除只删记录并返回路径，
  由 `core/filegc` 延迟删文件；默认「个人附件」语义（只看得到自己传的），团队共享传
  `Options.Authorize`。非图片下载强制二进制与 attachment，不把上传文档当页面执行。
- 新增 `core/csvx`：CSV 读取件，自动识别 UTF-8 BOM、UTF-16、GB18030/GBK，
  输出 `[][]string` 直接接 `core/importer`；NUL 字节按二进制拒绝，默认 5 万行上限。
- 新增 `core/zipx`：业务侧 ZIP 导出薄封装，流式打包、压缩包内条目名防越界、
  同名自动改名、文件数/默认 1 GiB 体积上限、`ServeDownload` 直接写 HTTP 响应。
- `core/upload` 抽出 `SaveFile`（校验 + 落盘 + 返回公开路径/MIME/大小），上传入口与
  附件模块共用一份规则；新增 `ErrInvalidFile` 区分用户输入错误与落盘错误。
- 测试：附件上传/列表/替换/删除/越权下载与删除、路径穿越拒绝、数量上限、
  CSV 四种编码与上限/二进制拒绝、ZIP 打包/同名/越界/上限/下载响应。

### 回收站（core/trash）与文件清理 outbox（core/filegc）

- 新增 `core/trash`：登记制回收站。业务表只要有 `ID` 与 `gorm.DeletedAt`，在 init 里
  登记一个 `Kind`（名称、中文名、模型、标题、归属字段）就获得：回收站列表与分页、
  按归属过滤、恢复、彻底删除、清空、按保留期自动清理。`OwnerField` 同时用于
  越权删除拦截（`Delete` 会核对归属）；`BeforeRestore` 与 `AfterPurge` 钩子留给业务
  做级联恢复与附件清理。管理面挂 `GET /api/trash/kinds`、`GET /api/trash`、
  `POST /api/trash/:kind/:id/restore`、`DELETE /api/trash/:kind/:id`、`DELETE /api/trash/:kind`；
  保留期读 sysconfig `trash_retention_days`（默认 30 天，0 表示不自动清），每日 04:40 清理。
  登记时校验模型必须有 `gorm.DeletedAt` 与 uint 主键、类型名合法、不得重复，配置错了启动即 panic。
- 新增 `core/filegc`：文件清理 outbox。业务删除记录时 `filegc.Enqueue(db, 相对路径...)`
  登记，后台任务按宽限期（默认 1 小时）与 1/2/4/8… 分钟退避重试再删；同路径重复登记只留一条，
  文件不存在视为成功，绝对路径与 `../` 越界路径直接丢弃并记日志，失败超过上限丢弃记录。
  应用启动时 `filegc.RegisterJob(db, filegc.Options{Root: 上传目录})` 一处接入。
  与 `core/trash` 的 `AfterPurge` 组合，彻底删除记录时顺手清附件，不留孤儿文件。
- `corecheck` 登记 `trash`（T5 可选件）与 `filegc`（T5）；两者都不进 `preset/standard`。
- 测试：软删除/列表/恢复、归属过滤与越权删除拒绝、彻底删除与清空、保留期清理（含 0 天关闭）、
  非法登记 panic、HTTP 路由；文件清理的宽限期、越界路径、文件缺失、失败退避与上限丢弃、
  重复登记去重、路径拼接安全。

### 维护模式（core/maintenance）与图片缩放（core/imagex）

- 新增 `core/maintenance`：备份恢复、升级与批量迁移期间把业务请求挡在门外的开关。
  开关落 `system_configs`（`maintenance_mode` / `maintenance_message`），不新增表；
  `Middleware` 在维护期间返回 503 + `Retry-After: 60`，健康检查、版本、认证、
  bootstrap、公开配置与维护接口默认放行，管理员（`role=admin`）默认放行；
  管理面挂 `GET/PUT /api/maintenance`。配套新增业务码 `CodeServiceUnavailable=503`。
- 新增 `core/imagex`：`Resize` / `Thumbnail` 两个纯工具函数，头像裁剪、缩略图上传、
  导出图统一走它。解码前先 `image.DecodeConfig` 按像素数拦解压炸弹，支持
  JPEG/PNG/GIF/WebP 输入、JPEG/PNG 输出，只缩不放，质量可配。
- `corecheck` 登记 `maintenance`（T5 可选件）与 `imagex`（T2），两者都不进
  `preset/standard`——不用就不链接。
- 测试：维护模式放行/拦截/管理员/说明文案/管理接口读写；图片缩放保持格式、
  不放大、缩略图等比、非法与超限输入拒绝。

### 数据库驱动层（换库不改代码的第一块地基）

- 新增 `core/dbdriver`：**驱动注册表 + 能力位（Caps）+ 元数据内省接口**。
  默认只内置 SQLite（`core/database` 空白导入 `dbdriver/drvsqlite`，既有应用与测试一行不改）；
  `drvmysql` 与 `drvpostgres` 按需空白导入，不导入就不进二进制——与本轮按需装配同一原则。
- 新增启动参数 `-db-driver`（默认 sqlite）与 `-db-dsn`（服务型库连接串），同时支持环境变量
  `DB_DRIVER` / `DB_DSN`。`database.InitDB(path)` 签名不变，另加 `Open/OpenWith/Dialect/Capable`。
- 把散在外层的方言语句全部收进驱动：`core/backup` 的 `VACUUM INTO` 改 `dbdriver.Snapshot`、
  `PRAGMA wal_checkpoint` 改 `dbdriver.Checkpoint`、包内表/列探测与 `integrity_check`
  改 `dbdriver.Introspect(...)`（顺带把表名送进 `PRAGMA` 前加了标识符校验）。
  `core/database/fingerprint.go` 改成纯转发，SQLite 专有 SQL 归 `drvsqlite`。
- **未知驱动绝不兜底**：`-db-driver postgres` 但没导入该驱动时报
  「驱动未登记：postgres（本次构建登记的驱动：sqlite）」并退出，实测不会生成任何库文件。
  兜底成 SQLite 会把数据写进另一个库，是最难查的一类事故。
- MySQL 驱动额外拦一件事：DSN 里没有 `charset=utf8mb4` 直接拒绝启动（否则中文与 emoji
  静默写坏，恢复出来是问号）。
- 能力位如实反映现状：`PhysicalSnapshot` / `DatabaseFile` / `CheckpointBeforeSwap` /
  `FulltextCJK` 在 mysql、postgres 上都报 **false**，`StringEquality` 分别是 `ci` 与 `binary`。
  整目录数据包与单库文件恢复入口新增 `requireDatabaseFile` 能力闸，服务型库会拿到
  「请改用逻辑导出 cmd/dbmigrate」的明确错误，而不是打出一个缺主库的空包。
- `internal/corecheck` 新增 `DialectLiteralHits` 门禁：`VACUUM INTO`、`PRAGMA`、`sqlite_master`、
  `journal_mode(`、`busy_timeout(`、`AUTOINCREMENT`、`wal_checkpoint` 只许出现在
  `core/dbdriver/` 下；例外必须写理由（backup 的三个文件因 `DatabaseFile` 闸、search/fts5 因构建标签）。
  扫描只看代码不看注释——不分注释会一片假阳性，假阳性一多真违规就被淹掉（这条我自己踩了一次）。
- 新增测试 12 条：驱动注册表（未知驱动、空名走默认、同名 panic、负数池、Cap 失败关闭）、
  SQLite 驱动（快照+检查点往返、指纹对表与索引都敏感、内部对象不计数、非法表名拒绝、integrity 检查）、
  MySQL / PG（能力表如实、缺 DSN 报错文案、不支持物理快照要指出替代路线）。
- **边界要说清**：MySQL / PG 只做过离线单元验证，本机没有可连实例（无跑着的 MySQL/PG，
  Docker 守护未启动）。真连之后才能把 `FulltextCJK` 等改成按实际探测，并补跨库集成测试矩阵。

### 前端组件模板补齐（表格 / 分页 / 表单 / 指标卡）

- `web/vue/` 从 6 个模板扩到 14 个，新增：
  `PageHeader`（页头）、`StatCard`（指标卡）、`EmptyState`（空态）、`FormField`（表单行）、
  `TextField`（文本输入）、`SelectField`（下拉）、`Pagination`（分页）、`DataTable`（表格）。
- `DataTable`：桌面粘顶表头、列对齐、数字 tabular-nums、加载骨架、空态；**手机自动切卡片列表**，
  `#cell-<key>` 与 `#actions` 插槽复用；`Pagination` 手机只保留上下页与「第 x/y 页」。
- 全部只用 `--af-*` 令牌（墨青靛：`--af-primary #4f46e5` / `--af-page #f1f5f9` / `--af-side #0b1120`），
  输入框 16px、纯图标按钮带 aria-label，不含原生弹窗、emoji 图标或紫白渐变。
- 用 Vite + Vue 3 起了真实预览页（示例账单管理台），桌面 1440 与 375 宽 iframe 各截图自审：
  指标卡数值不再换行、手机表格切卡片、工具条搜索独占一行、状态与重置并排、无横向滚动。
- `check-web-conventions.mjs` 扫 `web` 26 个文件 0 命中。

### 公开分享令牌（core/share）与审核状态机（core/review）

- 新增 `core/share`：面向免登录只读页、公开表单、租客门户。令牌 32 字节随机、
  库里只存 SHA256；支持有效期、限次与撤销，`Resolve` 原子递增次数，并发下按当前
  次数/上限判断；过期与撤销超过 30 天的记录每日清理。
  管理面提供 `POST/GET /api/shares` 与 `DELETE /api/shares/:id`，公开页在业务 handler
  里调 `Resolve` 拿到 `Grant` 后自行校验资源类型与 ID。
- 新增 `core/review`：提交 → 待审核 → 通过/驳回/撤回四态；同一资源已有待审记录
  拒绝重复提交；驳回必须填原因；只有 pending 能流转，非法流转返回
  `ErrInvalidTransition`；提供 `Submit/Decide/Cancel/Get/List` Service 函数，
  HTTP 面与审核权限由业务决定。
- `corecheck` 登记 `share`（T5 可选件）与 `review`（T5）；share 的清理任务随件装配。
- 测试：令牌创建/解析/限次/过期/撤销/他人撤销拒绝/并发计数/清理；审核提交/重复提交/
  通过/驳回原因/撤回/非法流转/列表过滤/参数校验。

### 金额与分位纯件（core/money）

- 新增 `core/money`（纯件、零第三方）：金额统一用分（int64），不使用 float。
- `MulDiv` / `ApplyBasisPoints`：乘法除法一步完成、远离零四舍五入，中间结果走
  `math/big` 防 int64 溢出；`RoundToYuan` 支持不抹零、向下、四舍五入、向上四种口径。
- `Allocate`：按权重分摊，最大余数法保证各份合计严格等于总额；负总额（退款/冲减）同样成立，
  权重为空的错误输入直接拒绝。
- `Parse` / `Format` / `FormatThousands`：解析 `¥1,234.56` 等常见输入，超过两位小数报错；
  输出保留两位小数并可加千分位。
- 测试：四舍五入（正负/半进位）、万分比、四种抹零、分摊合计与余数顺序、错误权重、
  解析/格式化往返、千分位。

### 幂等键中间件（core/idempotency）

- 新增 `core/idempotency`：写路由挂 `Middleware(db, Options{})` 即生效，客户端带
  `Idempotency-Key`（可配置头名）即可安全重试。
- 同 key + 同方法/路径/请求体：回放第一次的 2xx 响应（状态码、Content-Type、body），
  并加 `Idempotent-Replayed: true`；同 key 换了请求体返回 409。
- 只缓存 2xx；4xx/5xx 与响应体超过缓存上限（默认 512KiB）时释放 key，允许修正后重试。
- 并发占键靠 `(user_id, key)` 唯一索引；处理中记录超过 5 分钟视为僵死，可重新占用。
- 每日 04:20 清理过期记录；未认证请求与未带键请求原样放行。
- 新增通用业务码 `409`（HTTP 同义码），`response.CodeConflict` 可直接用。
- 测试：同请求回放、异请求冲突、错误响应不缓存、无键放行、短键拒绝、
  僵死处理重试、过期清理。

### 异步任务/导出产物框架（core/task）

- 新增 `core/task`：任务表（状态/进度/参数/产物/错误/起止时间）+ 有界队列 + 可配置 worker 数；
  业务在 `init()` 里 `task.Register("export.bills", handler)`，发起时只给 `kind + payload`。
- HTTP 面统一提供：`POST /api/tasks` 发起、`GET /api/tasks` 列表、`GET /api/tasks/:id` 详情、
  `GET /api/tasks/kinds` 已注册类型、`POST /api/tasks/:id/cancel` 取消、
  `GET /api/tasks/:id/download` 下载产物；全部按 `user_id` 隔离。
- handler 现场提供 `Run.Progress(percent,msg)` 与 `Run.WriteArtifact(name,data)`；
  产物写在 `<data-dir>/tasks/<id>/`，文件名做路径穿越校验，下载走
  `Content-Disposition: attachment`。
- 取消：待执行直接标记取消；执行中通过 `context` 通知 handler，状态以库里为准，
  结束后不会被 worker 覆盖。
- 可靠性：worker panic 转失败；服务重启把 `running/pending` 标记为「重启中断」；
  每日 04:10 清理超过 7 天的结束任务与产物目录；队列满时快速失败并给中文提示。
- 装配：`preset/standard` 默认带上；`corecheck` 登记 T6 与可选件，server 不直接 import。
- 测试：成功产物与下载隔离、失败、取消执行中任务、payload 透传、未知类型、重启恢复、
  过期清理、产物文件名穿越拦截。

### XLSX 读写与通用导入框架

- 新增 `core/xlsx`：基于 `excelize v2.11.0` 的薄封装，`ReadRows/ReadFile` 读成
  `[][]string`，`WriteRows/WriteFile` 写回；单元格统一 `SetCellStr` 按文本落盘，
  `=CMD(...)` 之类不会被当公式执行；默认 5 万行上限，读写都校验。
- 新增 `core/importer`（纯件、零第三方）：表头按 `Label`/`Aliases` 映射，
  必填、整数、小数、布尔、日期与自定义校验；错误带真实表格行号与列名；
  全空行跳过、错误条数上限可配；日期兼容 `2026-12-13`、`2026/12/13`、
  `2026年1月2日` 与 Excel 序列号。
- 组合方式：`rows := xlsx.ReadRows(...)` → `res := importer.Parse(rows, schema, ...)`
  → 应用按 `res.Rows` 落库、按 `res.Errors` 展示逐行错误。
- 依赖治理：`core/xlsx` 登记为 T2（第三方实现层），`core/importer` 登记为 T0 纯件；
  `make boundary` 通过。不 import `core/xlsx` 的应用不会把 excelize 带进二进制。
- 测试：XLSX 往返（中文/emoji/公式样文本/工作表名/行数上限/文件读写）、
  导入映射与别名、缺必填列、必填/类型/自定义校验、空行跳过、错误上限、日期序列号。

### 基础安全头与上传档位

- `core/middleware` 新增 `SecurityHeaders()` 并默认挂进 `core/server`：`nosniff`、
  `X-Frame-Options: SAMEORIGIN`、`Referrer-Policy`、`Permissions-Policy`，HTTPS（含可信
  `X-Forwarded-Proto`）时追加 HSTS。CSP 刻意不下发——各应用首帧主题脚本是内联的，
  统一收紧 `script-src` 会把它们打掉，需要 CSP 的应用自行按资源清单加。
- `core/upload` 增加上传档位：`-upload-profile image|document|all`（默认 `image`，
  保持历史行为）与 `-upload-max-mb`（默认 20）。`document` 走扩展名白名单，
  `all` 走脚本/可执行/网页类扩展名黑名单；网页与 SVG 载荷一律拒绝。
- 静态服务对非图片附件强制 `Content-Disposition: attachment`，图片仍内联，
  避免浏览器把上传文档当页面执行。
- 测试新增：文档/压缩包上传、HTML/SVG/无扩展名拒绝、all 档拦截 exe、
  附件下载头与图片内联、安全头与 HSTS 条件。

### 通知渠道扩展（SMTP / 钉钉 / 飞书 / 企业微信）

- `core/notify` 从「站内 + Webhook」扩到六类渠道：新增 `smtp`、`dingtalk`、`feishu`、`wecom`。
  站外渠道统一走 `config` 对象，Webhook 保留原来的 `url` 兼容写法。
- SMTP 支持 `starttls`（默认）/ `ssl`（465）/ `none`（内网明文），发件人与收件人按 RFC 5322
  校验，中文标题走 RFC 2047；连接、握手、认证、DATA 全部带超时。
- 钉钉按官方规则对 `timestamp + "\n" + secret` 做 HMAC-SHA256 加签并拼进 URL；
  飞书按官方规则生成 `timestamp + sign` 放进 JSON 体；企业微信直接发 text 消息。
- 轮询重试从「只重投 Webhook」改为按渠道类型通用重投；4xx 仍快速失败，5xx/网络错误按
  2/4 分钟退避。
- 渠道配置对外展示时把 `password`/`secret` 打码并标记 `secret_set`；编辑时留空沿用旧值，
  避免回填一次就把凭据覆盖成空。
- 测试新增：钉钉/飞书（含签名）/企业微信投递、SMTP 端到端（本地假 SMTP 服务）、
  渠道类型与配置校验、密码打码与留空保留。

### 三库真机验证（OrbStack PostgreSQL 16 / MySQL 8.0，同日跟进）

- 同一份 examples/minimal 二进制只换 `-db-driver`/`-db-dsn`：三库注册、登录、中文与 emoji
  读写、二维码、搜索、空间、业务配置、重启持久化全通；备份入口在 MySQL/PG 返回能力报错并
  指路逻辑导出；**未知驱动不兜底**与**迁移守卫在文件库外自动放行+警告**都按设计生效。
- 修掉真机炸出的五类跨库缺陷（全部有回归测试）：
  ① `key` 保留字裸 SQL 三处 + businessconfig 反引号列名五处（MySQL 1064 / PG 语法错）→
  统一 map 条件；`internal/corecheck` 新增 `ReservedColumnHits` 门禁，注入违规实测会红。
  ② 六处被索引 string 列没写 size（MySQL 1170 BLOB/TEXT 不能进索引）→ 补 size，SQLite 老库零影响。
  ③ `CREATE/DROP INDEX IF EXISTS` 非 MySQL 语法 → 改 `Migrator().HasIndex` 先判再建，
  并**传模型结构体而非手抄表名**（qrcode 手抄错表名导致静默漏删索引，被 -race 回归抓到）。
  ④ PG 重启报 `cached plan must not change result type`（pgx 计划缓存 vs AutoMigrate DDL）→
  drvpostgres 默认追加 `default_query_exec_mode=describe_exec`（用户显式给了就不覆盖）。
  ⑤ MySQL 迁移派生表缺别名（Error 1248）→ 补 `AS dupes`（三库兼容写法）。
- 新增 `//go:build integration` 门控的三库集成测试（drvpostgres 含 cached-plan 复现场景；
  drvmysql 含保留字 map 查询、HasIndex 判断、utf8mb4 往返、坏 DSN 拒绝），无 DSN 环境变量自动跳过。
- **用户名大小写统一（用户拍板：未上线无存量，直接按新语义改）**：MySQL 不敏感 / PG 敏感 /
  SQLite 半敏感导致同一条注册三家结果不同。现在 `database.NormalizeUsername`（小写+去空白）
  为唯一规范，Register/Login/CreateUserByAdmin/BindFnOS*/LoginWithFnOS/安全找回三函数/
  space 加成员/飞牛身份构造（handler 两处出口）全部接入；`database.FindUserByUsername`
  作为应用侧统一查询入口导出。昵称不受影响（展示仍带大小写）。
  测试：user 3 条（写入读出、管理建号、FindUser 语义）+ security 1 条（找回大小写一致）；
  **双真库对跑剧本**：MySQL 与 PostgreSQL 同步骤同结果（混合注册 0、变体注册 1001、
  全大写登录 0、入库 casemyx 小写）。
- 迁移守卫的隐性缺陷同日修掉：服务型库没有物理快照能力时，旧实现会**拒绝启动**——
  等于"换库后永远不能升级"；现在改为放行并 WARN 提示自行 pg_dump/mysqldump（cmd/dbmigrate 落地后接管）。

### 换库拼图最后一块：cmd/dbmigrate 迁移引擎与界面 API

- 新增 `core/migrate`（T6 件）：跨库数据迁移引擎。逐表在目标事务里「清空→流式批量拷贝→
  当场核对目标行数→回源二次核对」——迁移期间源表被写过就回滚该表报错，绝不交半致数据；
  目标非空表一律拒绝覆盖。类型转换经 `dbdriver.SchemaIntrospector` 的逻辑类型词
  （新增 `Columns`/`AllTables` 内省，三驱动全部实现：sqlite PRAGMA / 两库 information_schema），
  引擎本体零方言字面量。拷完自动重置目标序列：pg setval（**同时认 nextval 默认值与 identity
  列**——只认 nextval 会漏 GORM 新版建的 identity 表，真机第一条插入就撞主键，实测抓到）、
  mysql ALTER AUTO_INCREMENT。
- 三个入口共用引擎：管理端 API `GET/POST /api/migrate/{drivers,plan,run}`（run 需确认词
  MIGRATE；DSN 只在请求内存、错误统一脱敏、绝不落日志）；`cmd/dbmigrate`（-dry-run 出
  逐表计划表，-yes 脚本模式）；应用内 tools 脚本（业务表模型集在应用手里，5 行接线）。
- `preset/dbswitch`：一行开关=迁移件+MySQL+PG 驱动；与 preset/standard 正交。
  **preset 两个包首次纳入 corecheck 治理**（go list 扩扫 ./preset/...，白名单登记依赖边——
  之前 standard 其实是治理盲区，本轮补漏）。
- `database.AllModels()` 导出：Prepare 模式在目标库重放本进程模型集建表。
- qrcode/notify/update/space 补齐 model 表声明（迁移计划里 5 张「未登记」表暴露的欠账，
  各自独立 specs.go，件被导入即登记）。
- 真库端到端（SQLite 文件→PostgreSQL 16 本机实例，走**管理 API**）：注册+扫码造数据→
  plan 16 表含归属与挡下原因→ run（prepare=true 自动建表）→ PG 实查 users=mig3|admin、
  system_configs 24 行、qr_code_stats 1 行、迁移后新插入 id=2 无缝续号；空表全部
  skip-source-empty。集成测试双真库（sqlite→pg、sqlite→mysql）全链路：12 行含 NULL/bool/
  bytes/中文、序列撞号检查、重跑被目标非空挡下。

### core/model：表元数据注册表（模型层的骨架）

- 新增纯件 `core/model`（T0，零第三方依赖）：每张表一处声明 Table/Owner/Bundle(必需·提示·不校验)/
  Comment。此前同一事实散在三处——backup 包两个切片、各件 feature.go 的 BundleTables 回调、
  模型自己的 TableName()；手抄漂移已真实咬过人（qrcode 索引表名抄错静默漏删）。
- `feature.BundleTables` 钩子整套删除：件改在自己的 init（固定表名）或 AfterMigrate（带应用
  前缀的动态表名，如 businessconfig）里 model.Register；backup 的 RegisterBundleRequiredTable/
  RegisterBundleAdvisoryTable 保留为转发注册表的兼容入口（非法表名行为从「记日志跳过」
  升级为「当场 panic」——表名要进 manifest 与恢复校验，混到恢复日才炸更糟）。
- `core/database` 五个核心模型补显式 TableName()（users/system_configs/upgrade_records/
  security_questions/audit_logs）并在 init 登记 spec：users 与 system_configs 为必备档
  （恢复缺了拒绝，与单库备份 verifyBackupFile 同口径），其余不校验。
- 新增 `GET /api/tables`（管理员）：表名/归属/档位/说明，排障与 cmd/dbmigrate 的同一数据源。
- 测试隔离助手 `model.Snapshot()/Restore()`（仅回归用例使用；业务调用等于清空恢复校验清单）。
- 脚手架生成的业务模板 init 里带 model.Register 示例（提示档 + Owner=app:<模块> + 选择口径注释）；
  生成物实测 build/vet 通过。
- 顺带修一处历史侥幸：bundle_restore_test 的必备表用例原本不清理全局清单，靠文件执行顺序
  躲过污染；注册表化后必须显式 Snapshot/Restore，`-shuffle=on` 连跑验证顺序无关。
- 治理表新增 model（T0 纯件）与各件新边；core/server 传递件数 22 → 23（预算 25）。
- 验证：model 5 条用例（非法输入 panic、冲突 vs 幂等、档位视图、人话名、framework 地基）；
  backup 全包 `-shuffle=on` 稳定；真机 `/api/tables` 返回 8 张表（framework 5 + preset 装配的
  authz/businessconfig/timeline，件不导入即不出现）；大写登录规范化顺带复验通过。

### 数据安全：改表结构之前自动拍快照（补齐规范要求的最后一环）

- 规范早写着「升级前做全盘备份」（父仓库 `data-migration-safety.md`），但底座此前只在
  **恢复**时自动拍快照，**改表**之前什么都不做——真正容易把库改坏的恰恰是改表那一刻：
  `AutoMigrate` 会按模型悄悄加列建索引（这类变化不进 `upgrade_records`，只看"有没有待执行
  迁移"永远发现不了），而声明式迁移里一条写坏的 ALTER 在 SQLite 上大多不可回滚。
- `core/feature` 新增 **`BeforeMigrate`** 钩子（在 AutoMigrate 与 RunUpgrades 之前跑，
  任一件失败即终止启动）；`core/backup` 用它实现迁移前快照。
- 判断两条腿：① 有尚未执行的声明式迁移（`database.PendingUpgrades`，与 `RunUpgrades`
  共用同一个 `planUpgrades`，避免"要不要备份"和"会不会动结构"两套判断日后分叉）；
  ② 库结构指纹与上次记录不一致（`database.SchemaFingerprint`：表**与索引**的 DDL 归一化后
  sha256——只数表会漏掉 GORM 最常见的加索引）。迁移落定后由 `AfterMigrate` 写回
  `schema_fingerprint`（internal 配置键，配置接口既不返回也不允许写）。
- 三条降噪规则（都是真机验证逼出来的）：全新空库不拍（没东西可保，还会留个空备份让人
  误以为已备过）；结构没变不拍（否则每次启动堆一个文件）；dev 构建（版本号非法、读不出
  迁移清单）只记日志不瞎猜，交给指纹那条腿。
- 新配置 `backup_before_migrate`（默认开）。与自动备份并存不冲突：那是按频率留档，
  这是改结构前的那一份。
- 真机验证（生成的对照应用，先关掉自动备份避免混淆）：首装 1 份（自动任务）→ 模型加
  `uniqueIndex` 再启动 +1 份并记日志「检测到库结构与上次启动记录不一致，已先行备份」→
  无变化再启动不增 → 关掉开关后改结构不增。单测 9 条边界，含"快照失败必须拒绝启动"。
- 修一个静默失效：`recordSchemaFingerprint` 因文本替换锚点没匹配上，一度根本没接进
  `AfterMigrate`——函数级单测全绿而真机每次启动多拍一份。因此新增**接线级**测试
  `TestBackupFeatureWiringRecordsFingerprint`：从注册表走件钩子，验证指纹真的落库。

### 按需装配（本轮主线）

- `kit/` → `core/`：一个 git 仓放全部件，「核心」落到目录与文档上；仓库名与模块路径不变。
- 新增 `core/feature`：**可插拔件注册表**。backup / businessconfig / notify / search / space /
  stats / timeline / update / authz 九个件改为自己 `init()` 登记（建表、迁移后准备、挂路由、
  启动动作、关停钩子），`core/server` 只遍历注册表——**不再直接 import 任何可插拔件**。
  注册表自己零内部依赖（不 import core/config，需要递给件的字段摊平在 Context 上），
  否则「依赖严格向下」会在这里断掉。
- 新增 `preset/standard`：想要全家桶就一行空白导入；不导入的件既不建表、也不挂路由、
  也不会进二进制。`feature.Disable("stats")` 支持不改 import 的临时停用，且**停用沿依赖链
  传递**（关掉 space，timeline 与 search 一起不装配，与 `apps.Unavailable` 同口径）。
  实测：`core/server` 传递件数 29 → 20；一个真实生成的对照应用带 preset 是 34 件 / 17 张表 /
  23.5 MB，删掉那一行是 28 件 / 11 张表 / 22.9 MB，且时间线、备份、通知、自更新四组接口直接
  404。按需省下的是件数、建表与对外暴露的接口面，体积只省 0.6 MB（地板价是 gin+gorm+CGO
  SQLite；只用纯件的独立程序实测 1.6 MB）。另：打包脚本补 `-s -w`，同一产物 27 MB → 17 MB。
- 新增纯件 `core/codes`（业务码唯一真源）与 `core/export`（CSV 转义、BOM、RFC 5987 下载名、
  公式注入防护的纯逻辑）：`core/response` 与 `core/utils` 保留同名导出做薄封装，既有应用
  一行不用改，但命令行与单元测试从此不必为了一个常量背上整个 gin。
- 新增 `internal/corecheck` + `cmd/corecheck` + `make boundary`：用真实 import 图校验
  ① 依赖必须严格向下（层级由依赖图反推，不再是手写的 L0–L4）；② 每个件的内部依赖白名单，
  **新增内部依赖默认拒绝**；③ 纯件零第三方（判定口径：import 路径含点即第三方）；
  ④ 业务码不得裸写；⑤ 装配件的件数与第三方数预算；⑥ `core/server` 不得 import 可插拔件。
  已进两套 CI 与 `make all`，另有注册表 89% 覆盖 + 六项门禁测试。
- `core/search` 新增 `SetSpaceMiddleware(factory)`：空间上下文由装配层注入，本件继续遵守
  「不 import core/space」的同层纪律（接线放在 `core/preset/standard`）。
- 打包脚本补 `-ldflags "-s -w"`：脚手架生成的 `build-all.sh` 与 `build-fnpack.sh` 此前漏了
  （只有 Makefile 有），产物因此白胖 37%。
- 顺带修：`core/search/layering_test.go` 的判断逻辑硬编码 `kit/` 前缀，改名后会误报，已改
  `core/`，并放行登记文件 `feature.go` 的 `init()`（那正是它的用途）。

> 本小节随本轮底座完善累积，**尚未打 tag**：应用要提前用这些能力，按父仓库记忆
> `appforge-library.md` 的口径临时用 `replace github.com/TechFunWay/appforge => ../appforge`
> 指本地源码，发版时改回正式版本号引用。

### 新增

- **飞牛双入口下沉到底座**（2026-12-07 全应用默认架构，此前只有应用各自实现）：
  `core/config` 增 `-gateway-web-dir` / `WEB_DIR` / `GATEWAY_WEB_DIR` 与 `Config.DualEntry()`，
  并在没显式指定 `-web-dir` 时按 `.` → `./www` → `./ui` → `./static/dist` 探测、显式目录缺
  `index.html` 时回退同级的另一套前端；`core/server` 新增 `entryConfigs` / `entryRouters` 与
  `RouterOptions.FnOSDirectSide`，双入口时直连 TCP 与网关 socket 各用一套路由与前端——
  直连只提供 `/api/*` 与直连前端、主动剥离 `X-Trim-*`、不注册 `/api/auth/fnos/*` 与
  `/fnos-entry.html`、不接受网关命名空间；**两个入口的未知 API 一律 404，不再回落 SPA**
  （以前 `/api/不存在` 会回 HTML 壳）。只给一版前端时保持旧的单路由行为（直连端口把 `/`
  重定向到网关前缀），存量应用升级底座不受影响。参考实现：medcare。
- `core/daemon`：**交互式 setup 与后台守护公共件**（2026-12-09 全应用规范，见技能 `app-setup`）——
  `<应用> setup / start / stop / restart / status` 一行接入（`daemon.HandleCommand(os.Args[1:])`）；
  12 项向导（监听地址、端口、数据目录、前端目录、上传目录、日志模式、限流、跨域、日志保留、
  是否关闭匿名统计、是否后台启动、是否打开浏览器），后台启动默认 Y、Windows/macOS 打开浏览器默认 Y、
  Linux 按 `DISPLAY`/`xdg-open` 判定；配置存 `<短名>.config.json`（绝对路径、0600、临时文件 +
  原子重命名），PID 存 `<数据目录>/<短名>.pid`，启动后轮询 `/api/health`（须 `code:0` 且
  `status:"ok"`）超时即回收子进程并提示日志；停止前核对 PID 对应可执行文件，过期 PID 不误杀；
  Unix 用 `Setsid`、Windows 用 `DETACHED_PROCESS + CREATE_NEW_PROCESS_GROUP`。身份全部按
  `version.Ident` 在调用时解析，包内不留任何具体应用名（含守卫用例）。
- `core/businessconfig`：**业务配置公共件**（2026-12-10 全应用口径「差异化需求一律用业务配置控制」）——
  应用在自己的 `init()` 里 `RegisterDefaults(Def{...})` 声明开关/参数，管理页按
  `GET /api/business-configs` 返回的元数据自动渲染，`PUT /api/business-configs` **只改值**
  （键、类型、标签、候选项一律不可改，多余字段直接 400），批量更新单事务原子；
  类型 `text/switch/number/radio/multiselect/json`（json 支持 fixed/hybrid 一条配置多字段），
  表名运行时派生 `<短名>_business_configs`；读侧 `Bool/Int/Float/String/Choice/Strings/JSON`
  三层回落（库值 → 注册默认 → 类型零值）并对脏值记 WARN，默认值即现有行为；
  写操作留 `business_config.update` 审计。包注释写死与 `core/sysconfig` 的分工边界。
- `core/backup`：**整目录数据包（bundle）**——主库快照 + `uploads` 等业务文件目录一起打包成
  可校验归档（`manifest.json` 记录应用身份、逐文件相对路径/大小/SHA256、`integrity_check`、
  必备表与当时上限），存放沿用既有备份目录，与单库备份并存且**不改老接口与老格式**；
  支持本地上传恢复（先全量校验再换装，换装前自动留一份恢复前快照，任一步失败逆序回滚，
  回滚不干净时保留现场并拒绝返回成功）；`RecoverInterruptedBundleRestore` 在启动接触数据前
  归位被强杀打断的恢复现场；`RegisterBundleDir / RegisterBundleRequiredTable /
  RegisterBundleReferenceRule` 让业务把自己的目录、表与文件引用规则登记进来，
  恢复前会核对「库里引用的文件包里必须有」。默认 `backup_bundle_enabled=false`，
  打开后才有这些端点，符合「冲突优先配置化」。治的是 2026-12-09 定调的
  「不能出现数据库已换、附件没换的半成品」。参考实现：rental `full_backup.go`。
- 飞牛生命周期脚本模板（`core/manifest/tmpl/fnpack`）：
  - `cmd/main` 补**启动就绪门禁**（2026-12-07）：`probe_ready` 必须读到健康接口返回的
    `code:0` 与 `status:"ok"` 才算就绪，去掉了「网关 socket 建好即就绪」的短路；`start`
    阻塞等待（默认 30 秒，可用 `FNOS_READY_TIMEOUT` 调整），进程启动即退出（含僵尸态）
    立即失败并写 `TRIM_TEMP_LOGFILE`；`status` 同时要求进程存活与健康就绪。
  - `cmd/main` 同时传两套前端：`-web-dir ${APPDEST}/www` 与 `-gateway-web-dir ${APPDEST}/ui`
    （直连目录缺 `index.html` 时自动退回 `ui`，只带一套前端的包不会白屏）。
  - `cmd/install_callback`、`cmd/upgrade_callback` 显式 `exec main start` 并等待就绪
    （命令行 `install-fpk` 没有 `TRIM_*` 环境时跳过），`cmd/config_callback` 改 `exec main restart`
    把退出码透传给飞牛。
- 新增 `core/timeline`：**家庭时间线聚合件**（M2+）。一张全家族共用的 `timeline_events`
  表把各模块的领域事件汇成一条可翻的历史；`Install(db, bus)` 订阅 `core/eventbus` 自动镜像
  （回调内 panic 隔离、落库失败只 WARN，绝不影响发布方），`Append(db, Entry)` 供业务显式写入。
  **默认关闭**（`timeline_enabled` 默认 false）：开关关的是「自动留痕」，不是让数据永久留存——
  `Append` 与保留期清理不受开关限制，否则「关了就永远不清」变成变相永久留存。
  幂等用 `(space_id, dedup_key)` 唯一键 + `ON CONFLICT DO NOTHING`（dedup_key 可由 outbox 传入，
  没给就按字段派生 sha256），重复投递只落一行。分页用 `(occurred_at, id)` 复合游标而不是
  offset（翻页期间有新行进来不会漂移也不会重读）；`occurred_at` 写入侧统一收敛 UTC，
  因为 SQLite 存的是文本、同偏移下字典序才等于时间序。
  读取 `GET /api/timeline?space_id=` 与 `GET /api/spaces/:spaceId/timeline` 两条形状等价，
  成员校验完全委托 `space.SpaceScope`（非成员与不存在的空间 **404 响应体逐字节一致**，
  不暴露存在性）；开关关闭时 404 + 业务码 1004。保留期 `timeline_retention_days` 默认 90、
  0=永久，清理任务每天 03:45 跑（与 audit 03:15、qrcode 03:35 错开夜间写峰）。覆盖率 94.4%。
- 新增 `core/search`：**全局搜索内核件**（M2+，需求 FR-107）。一个输入框搜遍全部启用模块，
  第一版 LIKE 聚合、FTS5 作为可选后端预留（带 `-tags sqlite_fts5` 编译并跑通过，覆盖率 84.9%）。
  模块在自己的 `SetupAuth` 里 `search.RegisterTable(search.Spec{...})` 声明「哪张表哪几列算正文、
  谁能看到这一行」；底座 `GET /api/search?q=&module=&kind=&limit=&backend=` 限并发 4、每源独立
  超时 1500ms、panic 隔离，**单源失败只降级**（响应带 `partial` 与逐源原因，不整单失败）。
  权限口径是「**底座不猜权限**」：`Spec.Visible` 必填，没给可见性过滤直接 panic，
  全员可见必须显式写 `Public: true`——杜绝「忘了加 space_id 条件，把全家数据搜给游客」；
  被 `core/apps` 停用的模块（含依赖链传递）不进结果且在 `skippedModules` 如实上报。
  LIKE 安全：`EscapeLike` 转义 `% _ [ ]` 与转义符、SQL 一律带 `ESCAPE`、检索词归一（含全角与
  NBSP）限 64 rune / 8 词、值全部参数绑定、表名列名走白名单正则（标识符没法绑定，只能挡），
  注入用例跑完断言表行数不变。`contract_test.go` 用 gorm logger 断言「每源恰好一条 SQL」，
  把「禁止 N+1」变成会红的测试而不是口头约定。性能是实测：2 万行单源 2ms、5 源并发 10ms、
  20 万行 1ms（候选窗口截住，成本函数是「窗口×行宽」不是表大小），100 个测试 + 4 个基准，
  覆盖率 82.5%；`layering_test.go` 钉死本包不许 import server/space/authz/config、
  不许读 `version.Ident`、不许出现 `func init()`、不许写裸业务码。

- `core/server` 默认装配接上本轮四件：时间线（模型/配置/路由/清理，并把 `eventbus.Default`
  镜像进去——应用自己 new 的总线仍可显式 `timeline.Install`）、全局搜索（`GET /api/search`）、
  权限模板（建 `authz_templates` 表并在启动时回灌，回灌失败只 WARN 不拦启动：模板是管理页的
  便利件，读不到只是少几个可套用的名字，判定链路照旧按成员 permissions 走）、
  当前空间（`GET|PUT|DELETE /api/spaces/current`）。
- **搜索的空间上下文用「尽力解析」而不是硬守卫**：`space.CurrentSpaceOptional` 解得出当前空间
  就写进上下文、解不出原样放行。直接挂会 404 的 `CurrentSpaceScope` 会把不用空间语义的应用
  （备忘录、用药管理这类单租户小工具）的搜索入口一起打死——那是把新功能做成破坏性变更。
- `core/backup` 数据包新增表改成**两档**：硬必备（缺失拒绝恢复）与「运行时提示表」
  （缺失只 WARN）。此前底座把自己每轮新增的表登记成了硬必备，后果是用户升级应用后
  再拿**升级前**打的备份包恢复会被整体拒绝（旧包里当然没有新表）——等于底座一升级
  就把用户的历史备份判成废文件。现在底座新增表走 `RegisterBundleAdvisoryTable`，
  `users`/`system_configs` 与业务模块的首日表仍是硬必备，两条都有回归用例。

- `core/authz` 新增**权限模板**（M2+，纯新增，`authz.go`/`guard.go` 一行未改）：把常用的一组
  「模块:动作」能力键起个名字，逐格勾选界面一键套用、跨空间克隆成员显式勾选。
  内置三件套 `follow_role`（permissions 写空串）/ `none`（写 `[]`）/ `all`（按矩阵权威顺序
  展开全量键）不可覆盖不可删除；自定义模板 `RegisterTemplate` / `ReplaceTemplate` /
  `UnregisterTemplate` / `GetTemplate` / `Templates`，可选落库（表 `authz_templates`，
  **opt-in**：`authz.RegisterModels()` 才进底座迁移名单，只 import authz 用守卫的存量应用
  升级后不会凭空多一张表；`LoadTemplates(db)` 启动回灌，脏行跳过记 WARN）。
  展开与克隆**完全复用既有 `Encode`/`ParseOverride` 原语**，不造第二套 resolver——
  `TemplatePermissions(key)` 展开结果与管理员手工勾选再 `Encode` 的结果逐字节一致，
  `TemplateFromPermissions(raw)` + `RegisterTemplateFromPermissions` 一步把 A 空间成员的
  显式勾选克隆成模板再套到 B 空间成员。登记时不对矩阵校验能力键（同一份模板可服务
  家庭/个人两套清单），坏模板在 `GET /api/authz/templates` 里显示 `valid=false` + 原因，
  而不是从界面消失。HTTP：`RegisterRoutes`（只读）/ `RegisterRoutesWithStore`（+维护）。
  覆盖率 96.3%（31 用例，含 8 写 4 读并发登记/覆盖/删除/展开的 -race 演练）。

- 新增 `core/refuri`：**实体引用 URI 内核件**（M2+）。跨模块引用以前是一列自由文本
  （通知的 `ref_uri` 就是这样），各模块各写格式，前端要跳转只能猜前缀。现在统一成
  `模块:实体:ID` 三段：`Parse` 严格校验（小写名、ID 段大小写敏感因为可能是令牌、总长 160 /
  ID 64 上限、非法字符一律拒），`RegisterEntityType` 让模块声明「我有哪些可引用实体、
  中文名、详情页路由模板 `{id}`」，`RegisterResolver` 注册解析器把引用翻成标题与存在性。
  失败语义分三档（未知类型 / 未注册解析器 / 解析器自身报错），调用方必须能区分
  「对象已删（显示已失效）」与「查库失败（降级）」。**只 import 标准库**，属 L0 谁都能用。
- `core/apps` 模块装配协议扩展（M2+）：`App` 新增四个可选字段（零值安全，既有模块一行不用改）
  ——`Requires`（依赖的模块 ID）、`Events`（发布/订阅的事件主题声明）、`Jobs`（定时任务声明）、
  `Summary`（一句话说明）。配套新增：`Check()` 装配期校验（模块 ID 缺失/重复、依赖不存在、
  自我依赖、依赖成环、路由前缀冲突、事件主题不合 `模块.实体.动作` 口径，**一次报全部**）；
  `Ordered()` 按依赖拓扑排序（同层保持注册顺序，稳定可复现），`SetupAll` / `SetupProtectedAll` /
  `MigrateAll` / `ShutdownAll` 全部改走这个顺序，关停按依赖倒序；`Unavailable(id)` 把「停用」沿
  依赖链传递（依赖被停用 → 本模块事实不可用），`DisableGuard` 改用它并在 1004 文案里点名缺哪些
  依赖；`MissingDependencies` / `DependencyGraph` 供前端提示「需要先开启 X」；
  `GET /api/modules` 的每个模块新增 `available`/`missing`/`summary`/`requires`/`events`/`jobs` 字段，
  `enabled`（自身开关）与 `available`（真的能用）分开，避免前端把「依赖没开」显示成正常入口。
- `core/server` 启动链路加一步 `apps.Check()`：装配有问题**直接启动失败**，不留到运行期随机 404
  （依赖没装配好的模块继续跑只会写坏数据）。

- `core/config` 与 `core/server` 新增 **`-host` 监听地址参数**（默认 `0.0.0.0` 全网卡，填 `127.0.0.1`
  只允许本机；环境变量 `HOST`，启动横幅打印实际绑定地址）。这是给 `core/daemon` 交互式 setup
  「监听地址」那一问补的落点——底座原先没有 `-host`，问了也不生效。
  `core/daemon.HostFlagName` 默认值相应从空串改为 `-host`（要关掉的接入方仍可设空串），
  **默认行为与旧版一致**（都绑全网卡）。
- 业务码集中登记在 `core/response`：新增 `CodeModuleDisabled(1004)`、`CodeLastSpaceAdmin(1005)`、
  `CodeAlreadyInSpace(1006)`、`CodeSingleFamilySpace(1007)`，`core/apps` 与 `core/space` 改为引用
  同一处真源（原有常量名保留为别名），消灭散落的裸字面量；约定 1001–1099 归底座、应用从 2001 起。
- 新应用脚手架 `scripts/new-app.sh` 大幅补齐（此前只给 7 个 make 目标，起仓要手工补 14 项）：
  - 默认端口 8914 → **8915**（8914 已被家庭管家占用），并对着父仓库端口家族表做冲突门禁，
    撞已占用端口直接拒绝生成，`FORCE_PORT=1` 才越过。
  - 生成分布式工具链：`scripts/build-all.sh`（Windows/Linux/macOS 三平台 + 产物名 `macos-` +
    Linux 走本机 zig cc、不用 Docker 编译 Go + `SHA256SUMS`）、`scripts/build-docker-multi.sh`
    （OCI 归档名带 `docker-` 前缀）、`scripts/build-fnpack.sh`（x86_64 + arm64 签名包，
    缺图标直接拒绝，未导入证书自动 `--nosign` 并警告不能上架）、`Dockerfile`、
    `deploy/docker-compose.yml` 与 `docker-compose.latest.yml`、`scripts/RELEASE-README.txt`
    （告诉用户哪个文件能装飞牛）。
  - 生成 `scripts/platform/` 的 `setup.sh / start.sh / stop.sh / restart.sh / status.sh` 与
    `启动.bat / setup.bat / 停止.bat`（CRLF），`server/main.go` 直接接好 `core/daemon` 子命令，
    Makefile 补 `setup / start / stop / restart / status / build-web / build-all / build-docker /
    build-docker-multi / fnpack / test-race` 目标。
  - 业务包示例内建一条业务配置（`<包名>_list_order`，默认值 = 现状）并在列表接口读它，
    让「差异化靠加配置」有可抄的样板。
  - 生成的 `AGENTS.md` 写进家族硬约束清单（双入口、setup 守护、前端禁原生弹窗与紧凑尺寸、
    打包三平台与 Docker Hub、数据可回滚、业务配置、验收顺序、七维复查），生成的 `README.md`
    补「安装与使用（零基础照着做）」章节骨架与产物对照表。
  - 自检扩展：生成文件齐备、所有脚本过 `bash -n`、bat 必须 CRLF、派生文件不得残留模板占位符。
  - 新增 `APPFORGE_LOCAL=<appforge 目录>`：给未发版能力做本地 `replace`（会在生成的 go.mod 里
    写明发版前必须删掉）。

### 改进

- `core/security`（登录保护与安全问题找回，310 行）**从 0 单测补到 97.8% 覆盖**：答案三态（明文 / 历史双 MD5 / `bcrypt(sha256)`）互验与迁移、72 字节边界、账号隔离与越权、并发首设与并发迁移、路由绑定与错误映射全部锁死。补的过程中修掉一个**高危缺陷**：
  `VerifyAnswers` 的迁移分支原来只要任一题走了兼容路径，就用「本次传入的原文」**无条件重写三题**——
  直接调用库的应用若按旧协议只送 `answerN_md5`、原文留空，验证虽通过，三题却被写成 `bcrypt("")`：
  正确答案永久失效、空串反而能通过验证（找回通道对知情人关闭、对空串打开）。现在改成逐题独立：
  只有「这次真的拿到原文」且「存储仍是历史格式」才回写，强哈希存储不再被降级重写，超长那一题维持原样并记 WARN（不再整次失败）。
- `core/qrcode` 去掉「逐请求永久留存原文」（审查保留项 #5）：默认只存 `sha256` 前 8 位指纹 + 字节数 + 尺寸；
  要留原文必须显式开 `qrcode_retain_content`（默认关），且原文保留期默认 7 天、硬上限 30 天，
  清理任务按 `core/audit` 模式由模块自己在 `Migrate` 里挂上（每天 03:35 + 启动补跑，被停用的模块不动数据）；
  存量老库升级路径有迁移用例覆盖。这个包同时还是「怎么写业务模块」的范本，所以顺手示范了「留存必须带保留期」。
- 新增前端公共件（此前底座前端只有两个纯模块，硬约束全靠各应用自觉）：`web/api-response.js`（统一响应解包与
  业务码文案，含「HTTP 200 但回 HTML」的 SPA 回落拦截）、`web/app-url.js`（网关前缀地址拼接）、
  `web/control-sizes.js`（手机端紧凑尺寸常量表，模板与门禁共用一份数）、`web/vue/` 六个 SFC 模板
  （确认弹窗 / 轻提示 / 通用弹窗 / 支持作者一屏弹窗 / 登录页 / 注册页首次说明折叠）。
- 新增可执行门禁 `scripts/check-web-conventions.mjs`：原生弹窗、认证表单缺 `type="submit"`、同表单多 submit、
  输入元素小字号、纯图标按钮热区不足五类，纯 Node 零依赖；`make web-check [WEB_TARGET=…]`，
  对存量应用试跑：medcare / notepad / memo 0 命中，rental 32、contract 21、lottery 28 条真实违规（供后续清理）。
- `core/security` 补测期间确认：本包**没有**登录失败锁定实现（全 core 检索无计次/阈值/锁定时长），
  公网暴露的防护目前只有 `core/server` 挂在 public 组的 IP 限流；要不要把「失败锁定」做成底座件是**待定项**，
  别把它当成已有能力。
- 库自身 Makefile 与 CI：`make all` 现在跑 `-race`、前端模块测试与前端门禁；`make tidy-check` 验
  `go mod tidy` 无漂移；`make golden` 跑 fnpack 金样对照；CI 补 windows/darwin/linux 交叉编译与
  内网地址/真实工作区路径的 grep 脱敏门禁（本库是公开仓库）。

- `core/space.RequireSpaceRole` 的 403 文案不再硬编码「家庭管理员」（底座不该带业务身份词），
  改为可覆盖的 `space.AdminRequiredMessage`，默认「只有空间管理员可以做这件事」；
  家庭类应用可在自己的 `init()` 里改回「家庭管理员」。
- `scripts/golden-fnpack` 区分「漂移」与「模板有意领先金样」：`cmd/main` 与三个生命周期回调
  领先 medcare 线上件（就绪门禁、双入口两套前端），单独计数并打印原因，其余仍逐字节金样对照。
- `core/backup` 的自动备份与恢复前置快照沿用不变；新增的数据包能力默认关闭。

### 验证

- `go build ./...`、`go vet ./...`、`gofmt -l` 全干净；`go test -count=1 ./...` 全绿；
  `go test -count=1 -race ./...` 全绿（守护、双入口、业务配置、数据包均含并发用例）。
- 交叉编译：`core/daemon` 过 windows/amd64、darwin/arm64、linux/amd64、linux/arm64；
  `core/backup` 过 linux musl（zig cc，CGO）。
- 用脚手架真实生成一个应用（本地 replace 指本仓库）并编译通过；运行后实测：后台启动与健康
  检查、直连 SPA 回直连版前端、`/fnos-entry.html` 与 `/api/auth/fnos/*` 在直连一律 404、
  伪造 `X-Trim-*` 不认、直连打网关命名空间 404、网关 socket 上前缀接口 200 且跳板页 200、
  未知 API 返回 404 JSON 而非 HTML；业务配置 `GET` 出元数据、`PUT` 只改值生效并影响列表排序、
  非法值与被禁字段一律 400、审计留痕。
- `go run ./scripts/golden-fnpack ../medcare/fnpack`：13 件一致、4 件模板有意领先（已写明原因）、
  意外漂移 0。

### 残留与后续

- 前端公共件仍未抽包（`web/` 只有 `sse-client.js` 与 `support-policy.js` 两个纯模块）：
  禁原生弹窗三件套、登录/注册页、支持作者弹窗、`/api/modules` 导航消费与主题令牌仍由各应用自写，
  目前靠生成的 `AGENTS.md` 硬约束清单兜着。
- 数据包打包/恢复目前是同步 HTTP（有体积与条目上限兜底），未做任务化与进度查询；
  自动定时仍只出单库快照。
- 同数据目录多进程并行恢复不在保证范围内（进程内互斥），需要这类部署的应用自己加锁。
- Windows 守护只做了交叉编译与类型检查，`DETACHED_PROCESS` 变更需在 Windows 实机复跑一次。

## v0.0.6

### 新增

- `core/space`：**空间域内核件**——用户↔空间↔成员↔角色四层（spaces / space_members
  复合唯一键、left_at 软删除与重加复活、最后一名管理员守卫 422/1005）；`SpaceScope`
  中间件实现「非成员 404 不暴露存在性 → 成员写 authz 上下文」的两层守卫第一层
  （全局 admin 自动提升为空间 admin，开源多租户部署前需复评）；空间管理路由
  `POST/GET /api/spaces` 与成员管理 `/api/spaces/:spaceId/members`。
- `core/eventbus`：**进程内领域事件总线**——`module.entity.action` 三段主题、同步分发 +
  panic 隔离、`SubscribeAll` 通配订阅（家庭时间线落库用）。
- `core/notify`：**通知中心**——站内（outbox + SSE）与 Webhook 渠道、渠道配置 cryptfield
  加密落库（编辑回填解密）、「事件 × 渠道」偏好开关、节流合并（同锚点并入带序号）、
  投递结果落 `notify_deliveries` 并由 5 分钟调度任务重启续跑重试（4xx 快速失败）。
- `core/recurrence`：**周期任务语义层**——interval/weekly/monthly/after_completion 四类
  规则的纯函数 `Next`（月末收敛）、`CatchUp` 每日扫描补算（家务轮值、保修、体检共用）。
- `core/ical`：**iCalendar 订阅出站**——RFC 5545 构建器（转义、75 字节安全折行、
  全天/时刻 DTSTART）、每成员只读订阅令牌（哈希落库、可吊销）。
- `core/cryptfield`：**数据库字段加密**——AES-256-GCM + 域分隔 AAD，敏感列
  （证件号、Webhook 令牌）落库前 Seal、读出后 Open。
- `core/apps`：**模块装配运行面**——`GET /api/modules` 导航元数据、管理员启停端点
  （内存快照 + sysconfig `modules.disabled` 持久化、下一请求热生效）、`DisableGuard`
  对被禁用模块返回 404 + 业务码 1004（守卫拦截而非路由消失）；`DisabledLoader` 可注入，
  core/apps 单测脱库；`IsDisabled` 供定时任务/事件 handler 首行空转。
- `core/user`：**管理端建号**——`POST /api/users`（管理员）生成一次性明文初始密码、
  bcrypt 落库、`must_change_password=true` 首登强制改密（登录结果带标记、改密清除）；
  有意不受 `allow_register` 自助注册开关限制。
- `core/database`：**迁移分域**——`Upgrade`/`UpgradeRecord` 增加 `Module`，复合唯一键
  `(module, version)` 允许跨模块复用版本号；框架 0.0.6 回填迁移（NoTx）先把存量记录
  module 归一为 `app` 再建唯一索引（禁 GORM tag：AutoMigrate 先于 RunUpgrades，tag
  会让带存量记录的老库启动即失败）；`RunUpgrades` 三处版本比较全部带上模块、占位
  互斥按迁移类型区分（普通迁移事务回滚、NoTx 先执行后写记录）、`status` 列
  failed/running 启动拒绝；`UpgradeRecord` 输出补全小写 json 标签。
- `core/apps` 增加可选 `RootFallback` 直连端口根路径扩展，nil 时保持原行为。
- 备份管理补齐管理员本地上传恢复接口，上传与既有备份恢复共用 SQLite 头、完整性和必备表校验。
- `core/stats` 新增兼容旧 `Start` 的 `StartWithDB`，心跳支持运行时开关；上报增加业务结果校验与有限退避重试。
- `core/user` 新增首屏 `bootstrap` 聚合；`core/version` 新增严格 SemVer `Compare`，更新检查与数据库迁移共用。
- `core/utils` 新增 CSV 公式注入防护与可信数值单元格；`core/backup` 支持可配置自动备份频率。
- `core/middleware` 新增静态缓存头与 gzip 压缩，保留 HEAD/Range/SSE 语义；`web/` 新增无框架支持提示策略与 SSE 客户端。

### 修复

- 强制 JWT 过期时间与非空密钥；飞牛票据在业务前原子预留、失败释放、成功消费，自动开户遵守注册开关，HTTPS 网关会话 Cookie 使用 Secure。
- 请求体上限不再被伪造 Content-Type 绕过；直连客户端不能伪造转发 IP 绕过限流；静态上传拒绝软链逃逸。
- 恢复通过事务目录停放缓冲旧主库与 WAL/SHM，提交前失败逆序回滚、回滚失败保留现场；备份创建和上传命名互斥，恢复失败不再误报成功。
- SSE 每帧续期写截止时间；重复迁移零副作用拒绝；配置原子写入；日志关闭与保留回调不再死锁或重开文件。
- 清单模板按 JSON/shell 上下文转义，派生门禁覆盖可执行权限；自更新严格校验包名与校验条目，支持 SemVer 预发布比较和注入的发版仓库。
- 修复自更新并发排队重跑、Windows 编译，以及脚手架默认描述、自检路径、特殊字符、端口范围与失败诊断。
- 缺失静态资源不再回退 SPA HTML；数据库迁移拒绝非法/等价重复版本并在稳定库与预发布二进制之间正确防降级。

### 工程

- 修复 Gitea CI 缩进，格式检查扩展到 `cmd` 与 `scripts`，两套 CI 增加自更新 Windows 交叉编译；GitHub 冒烟禁用真实统计。
- 增加认证、备份、并发、故障注入、真实 HTTP、清单特殊字符和脚手架回归测试；真实 kitdemo 端到端与无头浏览器全链路验证通过。
- 两套 CI 增加前端公共模块 Node 测试，Makefile 增加 `test-web`。

## v0.0.5

### 新增

- `core/authz`：「模块:动作」逐格权限决策引擎（源自用药管理的落地模式）。
  能力矩阵与角色默认、显式勾选覆盖（空串=跟随默认、[]=显式零权限、脏数据不锁人）、
  超管角色恒全勾且削减无效、旧键展开补基础可见、gin 守卫 Require/RequireAll
  带中文能力标签的 403 文案。成员表与范围解析留在应用侧。

## v0.0.4

### 新增

- fnpack 全目录派生：17 个模板内嵌 `core/manifest`（以 medcare 线上文件为金样，
  逐字节对照零漂移），`gen-manifest` 一次生成生命周期脚本、wizard、桌面入口与
  数据共享声明；清单新增可选 `intro` 字段。
- `scripts/golden-fnpack`：拿真实应用的 fnpack/ 目录校验模板等价性的金样程序。
- 脚手架完成指引更新：新应用手工区只剩前端与图标。

## v0.0.3

### 新增

- `core/manifest`：应用清单（`appmanifest.json`）成为身份与打包元数据的唯一真源。
  解析、大小写敏感字段白名单、一次性全量校验、`Inject()` 注入 core/version 身份体系；
  派生器输出与家族存量应用逐字节兼容的 VERSION / app.json / fnpack/manifest。
- `cmd/gen-manifest`：构建期派生与一致性门禁（`-write` 生成、`-check` 供 CI 断言）；
  更新日志从 CHANGELOG.md 的 `## vX.Y.Z` 小节提取进 fnpack changelog 块。
- 脚手架生成的新应用直接带 `server/appmanifest.json`，`make build` 与 CI 默认挂门禁。

## v0.0.2

- 脚手架业务路由改挂认证组。

## v0.0.1

- 首个可用底座：从 smallgo 基线抽离 21 个 core 包，应用身份改由 `version.Identity` 注入。
