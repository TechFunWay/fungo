# Fungo 前端公共件

分两类，**都不引第三方依赖**：

1. 根目录 `*.js`：无框架纯模块，ESM、零依赖、配 `.test.mjs`，可被应用直接 import，也可整段复制；
2. `vue/`：组件模板，**起仓时复制进 `<应用>/web/src/components/`（或 `views/`）**，
   不是运行时依赖，不参与本仓库测试（Vue 只作为模板语法出现）。

规范口径来自父仓库 `.agents/skills/mobile-ui/SKILL.md` 与 `.agents/memory/`
（禁原生弹窗、手机端控件一律紧凑、登录回车提交、支持弹窗一屏、API 错误文案透出）。

## 纯模块

### api-response.js —— 统一响应解包与错误映射

输入 fetch 的 status + 响应文本，输出 `{ok, code, message, data, action, status, detail}`。

- `resolveApiResponse({status, bodyText, contentType})`：核心判定。非 2xx、HTTP 200 但正文是 HTML
  （SPA 回落 / 网关兜底页）、200 纯文本 `invalid token`（飞牛网关接入层）、正文非法 JSON、
  `code != 0` 一律判失败；`code === 0` 且 2xx 才算成功。
- `unwrapFetchResponse(response)`：从 Response 读一次 text() 再判定（正文只能读一次，
  要处理二进制下载的调用方请直接用 `resolveApiResponse`）。
- `describeForLog(resolved)`：控制台与日志用的短文案，原始错误只到这里。
- 动作常量 `ACTION`：`none` 成功 / `toast` 提示一次 / `login` 清登录态跳登录 / `silent` 静默只记日志。
- `BUSINESS_CODE_TEXT` + `BUSINESS_CODE_ACTION`：底座码中文提示与动作建议 ——
  `1001` 用户名已存在、`1002` 用户名或密码不正确、`1003` 注册已关闭、`1004` 模块停用（**静默**）、
  `1005` 至少要留一名空间管理员、`1006` 已在该空间（静默）、`1007` 已属于一个家庭空间（静默）；
  `401` 跳登录，`403` 与 `404` 提示。应用自定义码（2001 起）不猜含义，只透出服务端自己的文案。
- **硬口径**：后端原始错误（Go 堆栈、SQL 报错、超长英文技术串、多行原文）不许直接进 UI，
  一律换成中文兜底，原文只进 `detail`。判定函数 `looksTechnical()` 只做保守识别，
  正常的中文句子原样透出（父仓库记忆 api-error-messages.md）。

### app-url.js —— 网关前缀下的地址拼接

飞牛网关模式 base 是 `/app/<包名>/`；`window.open("/xxx")` 这类根绝对路径会丢掉前缀落到网关根
（contract 2026-10-11 打印页实测：被兜底转去了飞牛相册）。

- `appHref(path, {base, query, hash})`：拼前缀。外链、绝对 URL、协议相对 `//`、`mailto` / `tel` / `data`
  原样返回不误加前缀；`query` 与 `hash` 自动追加，参数始终写在片段之前；已带前缀的地址不重复加。
- `resolveAppBase({base, global})`：base 三个来源，优先级为 显式 `base`（应用里通常是
  `import.meta.env.BASE_URL`）> `globalThis.__APPFORGE_BASE_URL__` >
  `globalThis.__FNOS_GATEWAY__ === true` 时按 `location.pathname` 现算 `/app/<包名>/`；都没有取 `/`。
- `openAppPage(path, options)`：开新窗口并如实回报成败（被 WebView / 内置浏览器拦下返回 false，
  调用方应退回 `assignAppPage`，否则表现就是「点打印没反应」）。
- `assignAppPage(path, options)`：整页跳转，返回拼好的地址。
- **`router.push` / `router.replace` 不受影响**：vue-router 的 history 用 `createWebHistory(base)` 建，
  base 已含网关前缀，路由内部自动加；这里再拼一次会变成双前缀。

### control-sizes.js —— 控件尺寸常量表

把 mobile-ui 的紧凑口径变成可 import、可断言的数据，模板与门禁脚本共用同一份数字。

- `CONTROL_SIZES`：按钮 / 行内小按钮 / 图标按钮 / 输入框 / 卡片 / 列表行 / 列表容器 / 页头 /
  页头说明 / 底部导航 / 徽标 / 页面堆叠 / 主内容区 / 顶栏 / 弹窗，每项给 `mobile` 与 `desktop`(sm:) 两档；
- 三条不许缩的下限：`MIN_INPUT_FONT_PX = 16`、`MIN_ICON_TOUCH_PX = 40`、`MIN_NAV_TOUCH_PX = 44`；
- `SUPPORT_MODAL`：2026-12-09 定稿文案与尺寸（二维码 200px、容器 `max-w-[320px]`）；
- `controlClass()` / `classToPx()`：取档位类名、把尺寸类折算成 px。
- 结构断言写在测试里：手机档不许出现 `sm:` 变体、桌面档必须全部是变体类（写反就会红）。

### sse-client.js

- `parseSSEStream(stream, onEvent, {signal})`：任意字节拆包、UTF-8 中文、CRLF/LF/CR、注释、多行 data、event/id/retry。
- `connectSSE({url, headers, credentials, query, onEvent, onState, retry})`：可取消，401/403 不重试，
  网络错误 / 5xx / 流中断按指数退避，默认最多重试 5 次。

### api-base.js —— 组件默认 API 前缀

- `resolveApiBase({baseUrl, global})`：直连部署返回 `/api`；飞牛网关版（`/app/<包名>/`）返回
  `/app/<包名>/api`。优先从 `baseUrl`（应用里传 `import.meta.env.BASE_URL`）解析网关前缀，
  构建忘带时按 `__FNOS_GATEWAY__` + `location.pathname` 兜底，口径与 `app-url.js` 一致。
- `web/vue/` 的 ConfigSettings / UserPermission / OrgPermission / CaptchaField / OtpField
  默认 `apiBase` 用它生成；复制组件时同时把本文件复制成 `<应用>/web/src/utils/api-base.js`。

### support-policy.js

- `createSupportPromptPolicy({appID, storage, legacy})`：永久「已支持」与「当前版本已提示」分离；
  关闭 / 暂不支持 / 手动打开只记当前版本；升级后可再自动提示一次。
- `createVersionedDismissal({appID, channel, storage})`：按目标版本关闭提醒，关 v1 不影响 v2。
- 键统一带 `fungo:<appID>:` 命名空间；存储异常安全降级。

## vue/ 组件模板

见 [vue/README.md](vue/README.md)：ConfirmDialog / Toast / Modal / SupportModal / LoginView / RegisterView，
合并 rental 与 medcare 两家语义，并把家族硬约束写死在模板里。

## 测试与门禁

```bash
node --test web/*.test.mjs scripts/*.test.mjs          # 纯模块 + 门禁自测
node scripts/check-web-conventions.mjs web             # 自查本目录（当前 0 命中）
node scripts/check-web-conventions.mjs ../<应用>/web/src   # 对某个应用跑硬约束门禁
npm --prefix web test                                  # 只跑 web 纯模块测试
```
