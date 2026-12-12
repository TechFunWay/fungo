// Package businessconfig 是「业务配置」底座公共件（自首个应用的「系统管理 → 业务配置」抽离）：
// 应用在自己的 init() 里 RegisterDefaults 描述差异行为的开关/参数，管理页自动渲染，
// 管理员只能改「值」不能改「键 / 类型 / 标签 / 说明」，业务代码一行 helper 读到强类型值。
//
// 为什么要它（对齐父仓库 AGENTS.md「差异化需求一律用业务配置控制（2026-12-10）」）：
// 同一功能在不同客户 / 场景 / 版本要「要不要显示、阈值多少、走哪条路」时，
// 优先加一条业务配置来开关或调参，而不是把行为写死、复制两套逻辑、按版本分叉。
// 默认值 = 现有行为；配置只影响新数据与展示，绝不追溯改写历史数据。
//
// 与 core/sysconfig 的边界（后来者最容易搞混，这里把口径钉死）：
//
//	┌──────────────────────────┬──────────────────────────────────┬───────────────────────────────────┐
//	│ 维度                     │ core/sysconfig                    │ core/businessconfig                │
//	├──────────────────────────┼──────────────────────────────────┼───────────────────────────────────┤
//	│ 面向                     │ 部署 / 运维 / 底座自身           │ 应用业务行为                      │
//	│ 谁能改                   │ 平台超管（部分对普通用户开放）   │ 仅本应用管理员                    │
//	│ 键从哪里注册             │ core 与各应用 init()              │ 应用 init()                       │
//	│ 存储表                   │ system_configs（全家族一张表）   │ <应用短名>_business_configs       │
//	│ 类型                     │ string / bool / int / select     │ text / switch / number / radio / multiselect / json │
//	│ 一条配置含多字段         │ 不支持（只能标量）               │ 支持（json fixed / hybrid 模式）  │
//	│ 前端渲染元数据           │ group / label / description      │ Options：候选项 / 单位 / 分组 / 排序 / 帮助 / 系统预设标记 │
//	│ 用户偏好（每账号一份）   │ user scope 支持                  │ 不支持（本件是「本部署一套」）    │
//	└──────────────────────────┴──────────────────────────────────┴───────────────────────────────────┘
//
// 判定口诀：
//   - 「服务器 / 站点级别」的（登录有效期、日志保留天数、是否允许注册、备份频率、
//     站点标题、主题、JWT 密钥）→ sysconfig。
//   - 「这个应用的业务开关」（要不要走某条流程、阈值多少、显示几位小数、
//     多档位选择、含多字段的组合开关）→ businessconfig。
//   - 「每个登录用户自己的偏好」（如主题模式）→ sysconfig 的 user scope，不是 businessconfig。
//   - 需要「一条配置里塞多个字段」→ businessconfig 的 json fixed / hybrid 模式；sysconfig 只能标量。
//
// 使用步骤（应用侧，四步）：
//
//  1. 应用 init() 里调 businessconfig.RegisterDefaults(...)；Def 里给全 Key / Name / Type /
//     DefaultFunc / Options / Description / Group / Sort。默认值要「保持现有行为」。
//  2. apps.Register 时把 Migrate 挂上（Migrate: businessconfig.Migrate）；server.Start 会自动
//     建表 + 幂等回填。表名在运行时按 version.Ident 派生（详见 model.TableName 注释）。
//  3. 应用 SetupAuth / SetupAdmin 里调 businessconfig.RegisterRoutes(auth, admin, db)；
//     路由形状固定为 GET /api/business-configs（登录用户）+ PUT /api/business-configs（管理员）。
//  4. 业务代码用 businessconfig.Bool / Number / Int / String / Choices 等 helper 一行取值，
//     helper 内部处理「缺省回落 + 非法值回落 + 记日志」。
//
// 集成点（本包不改其他 core 包，父仓库需要接的地方）：
//
//   - core/server：如果希望所有新应用默认就有「业务配置」页，可在 server.NewRouterWithOptions
//     里加一行 businessconfig.RegisterRoutes(authGroup, adminGroup, db)。当前不改，
//     由应用在自己的 SetupAuth / SetupAdmin 里显式挂上，保持向后兼容。
//   - core/backup：应用要在自己的备份校验清单里把本表加进「必备表」，
//     调用方式见 RequiredTables() 的注释。
//   - scripts/new-app.sh：脚手架起骨架时建议同时生成一段 RegisterDefaults 示例与 Migrate 挂载。
package businessconfig
