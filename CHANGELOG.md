# AppForge 更新日志

## 未发布（拟 v0.0.7）

> 本小节随本轮底座完善累积，**尚未打 tag**：应用要提前用这些能力，按父仓库记忆
> `appforge-library.md` 的口径临时用 `replace github.com/TechFunWay/appforge => ../appforge`
> 指本地源码，发版时改回正式版本号引用。

### 新增

- **飞牛双入口下沉到底座**（2026-12-07 全应用默认架构，此前只有应用各自实现）：
  `kit/config` 增 `-gateway-web-dir` / `WEB_DIR` / `GATEWAY_WEB_DIR` 与 `Config.DualEntry()`，
  并在没显式指定 `-web-dir` 时按 `.` → `./www` → `./ui` → `./static/dist` 探测、显式目录缺
  `index.html` 时回退同级的另一套前端；`kit/server` 新增 `entryConfigs` / `entryRouters` 与
  `RouterOptions.FnOSDirectSide`，双入口时直连 TCP 与网关 socket 各用一套路由与前端——
  直连只提供 `/api/*` 与直连前端、主动剥离 `X-Trim-*`、不注册 `/api/auth/fnos/*` 与
  `/fnos-entry.html`、不接受网关命名空间；**两个入口的未知 API 一律 404，不再回落 SPA**
  （以前 `/api/不存在` 会回 HTML 壳）。只给一版前端时保持旧的单路由行为（直连端口把 `/`
  重定向到网关前缀），存量应用升级底座不受影响。参考实现：medcare。
- `kit/daemon`：**交互式 setup 与后台守护公共件**（2026-12-09 全应用规范，见技能 `app-setup`）——
  `<应用> setup / start / stop / restart / status` 一行接入（`daemon.HandleCommand(os.Args[1:])`）；
  12 项向导（监听地址、端口、数据目录、前端目录、上传目录、日志模式、限流、跨域、日志保留、
  是否关闭匿名统计、是否后台启动、是否打开浏览器），后台启动默认 Y、Windows/macOS 打开浏览器默认 Y、
  Linux 按 `DISPLAY`/`xdg-open` 判定；配置存 `<短名>.config.json`（绝对路径、0600、临时文件 +
  原子重命名），PID 存 `<数据目录>/<短名>.pid`，启动后轮询 `/api/health`（须 `code:0` 且
  `status:"ok"`）超时即回收子进程并提示日志；停止前核对 PID 对应可执行文件，过期 PID 不误杀；
  Unix 用 `Setsid`、Windows 用 `DETACHED_PROCESS + CREATE_NEW_PROCESS_GROUP`。身份全部按
  `version.Ident` 在调用时解析，包内不留任何具体应用名（含守卫用例）。
- `kit/businessconfig`：**业务配置公共件**（2026-12-10 全应用口径「差异化需求一律用业务配置控制」）——
  应用在自己的 `init()` 里 `RegisterDefaults(Def{...})` 声明开关/参数，管理页按
  `GET /api/business-configs` 返回的元数据自动渲染，`PUT /api/business-configs` **只改值**
  （键、类型、标签、候选项一律不可改，多余字段直接 400），批量更新单事务原子；
  类型 `text/switch/number/radio/multiselect/json`（json 支持 fixed/hybrid 一条配置多字段），
  表名运行时派生 `<短名>_business_configs`；读侧 `Bool/Int/Float/String/Choice/Strings/JSON`
  三层回落（库值 → 注册默认 → 类型零值）并对脏值记 WARN，默认值即现有行为；
  写操作留 `business_config.update` 审计。包注释写死与 `kit/sysconfig` 的分工边界。
- `kit/backup`：**整目录数据包（bundle）**——主库快照 + `uploads` 等业务文件目录一起打包成
  可校验归档（`manifest.json` 记录应用身份、逐文件相对路径/大小/SHA256、`integrity_check`、
  必备表与当时上限），存放沿用既有备份目录，与单库备份并存且**不改老接口与老格式**；
  支持本地上传恢复（先全量校验再换装，换装前自动留一份恢复前快照，任一步失败逆序回滚，
  回滚不干净时保留现场并拒绝返回成功）；`RecoverInterruptedBundleRestore` 在启动接触数据前
  归位被强杀打断的恢复现场；`RegisterBundleDir / RegisterBundleRequiredTable /
  RegisterBundleReferenceRule` 让业务把自己的目录、表与文件引用规则登记进来，
  恢复前会核对「库里引用的文件包里必须有」。默认 `backup_bundle_enabled=false`，
  打开后才有这些端点，符合「冲突优先配置化」。治的是 2026-12-09 定调的
  「不能出现数据库已换、附件没换的半成品」。参考实现：rental `full_backup.go`。
- 飞牛生命周期脚本模板（`kit/manifest/tmpl/fnpack`）：
  - `cmd/main` 补**启动就绪门禁**（2026-12-07）：`probe_ready` 必须读到健康接口返回的
    `code:0` 与 `status:"ok"` 才算就绪，去掉了「网关 socket 建好即就绪」的短路；`start`
    阻塞等待（默认 30 秒，可用 `FNOS_READY_TIMEOUT` 调整），进程启动即退出（含僵尸态）
    立即失败并写 `TRIM_TEMP_LOGFILE`；`status` 同时要求进程存活与健康就绪。
  - `cmd/main` 同时传两套前端：`-web-dir ${APPDEST}/www` 与 `-gateway-web-dir ${APPDEST}/ui`
    （直连目录缺 `index.html` 时自动退回 `ui`，只带一套前端的包不会白屏）。
  - `cmd/install_callback`、`cmd/upgrade_callback` 显式 `exec main start` 并等待就绪
    （命令行 `install-fpk` 没有 `TRIM_*` 环境时跳过），`cmd/config_callback` 改 `exec main restart`
    把退出码透传给飞牛。
- `kit/config` 与 `kit/server` 新增 **`-host` 监听地址参数**（默认 `0.0.0.0` 全网卡，填 `127.0.0.1`
  只允许本机；环境变量 `HOST`，启动横幅打印实际绑定地址）。这是给 `kit/daemon` 交互式 setup
  「监听地址」那一问补的落点——底座原先没有 `-host`，问了也不生效。
  `kit/daemon.HostFlagName` 默认值相应从空串改为 `-host`（要关掉的接入方仍可设空串），
  **默认行为与旧版一致**（都绑全网卡）。
- 业务码集中登记在 `kit/response`：新增 `CodeModuleDisabled(1004)`、`CodeLastSpaceAdmin(1005)`、
  `CodeAlreadyInSpace(1006)`、`CodeSingleFamilySpace(1007)`，`kit/apps` 与 `kit/space` 改为引用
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
    `启动.bat / setup.bat / 停止.bat`（CRLF），`server/main.go` 直接接好 `kit/daemon` 子命令，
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

- `kit/security`（登录保护与安全问题找回，310 行）**从 0 单测补到 97.8% 覆盖**：答案三态（明文 / 历史双 MD5 / `bcrypt(sha256)`）互验与迁移、72 字节边界、账号隔离与越权、并发首设与并发迁移、路由绑定与错误映射全部锁死。补的过程中修掉一个**高危缺陷**：
  `VerifyAnswers` 的迁移分支原来只要任一题走了兼容路径，就用「本次传入的原文」**无条件重写三题**——
  直接调用库的应用若按旧协议只送 `answerN_md5`、原文留空，验证虽通过，三题却被写成 `bcrypt("")`：
  正确答案永久失效、空串反而能通过验证（找回通道对知情人关闭、对空串打开）。现在改成逐题独立：
  只有「这次真的拿到原文」且「存储仍是历史格式」才回写，强哈希存储不再被降级重写，超长那一题维持原样并记 WARN（不再整次失败）。
- `kit/qrcode` 去掉「逐请求永久留存原文」（审查保留项 #5）：默认只存 `sha256` 前 8 位指纹 + 字节数 + 尺寸；
  要留原文必须显式开 `qrcode_retain_content`（默认关），且原文保留期默认 7 天、硬上限 30 天，
  清理任务按 `kit/audit` 模式由模块自己在 `Migrate` 里挂上（每天 03:35 + 启动补跑，被停用的模块不动数据）；
  存量老库升级路径有迁移用例覆盖。这个包同时还是「怎么写业务模块」的范本，所以顺手示范了「留存必须带保留期」。
- 新增前端公共件（此前底座前端只有两个纯模块，硬约束全靠各应用自觉）：`web/api-response.js`（统一响应解包与
  业务码文案，含「HTTP 200 但回 HTML」的 SPA 回落拦截）、`web/app-url.js`（网关前缀地址拼接）、
  `web/control-sizes.js`（手机端紧凑尺寸常量表，模板与门禁共用一份数）、`web/vue/` 六个 SFC 模板
  （确认弹窗 / 轻提示 / 通用弹窗 / 支持作者一屏弹窗 / 登录页 / 注册页首次说明折叠）。
- 新增可执行门禁 `scripts/check-web-conventions.mjs`：原生弹窗、认证表单缺 `type="submit"`、同表单多 submit、
  输入元素小字号、纯图标按钮热区不足五类，纯 Node 零依赖；`make web-check [WEB_TARGET=…]`，
  对存量应用试跑：medcare / notepad / memo 0 命中，rental 32、contract 21、lottery 28 条真实违规（供后续清理）。
- `kit/security` 补测期间确认：本包**没有**登录失败锁定实现（全 kit 检索无计次/阈值/锁定时长），
  公网暴露的防护目前只有 `kit/server` 挂在 public 组的 IP 限流；要不要把「失败锁定」做成底座件是**待定项**，
  别把它当成已有能力。
- 库自身 Makefile 与 CI：`make all` 现在跑 `-race`、前端模块测试与前端门禁；`make tidy-check` 验
  `go mod tidy` 无漂移；`make golden` 跑 fnpack 金样对照；CI 补 windows/darwin/linux 交叉编译与
  内网地址/真实工作区路径的 grep 脱敏门禁（本库是公开仓库）。

- `kit/space.RequireSpaceRole` 的 403 文案不再硬编码「家庭管理员」（底座不该带业务身份词），
  改为可覆盖的 `space.AdminRequiredMessage`，默认「只有空间管理员可以做这件事」；
  家庭类应用可在自己的 `init()` 里改回「家庭管理员」。
- `scripts/golden-fnpack` 区分「漂移」与「模板有意领先金样」：`cmd/main` 与三个生命周期回调
  领先 medcare 线上件（就绪门禁、双入口两套前端），单独计数并打印原因，其余仍逐字节金样对照。
- `kit/backup` 的自动备份与恢复前置快照沿用不变；新增的数据包能力默认关闭。

### 验证

- `go build ./...`、`go vet ./...`、`gofmt -l` 全干净；`go test -count=1 ./...` 全绿；
  `go test -count=1 -race ./...` 全绿（守护、双入口、业务配置、数据包均含并发用例）。
- 交叉编译：`kit/daemon` 过 windows/amd64、darwin/arm64、linux/amd64、linux/arm64；
  `kit/backup` 过 linux musl（zig cc，CGO）。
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

- `kit/space`：**空间域内核件**——用户↔空间↔成员↔角色四层（spaces / space_members
  复合唯一键、left_at 软删除与重加复活、最后一名管理员守卫 422/1005）；`SpaceScope`
  中间件实现「非成员 404 不暴露存在性 → 成员写 authz 上下文」的两层守卫第一层
  （全局 admin 自动提升为空间 admin，开源多租户部署前需复评）；空间管理路由
  `POST/GET /api/spaces` 与成员管理 `/api/spaces/:spaceId/members`。
- `kit/eventbus`：**进程内领域事件总线**——`module.entity.action` 三段主题、同步分发 +
  panic 隔离、`SubscribeAll` 通配订阅（家庭时间线落库用）。
- `kit/notify`：**通知中心**——站内（outbox + SSE）与 Webhook 渠道、渠道配置 cryptfield
  加密落库（编辑回填解密）、「事件 × 渠道」偏好开关、节流合并（同锚点并入带序号）、
  投递结果落 `notify_deliveries` 并由 5 分钟调度任务重启续跑重试（4xx 快速失败）。
- `kit/recurrence`：**周期任务语义层**——interval/weekly/monthly/after_completion 四类
  规则的纯函数 `Next`（月末收敛）、`CatchUp` 每日扫描补算（家务轮值、保修、体检共用）。
- `kit/ical`：**iCalendar 订阅出站**——RFC 5545 构建器（转义、75 字节安全折行、
  全天/时刻 DTSTART）、每成员只读订阅令牌（哈希落库、可吊销）。
- `kit/cryptfield`：**数据库字段加密**——AES-256-GCM + 域分隔 AAD，敏感列
  （证件号、Webhook 令牌）落库前 Seal、读出后 Open。
- `kit/apps`：**模块装配运行面**——`GET /api/modules` 导航元数据、管理员启停端点
  （内存快照 + sysconfig `modules.disabled` 持久化、下一请求热生效）、`DisableGuard`
  对被禁用模块返回 404 + 业务码 1004（守卫拦截而非路由消失）；`DisabledLoader` 可注入，
  kit/apps 单测脱库；`IsDisabled` 供定时任务/事件 handler 首行空转。
- `kit/user`：**管理端建号**——`POST /api/users`（管理员）生成一次性明文初始密码、
  bcrypt 落库、`must_change_password=true` 首登强制改密（登录结果带标记、改密清除）；
  有意不受 `allow_register` 自助注册开关限制。
- `kit/database`：**迁移分域**——`Upgrade`/`UpgradeRecord` 增加 `Module`，复合唯一键
  `(module, version)` 允许跨模块复用版本号；框架 0.0.6 回填迁移（NoTx）先把存量记录
  module 归一为 `app` 再建唯一索引（禁 GORM tag：AutoMigrate 先于 RunUpgrades，tag
  会让带存量记录的老库启动即失败）；`RunUpgrades` 三处版本比较全部带上模块、占位
  互斥按迁移类型区分（普通迁移事务回滚、NoTx 先执行后写记录）、`status` 列
  failed/running 启动拒绝；`UpgradeRecord` 输出补全小写 json 标签。
- `kit/apps` 增加可选 `RootFallback` 直连端口根路径扩展，nil 时保持原行为。
- 备份管理补齐管理员本地上传恢复接口，上传与既有备份恢复共用 SQLite 头、完整性和必备表校验。
- `kit/stats` 新增兼容旧 `Start` 的 `StartWithDB`，心跳支持运行时开关；上报增加业务结果校验与有限退避重试。
- `kit/user` 新增首屏 `bootstrap` 聚合；`kit/version` 新增严格 SemVer `Compare`，更新检查与数据库迁移共用。
- `kit/utils` 新增 CSV 公式注入防护与可信数值单元格；`kit/backup` 支持可配置自动备份频率。
- `kit/middleware` 新增静态缓存头与 gzip 压缩，保留 HEAD/Range/SSE 语义；`web/` 新增无框架支持提示策略与 SSE 客户端。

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

- `kit/authz`：「模块:动作」逐格权限决策引擎（源自用药管理的落地模式）。
  能力矩阵与角色默认、显式勾选覆盖（空串=跟随默认、[]=显式零权限、脏数据不锁人）、
  超管角色恒全勾且削减无效、旧键展开补基础可见、gin 守卫 Require/RequireAll
  带中文能力标签的 403 文案。成员表与范围解析留在应用侧。

## v0.0.4

### 新增

- fnpack 全目录派生：17 个模板内嵌 `kit/manifest`（以 medcare 线上文件为金样，
  逐字节对照零漂移），`gen-manifest` 一次生成生命周期脚本、wizard、桌面入口与
  数据共享声明；清单新增可选 `intro` 字段。
- `scripts/golden-fnpack`：拿真实应用的 fnpack/ 目录校验模板等价性的金样程序。
- 脚手架完成指引更新：新应用手工区只剩前端与图标。

## v0.0.3

### 新增

- `kit/manifest`：应用清单（`appmanifest.json`）成为身份与打包元数据的唯一真源。
  解析、大小写敏感字段白名单、一次性全量校验、`Inject()` 注入 kit/version 身份体系；
  派生器输出与家族存量应用逐字节兼容的 VERSION / app.json / fnpack/manifest。
- `cmd/gen-manifest`：构建期派生与一致性门禁（`-write` 生成、`-check` 供 CI 断言）；
  更新日志从 CHANGELOG.md 的 `## vX.Y.Z` 小节提取进 fnpack changelog 块。
- 脚手架生成的新应用直接带 `server/appmanifest.json`，`make build` 与 CI 默认挂门禁。

## v0.0.2

- 脚手架业务路由改挂认证组。

## v0.0.1

- 首个可用底座：从 smallgo 基线抽离 21 个 kit 包，应用身份改由 `version.Identity` 注入。