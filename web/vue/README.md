# vue/ 组件模板（复制进应用，不是运行时依赖）

定位：起仓时把需要的文件复制成 `<应用>/web/src/components/<同名>.vue`
（`LoginView.vue` / `RegisterView.vue` 复制到 `web/src/views/`）。
**不发布成 npm 包、应用里不许 import 本目录**，复制后归应用自己维护、可继续按业务改。

为什么是模板而不是运行时依赖：同名组件（ConfirmDialog / Toast / Modal / SupportModal）现在在 10 个仓库
各存一份且正在漂移，而底座是 Go 库 + 零依赖纯 JS，不能把 Vue SFC 变成运行时耦合。
先把「一份最成熟语义 + 全部硬约束」定成模板，新应用从此起步，存量应用改造时逐个对照收敛。

## 文件清单

| 文件 | 抄谁 | 合并/补了什么 |
|---|---|---|
| `ConfirmDialog.vue` | rental + medcare | v-model 与 Promise 式 `open()` 两套都用；`hideCancel`、`confirmType` 分色；自带引用计数滚动锁（不再依赖 utils/scroll-lock） |
| `Toast.vue` | rental + medcare | 真正的**队列**（最多 3 条，两家原来都只有一条）、4 类语义色、重复消息 500ms 合并、模块级总线（api 层也能提示） |
| `Modal.vue` | rental + medcare sheet | `size=small/md/lg`、`closable`、`sheetOnMobile`、footer 插槽；详情表格统一加边框与左右内边距 + 长文本换行；面板强制不透明 |
| `SupportModal.vue` | rental 定稿版 | 按 2026-12-09 文案与一屏要求；消费底座 `support-policy.js` 的频次策略；金额步骤收进同一面板（medcare 原来是两层弹窗，装不进一屏） |
| `LoginView.vue` | 各家拼 | 原生 `<form @submit.prevent>` + 按钮 `type="submit"`（回车可提交），同表单其它按钮 `type="button"`；手机端整卡紧凑、首屏居中；输入框 16px |
| `RegisterView.vue` | rental 首次提示 | 「首次使用说明」默认折叠（`aria-expanded` + `v-show`），并记住展开选择；同样是 form + type=submit |
| `PageHeader.vue` | 本轮新增 | 页面标题 + 说明 + 元信息 + 右侧操作；手机端改为纵向，标题 18px |
| `StatCard.vue` | 本轮新增 | 指标卡：标签/数值/单位/趋势；数值 tabular-nums 且不换行，手机端两列 |
| `EmptyState.vue` | 本轮新增 | 空态：同一套线性 SVG + 标题/说明/操作；不在各应用画不同的空图 |
| `FormField.vue` | 本轮新增 | 表单行：标签、必填星号、提示、错误文案统一间距与颜色 |
| `TextField.vue` | 本轮新增 | 文本输入：16px 字号、错误态、前后缀与清空按钮 |
| `SelectField.vue` | 本轮新增 | 单选下拉：原生 select + 自定义箭头，手机自带选择器 |
| `Pagination.vue` | 本轮新增 | 分页：页码省略号、每页条数、总数；手机只保留上一页/下一页与第 x/y 页 |
| `DataTable.vue` | 本轮新增 | 表格：粘顶表头、列对齐、数字 tabular-nums、加载骨架、空态；**手机自动切卡片列表**，`#cell-<key>` 与 `#actions` 插槽 |
| `DateField.vue` | 本轮新增 | 原生 `<input type="date">`：手机调系统日期选择器、16px 字号、min/max、可清空；不引第三方日期库 |
| `TimeField.vue` | 本轮新增 | 原生 `<input type="time">`：分钟/秒粒度由 `step` 控制、16px 字号、可清空 |
| `Drawer.vue` | 本轮新增 | 侧边抽屉：桌面从右/左滑出，手机自动变底部 sheet；头/身/脚分区、滚动锁与 Modal 共用计数 |
| `CaptchaField.vue` | 本轮新增 | 图形验证码：输入框 + 图片点击换一张，配套 `core/captcha` 的 `/api/captcha/image` |
| `OtpField.vue` | 本轮新增 | 邮箱/短信验证码：输入框 + 获取按钮 + 60 秒倒计时，配套 `/api/captcha/otp` |
| `CapsMatrix.vue` | 本轮新增 | 能力矩阵的唯一实现：按模块分组勾选 + 模块全选，`v-model` 直接收 `string[]`（与后端 `caps` 同形）；组织上限、部门、岗位、成员单独权限都用它，不再各抄一份 |
| `UserPermission.vue` | 本轮新增 | 配套 `core/iam` 的管理页：用户列表（含岗位）+ 岗位增删改 + 权限矩阵 + 分配岗位；依赖上面 8 个组件，复制到 `web/src/views/` |
| `OrgPermission.vue` | 本轮新增 | 配套 `core/space` 组织模式：组织选择、组织权限上限、部门树、岗位、成员四层授权、移交组织管理员、多组织开关（仅超级管理员）；非管理员自动收起写入口，矩阵未配置时仍可管成员与部门；依赖上面 9 个组件，复制到 `web/src/views/` |
| `AppNav.vue` | 本轮新增 | 接口驱动的导航：渲染 `GET /api/menus` 的菜单树（分组标题 + 叶子链接、`current` 高亮）；`#link` 插槽可换 vue-router 的 `RouterLink`，`#icon` 接自有图标；配合 `web/menu.js`（`can` / `canAll`）与 `web/menu-vue.js`（`v-can` 指令） |
| `ConfigSettings.vue` | 本轮新增 | 按后端返回的 `groups` 分区渲染配置页，`source="business"` 接 `/api/business-configs`、`source="system"` 接 `/api/configs/meta`；支持 text/switch/number/select/multiselect/json，JSON 的 fixed/hybrid 渲染字段表单并支持增删动态键；改动后才出现吸底保存条；依赖 PageHeader / EmptyState / TextField / SelectField，复制到 `web/src/views/` |

## CSS 变量约定

模板只用带 `--af-` 前缀的变量，并在**基础规则**里给兜底色值：
`--af-surface` `--af-text` `--af-muted` `--af-border` `--af-primary` `--af-on-primary`
`--af-danger` `--af-overlay` `--af-radius` `--af-shadow`（Toast 另用 `--af-success` `--af-error` `--af-warn` `--af-info`）。

接入应用自己的深色 / 品牌主题时，在 `<应用>/web/src/styles/themes.css` 里把这些变量映射到应用令牌即可，**不用改组件内部**。

## 已固化的三条硬约束

1. **跨端都要生效的视觉写在基础规则**，媒体查询里只写「仅手机 / 仅桌面」的差异 ——
   rental 曾把 `.dialog-panel` 写进 `@media (max-width: 767px)`，结果桌面端弹窗整体透明（记忆 modal-style-not-in-media-query.md）；
2. **弹窗面板必须不透明**，玻璃拟态不许用在需要完全遮挡的浮层上；详情列有边框与内边距、长文本可换行（记忆 ui-delivery-review.md）；
3. **输入框字号 >=16px、纯图标按钮热区 >=40px、底栏项 >=44px** 不随紧凑缩小（尺寸档位统一取 `../control-sizes.js`）。

## 验收点（每个组件顶部注释里各写了一份）

- 375x667：一屏装下，操作按钮第一屏可见，`scrollWidth <= clientWidth`（无横向滚动）；
- 1280 桌面：面板不透明、有 1px 边框，桌面无回归；
- 登录 / 注册：光标在用户名框、密码框分别按一次回车都要提交成功（无头浏览器各点一次）；
- 支持作者：二维码 200px、容器 `max-w-[320px]`、说明与匿名计数各压成单行小字；
- 复制完成后在应用里跑 `node <底座路径>/scripts/check-web-conventions.mjs web/src`，必须 0 命中。

## 统一登录流程定稿（2026-12-18）

LoginView.vue / RegisterView.vue 只提供视觉与可访问性骨架（原生 form 回车提交、手机端紧凑、type=button 等硬约束）；**页面状态机（register / login / unbound）、飞牛授权弹窗、未绑定三分支、`allow_register` 开关、唯一超管、`/a/pending` 等业务逻辑以 `../docs/unified-login-flow.md` 为准**，新应用照着该规范实现。
