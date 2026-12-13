# Fungo 功能清单

> 快照：2026-12-13，**59 个 `core/*` 包**、3 个命令工具、6 个前端纯模块、18 个 Vue 模板。
> 最新已发布 v0.0.6；本文列的是 main 上截至快照的全部能力（含未发版的拟 v0.0.7）。
> 「来源」列是**最近一次成批引入/改造**的需求编号，早期包可能同时受多个需求影响，
> 完整沿革见 [requirements.md](requirements.md) 与根 [CHANGELOG.md](../CHANGELOG.md)。

## 一、身份、安全与权限

| 件 | 层 | 能力 | 来源 |
|---|---|---|---|
| `core/auth` | T0 | JWT 签发与校验，TTL 跟随登录有效期配置 | 20261113-001 |
| `core/user` | T6 | 注册/登录/退出/改密、全局角色、飞牛身份绑定、安全问题找回、首屏 bootstrap | 20261113-001 |
| `core/middleware` | T4 | Bearer / X-API-Key / 网关 Cookie 认证、限流、CORS、gzip、静态缓存、基础安全响应头 | 20261213-001 |
| `core/security` | T4 | 登录失败保护与安全问题 | 20261113-001 |
| `core/authz` | T4 | 「模块:动作」逐格权限、角色默认 + 显式覆盖、权限模板、守卫与「我的权限」 | 20261120-001 |
| `core/iam` | T6 | 岗位（角色）管理、用户-岗位分配、用户级权限覆盖、有效权限解析中间件 | 20261213-005 |
| `core/idempotency` | T5 | 写接口幂等键：同 key 回放、异请求 409、只缓存 2xx、僵死回收 | 20261213-002 |
| `core/cryptfield` | T0 | AES-256-GCM 字段加密，域分隔防挪用 | 20261130-001 |
| `core/share` | T5 | 公开分享令牌：只存 SHA256、有效期/限次/撤销、原子计数 | 20261213-002 |
| `core/review` | T5 | 通用审核状态机：提交/通过/驳回/撤回，非法流转拒绝 | 20261213-002 |
| `core/codes` | T0 | 业务码唯一真源（1001–1099 归底座，应用从 2001 起） | 20261113-001 |
| `core/response` | T1 | 统一 `{code,message,data}` 信封、分页、错误族 | 20261113-001 |

## 二、数据、存储与治理

| 件 | 层 | 能力 | 来源 |
|---|---|---|---|
| `core/database` | T3 | GORM + SQLite（WAL、外键、单连接）、模型注册、版本化升降级、用户删除守卫与清理 | 20261113-001 |
| `core/dbdriver` | T1 | 驱动注册表、能力位（Caps）、元数据内省；未知驱动绝不兜底 | 20261212-001 |
| `core/dbdriver/drvsqlite` | T2 | SQLite 默认驱动：PRAGMA、VACUUM INTO、checkpoint、结构指纹与内省 | 20261212-001 |
| `core/dbdriver/drvmysql` | T2 | MySQL 按需驱动：information_schema 指纹、连接池、utf8mb4 强制 | 20261212-001 |
| `core/dbdriver/drvpostgres` | T2 | PostgreSQL 按需驱动：information_schema/pg_indexes、cached plan 规避 | 20261212-001 |
| `core/migrate` | T6 | 跨库迁移引擎：逐表事务、双向行数核对、序列重置；管理 API + `cmd/dbmigrate` | 20261212-002 |
| `core/model` | T0 | 表元数据注册表：归属、备份档位、说明，一处声明多处消费 | 20261212-002 |
| `core/backup` | T6 | 单库快照/上传恢复、整目录数据包、恢复前快照、失败回滚、改表前自动快照 | 20261211-001 |
| `core/sysconfig` | T4 | 运行期配置注册表，system/user 两级、四种类型、默认值延迟解析 | 20261113-001 |
| `core/businessconfig` | T6 | 业务配置：应用声明开关/参数，管理员只改值，写操作审计 | 20261211-001 |
| `core/audit` | T5 | 写操作审计、查询与导出 | 20261113-001 |
| `core/trash` | T5 | 通用回收站：登记 Kind 即获得列表/恢复/彻底删除/清空/到期清理 | 20261213-004 |
| `core/filegc` | T5 | 文件清理 outbox：宽限期 + 退避重试，越界路径拒绝，与回收站钩子组合 | 20261213-004 |
| `core/tag` | T5 | 通用标签：按用户隔离、对象挂载、按对象查/按标签反查/计数/颜色 | 20261213-006 |

## 三、业务能力与工具

| 件 | 层 | 能力 | 来源 |
|---|---|---|---|
| `core/notify` | T5 | 通知中心：站内 + Webhook + SMTP + 钉钉 + 飞书 + 企业微信，配置加密与打码 | 20261213-001 |
| `core/task` | T6 | 异步任务/导出产物：有界队列、进度取消、按用户下载、重启恢复、过期清理 | 20261213-001 |
| `core/xlsx` | T2 | XLSX 读写薄封装，文本单元格防公式注入，默认 5 万行 | 20261213-001 |
| `core/csvx` | T2 | CSV 读取：UTF-8 BOM / UTF-16 / GB18030 自动识别，接 importer | 20261213-005 |
| `core/importer` | T0 | 导入纯逻辑：表头别名、类型校验、逐行错误定位（真实行号 + 列名） | 20261213-001 |
| `core/money` | T0 | 金额分单位运算：远离零舍入、万分比、最大余数分摊、抹零、千分位 | 20261213-002 |
| `core/attachment` | T5 | 通用附件：落盘 + 归属登记 + 鉴权下载/删除 + 按归属替换/清理 | 20261213-005 |
| `core/imagex` | T2 | 图片缩放/缩略图：解码前拦解压炸弹、只缩不放 | 20261213-004 |
| `core/ai` | T0 | OpenAI 兼容文本/视觉客户端：Chat/Vision/ExtractText、退避重试、密钥不外泄 | 20261213-006 |
| `core/docx` | T0 | DOCX 文本读取与占位符填充（跨文本段、页眉页脚、XML 转义） | 20261213-006 |
| `core/lunar` | T2 | 农历换算：公历互转、闰月、干支生肖、整月日历、下次发生日 | 20261213-006 |
| `core/qrcode` | T6 | 二维码模块，同时是「怎么写业务模块」的范本；默认只留指纹 | 20261113-001 |
| `core/recurrence` | T0 | 周期规则推算：interval/weekly/monthly/after_completion，月末收敛 | 20261130-001 |
| `core/ical` | T4 | iCalendar 订阅出站：RFC 5545 构建、只读订阅令牌 | 20261130-001 |
| `core/stats` | T5 | 匿名使用统计与赞赏计数，双开关、脱敏、退避重试 | 20261113-001 |
| `core/export` | T0 | 导出纯逻辑：UTF-8 BOM、RFC 5987 文件名、CSV 转义与公式注入防护 | 20261113-001 |
| `core/zipx` | T1 | ZIP 导出：流式打包、条目名防越界、同名去重、文件数/体积上限 | 20261213-005 |

## 四、运行、装配与集成

| 件 | 层 | 能力 | 来源 |
|---|---|---|---|
| `core/server` | T7 | 一键装配：迁移、路由、调度、实时、优雅退出、飞牛双入口、安全头 | 20261211-001 |
| `core/config` | T1 | 命令行与环境变量配置、`.env` 装载、双入口目录探测 | 20261211-001 |
| `core/daemon` | T1 | 交互式 setup 与后台守护：setup/start/stop/restart/status、PID/日志/健康轮询 | 20261211-001 |
| `core/scheduler` | T1 | 定时任务：间隔/每日时刻、panic 恢复、启停顺序 | 20261113-001 |
| `core/realtime` | T0 | 每用户 SSE，慢客户端丢弃旧帧，事件与心跳续期 | 20261113-001 |
| `core/eventbus` | T1 | 领域事件总线：`module.entity.action`、通配订阅、panic 隔离 | 20261130-001 |
| `core/feature` | T0 | 可插拔件注册表：六钩子、依赖拓扑、停用传递 | 20261212-001 |
| `core/apps` | T5 | 业务模块注册表：依赖/事件/任务声明、装配期校验、导航与启停 | 20261211-002 |
| `core/space` | T5 | 空间域：用户↔空间↔成员↔角色、当前空间、范围守卫 | 20261211-002 |
| `core/refuri` | T0 | 跨模块实体引用 `模块:实体:ID`，类型注册与解析器 | 20261211-002 |
| `core/timeline` | T6 | 家庭时间线：事件镜像 + 显式追加、复合游标分页、保留期清理 | 20261211-002 |
| `core/search` | T6 | 全局搜索：模块注册可搜索源、可见性回调必填、并发与超时控制 | 20261211-002 |
| `core/maintenance` | T5 | 维护模式：业务请求 503 + Retry-After，管理员与健康检查放行 | 20261213-004 |
| `core/upload` | T2 | 上传目录与档位（图片/文档/全收）、单文件上限、非图片强制下载 | 20261213-001 |
| `core/logger` | T0 | 文件日志、保留策略、可选终端同出 | 20261113-001 |
| `core/utils` | T1 | 分页归一、CSV/JSON 导出（BOM、公式注入防护、可信数值） | 20261113-001 |
| `core/manifest` | T1 | 应用清单唯一真源：身份、包名、网关前缀、fnpack 目录派生 | 20261115-001 |
| `core/version` | T0 | 构建信息、身份注入与 SemVer 比较 | 20261113-001 |
| `core/update` | T6 | 版本检查（Gitee→GitHub）与 fpk 自更新（原子换装、回滚、re-exec） | 20261113-001 |

## 五、装配入口与命令工具

| 件 | 层 | 能力 | 来源 |
|---|---|---|---|
| `preset/standard` | T7 | 标准全家桶：一行空白导入装齐常用可插拔件 | 20261212-001 |
| `preset/dbswitch` | T7 | 换库能力：迁移引擎 + MySQL/PG 驱动 | 20261212-002 |
| `cmd/corecheck` | — | 治理门禁：分层、依赖白名单、纯件零第三方、裸业务码、方言字面量、装配预算 | 20261212-001 |
| `cmd/dbmigrate` | — | 跨库迁移命令行（无界面时使用） | 20261212-002 |
| `cmd/gen-manifest` | — | 从清单 + CHANGELOG 派生 VERSION / app.json / fnpack 目录，`-check` 门禁 | 20261115-001 |

## 六、前端（复制型模板，不是运行时依赖）

| 文件 | 能力 | 来源 |
|---|---|---|
| `web/api-response.js` | 统一响应解包与业务码文案，拦「HTTP 200 但回 HTML」 | 20261211-001 |
| `web/app-url.js` | 网关前缀下 `appHref()` 地址拼接 | 20261211-001 |
| `web/control-sizes.js` | 手机端紧凑尺寸常量表 | 20261211-001 |
| `web/module-registry.js` | 模块导航 `enabled`/`available` 两态渲染 | 20261211-002 |
| `web/sse-client.js` | SSE 流解析与可取消有限重连 | 20261113-001 |
| `web/support-policy.js` | 支持提示频次与按目标版本关闭 | 20261113-001 |
| `scripts/check-web-conventions.mjs` | 前端硬约束门禁：原生弹窗、submit、字号、热区 | 20261211-001 |
| `web/vue/ConfirmDialog.vue` | 确认弹窗（v-model + Promise 两套用法） | 20261130-001 |
| `web/vue/Toast.vue` | 队列式轻提示 + 模块级总线 | 20261130-001 |
| `web/vue/Modal.vue` | 通用弹窗：尺寸、sheet、footer、不透明面板 | 20261130-001 |
| `web/vue/SupportModal.vue` | 支持作者一屏弹窗 | 20261130-001 |
| `web/vue/LoginView.vue` | 登录页：原生 form 回车提交、手机紧凑 | 20261130-001 |
| `web/vue/RegisterView.vue` | 注册页：首次说明默认折叠 | 20261130-001 |
| `web/vue/PageHeader.vue` | 页头：标题/说明/元信息/操作 | 20261213-003 |
| `web/vue/StatCard.vue` | 指标卡：数值不换行、tabular-nums | 20261213-003 |
| `web/vue/EmptyState.vue` | 统一空态 | 20261213-003 |
| `web/vue/FormField.vue` | 表单行：标签/必填/提示/错误 | 20261213-003 |
| `web/vue/TextField.vue` | 文本输入：16px、错误态、清空 | 20261213-003 |
| `web/vue/SelectField.vue` | 原生下拉统一外观 | 20261213-003 |
| `web/vue/Pagination.vue` | 分页：省略号、每页条数、手机精简 | 20261213-003 |
| `web/vue/DataTable.vue` | 表格：粘顶、对齐、骨架、手机卡片化 | 20261213-003 |
| `web/vue/DateField.vue` | 原生日期输入 | 20261213-006 |
| `web/vue/TimeField.vue` | 原生时间输入（分钟/秒粒度） | 20261213-006 |
| `web/vue/Drawer.vue` | 侧边抽屉 / 手机底部 sheet | 20261213-006 |
| `web/vue/UserPermission.vue` | 用户与权限管理页（用户/岗位/岗位权限/用户覆盖） | 20261213-005 |

## 七、明确不进底座的边界

- 各应用的业务表、业务规则与页面（底座只提供模型、组件模板与管理页模板）；
- 具体 OCR 厂商的签名与计费逻辑（`core/ai` 只做 OpenAI 兼容客户端，厂商适配留在业务）；
- 存量 smallgo 与 9 个框架实例的迁移（2026-11-13 定调不迁）；
- 发布渠道：开发阶段只走内网 Gitea，GitHub 只在正式发版时合并，不在日常范围内。
