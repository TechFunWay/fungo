/**
 * 前端 API 前缀解析（无框架、零依赖）。
 *
 * 直连部署返回 "/api"；飞牛网关版（应用挂在 /app/<包名>/ 下，core/server 只在该前缀下
 * 挂 /api）必须返回 "/app/<包名>/api" —— 否则 fetch("/api/...") 会打到网关根而失败。
 *
 * 来源优先级（与 web/app-url.js 的 resolveAppBase 同一套前缀口径）：
 * 1. options.baseUrl 里能解析出的 /app/<包名>（应用里通常传 import.meta.env.BASE_URL）；
 * 2. globalThis.__FNOS_GATEWAY__ === true 时从 location.pathname 现算（构建忘了带
 *    VITE_BASE_PATH 的兜底）；
 * 3. 都没有就是直连部署，返回 "/api"。
 *
 * 组件上的显式 apiBase prop 仍然优先于这里的结果（本函数只用于默认值）。
 */

/** 网关前缀的形状：/app/<包名>，包名只含小写字母、数字与连字符。 */
const GATEWAY_PREFIX_RE = /^\/app\/[a-z0-9][a-z0-9-]*/;

/**
 * @param {{baseUrl?: string, global?: any}} [options]
 * @returns {string} 以 "/api" 结尾的 API 基地址，不带尾斜杠
 */
export function resolveApiBase(options = {}) {
  const host = options.global || globalThis;
  const baseUrl = String(options.baseUrl ?? "").trim();
  if (baseUrl) {
    const normalized = baseUrl.startsWith("/") ? baseUrl : "/" + baseUrl;
    const match = GATEWAY_PREFIX_RE.exec(normalized);
    if (match) return match[0] + "/api";
  }
  if (host && host.__FNOS_GATEWAY__ === true) {
    const pathname = String((host.location && host.location.pathname) || "");
    const match = GATEWAY_PREFIX_RE.exec(pathname);
    if (match) return match[0] + "/api";
  }
  return "/api";
}

export default resolveApiBase;
