# AppForge 更新日志

## 未发布

### 新增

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
