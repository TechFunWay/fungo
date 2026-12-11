/**
 * AppForge 应用内地址拼接（无框架、零依赖）。
 *
 * 解决的问题（contract 2026-10-11 打印页实测坑）：飞牛网关模式下前端构建带
 * VITE_BASE_PATH=/app/<包名>/，应用全部页面都住在这个网关前缀之下；而
 * window.open("/print/contract/1")、location.href = "/xxx" 这类**根绝对路径**没有 base
 * 概念，会把前缀整个丢掉，浏览器直接去敲网关根路径，网关认不出就兜底转去飞牛相册，
 * 现场表现是「点打印报错、后退回了相册」。
 *
 * 口径：
 * - 凡是「开新窗口 / 整页跳转」到应用内页面，一律走 appHref()，不要手拼绝对路径；
 * - **router.push / router.replace 不受这条影响**：vue-router 的 history 用
 *   createWebHistory(base) 创建，base 里已经带上网关前缀，路由内部会自动加，
 *   在这里再拼一次反而会变成 /app/<包名>/app/<包名>/xxx；
 * - 外链与绝对 URL（http(s)、协议相对 //、mailto、tel、data、blob、javascript）原样返回，
 *   绝不加前缀——加了就变成访问自己服务器上的一个假路径。
 *
 * base 的三种来源，优先级从高到低：
 * 1. 显式传入的 options.base（应用里通常是 import.meta.env.BASE_URL，构建期就已确定）；
 * 2. globalThis.__APPFORGE_BASE_URL__（运行时注入，给服务端渲染入口用的兜底）；
 * 3. 网关标志 globalThis.__FNOS_GATEWAY__ === true 时，按当前 location.pathname 现算出
 *    /app/<包名>/。这一路专门兜「构建时忘了带 VITE_BASE_PATH」的情况：标志位本身不带
 *    包名，只能从地址栏读。
 * 三条都拿不到就是直连部署，base 取 "/"，appHref 退化成原样返回根绝对路径。
 */

/** 网关前缀的形状：/app/<包名>，包名只含小写字母、数字与连字符（与 fnpack 包名口径一致）。 */
const GATEWAY_PREFIX_RE = /^\/app\/[a-z0-9][a-z0-9-]*/;
const ABSOLUTE_RE = /^[a-z][a-z0-9+.-]*:/i;
const PROTOCOL_RELATIVE_RE = /^\/\//;

/** 是不是「不归我们管」的地址：绝对 URL、协议相对 URL、#片段以外的特殊写法。 */
export function isExternalHref(value) {
  const text = String(value ?? "").trim();
  if (!text) return false;
  if (PROTOCOL_RELATIVE_RE.test(text)) return true;
  if (text.startsWith("#")) return false;
  return ABSOLUTE_RE.test(text);
}

/** 当前页面是不是由飞牛统一网关的 socket 服务出来的（服务端在入口 HTML 里注入标志）。 */
export function onFnOSGatewayOrigin(globalObject = globalThis) {
  return !!(globalObject && globalObject.__FNOS_GATEWAY__ === true);
}

const normalizeBase = (value) => {
  const text = String(value ?? "").trim();
  if (!text) return "";
  const withLeading = text.startsWith("/") ? text : "/" + text;
  return withLeading.endsWith("/") ? withLeading : withLeading + "/";
};

/**
 * 解析应用 base，结果始终以 "/" 开头并以 "/" 结尾（直连部署就是 "/"）。
 * @param {{base?:string, global?:any}} [options] global 用于注入测试环境（含 location / 标志位）
 * @returns {string}
 */
export function resolveAppBase(options = {}) {
  const explicit = normalizeBase(options.base);
  if (explicit) return explicit;

  const host = options.global || globalThis;
  const injected = normalizeBase(host && host.__APPFORGE_BASE_URL__);
  if (injected) return injected;

  if (onFnOSGatewayOrigin(host)) {
    const pathname = String((host.location && host.location.pathname) || "");
    const match = GATEWAY_PREFIX_RE.exec(pathname);
    if (match) return match[0] + "/";
  }
  return "/";
}

/** 把 href 拆成 路径 / 查询 / 片段 三段（片段取第一个 #，后面整段照搬）。 */
function splitHref(href) {
  const hashAt = href.indexOf("#");
  const hash = hashAt >= 0 ? href.slice(hashAt) : "";
  const main = hashAt >= 0 ? href.slice(0, hashAt) : href;
  const queryAt = main.indexOf("?");
  return {
    path: queryAt >= 0 ? main.slice(0, queryAt) : main,
    query: queryAt >= 0 ? main.slice(queryAt + 1) : "",
    hash,
  };
}

/** 追加 / 覆盖查询参数与片段；undefined、null、空串视为不传，不会拼出 ?a= 这种脏参数。 */
function rebuildHref(href, query, hash) {
  const parts = splitHref(href);
  const search = new URLSearchParams(parts.query);
  if (query && typeof query === "object") {
    for (const [key, value] of Object.entries(query)) {
      if (value === undefined || value === null || value === "") continue;
      search.set(key, Array.isArray(value) ? value.join(",") : String(value));
    }
  }
  const text = search.toString();
  const fragment = parts.hash || (hash ? "#" + String(hash).replace(/^#*/, "") : "");
  return parts.path + (text ? "?" + text : "") + fragment;
}

/**
 * 拼出带 base 前缀的应用内地址。
 *
 * @param {string} path 应用内路径，"/print/1"、"print/1"、"/print/1?x=1#y" 都接受
 * @param {{base?:string, query?:Record<string, any>, hash?:string, global?:any}} [options]
 *        query 追加/覆盖查询参数；hash 追加片段（写不写前导 # 都行）
 * @returns {string}
 */
export function appHref(path, options = {}) {
  const raw = String(path ?? "").trim();
  if (!raw) return resolveAppBase(options);

  // 纯片段是同页锚点，与 base 无关，原样带参数返回。
  if (raw.startsWith("#")) return rebuildHref(raw, options.query, options.hash);

  if (isExternalHref(raw)) return rebuildHref(raw, options.query, options.hash);

  const base = resolveAppBase(options);
  const strip = (value) => value.replace(/^\/+/, "").replace(/\/+$/, "");
  const baseCore = strip(base);
  const rel = strip(raw);
  // 已经带前缀的地址不重复加（打印回跳、别人传进来的完整 href 都会走到这里）。
  const alreadyPrefixed = baseCore !== "" && (rel === baseCore || rel.startsWith(baseCore + "/"));
  const finalPath = alreadyPrefixed || baseCore === "" ? rel : baseCore + "/" + rel;
  // 空 rel（只传了 "/"）要还原成 base 本身，别拼出 "/app/pkg" 这种少了尾斜杠的地址。
  const href = rel === "" ? base : "/" + finalPath;
  return rebuildHref(href, options.query, options.hash);
}

/**
 * 「应用内页面开新窗口」的统一入口：负责拼地址（appHref）并如实回报成败。
 * 内置浏览器 / WebView 常把 window.open 拦下（返回 null 或直接抛错），旧写法
 * window.open(...) 一扔就不管，现场表现是「点打印没反应」（2026-10-30 粉丝反馈）。
 * 调用方拿到 false 时应退回同标签跳转（assignAppPage），保证用户总能到得了目标页面。
 *
 * @param {string} path
 * @param {{target?:string, features?:string, base?:string, query?:Record<string,any>, global?:any}} [options]
 * @returns {boolean} 是否成功开出新窗口
 */
export function openAppPage(path, options = {}) {
  const host = options.global || globalThis;
  const url = appHref(path, options);
  try {
    const win = host.window || host;
    return !!(win && win.open && win.open(url, options.target || "_blank", options.features));
  } catch (_) {
    return false;
  }
}

/** 整页跳转到应用内页面（同样带前缀）。返回拼好的地址，便于测试与日志。 */
export function assignAppPage(path, options = {}) {
  const host = options.global || globalThis;
  const url = appHref(path, options);
  if (host.location && typeof host.location.assign === "function") host.location.assign(url);
  return url;
}

export default appHref;
