/**
 * Fungo 统一响应解包（无框架、零依赖）。
 *
 * 输入 fetch 的 status 与 bodyText，输出 { ok, code, message, data, action }，
 * 让家族各应用共用同一套「这次请求到底成没成功、该跟用户说什么」的判定口径。
 *
 * 必须挡住的两类坑：
 * 1. 后端业务失败统一是 HTTP 4xx + { code, message }，页面 catch 里写死「网络异常」
 *    等于把服务端已经说清楚的原因丢掉（父仓库 .agents/memory/api-error-messages.md）。
 * 2. HTTP 200 不一定是数据：SPA 回落会把未知路径交给 index.html，飞牛网关接入层会直接
 *    回 200 纯文本 "invalid token"。这两种都要判成失败，不能让 code 变 undefined 之后
 *    一路走成功分支（reminders / bill 的「加载配置失败」就是这么来的）。
 *
 * 硬性口径：不许把后端原始错误直接抛给 UI。
 * - message 只允许是服务端写给用户看的一句话，或本文件映射表里的中文；
 * - JSON 解析失败、HTML 回落、Go 堆栈与 SQL 报错一律换成中文提示，原文只进 detail
 *   字段（给 console 与日志用），绝不进界面文案。
 *
 * action 是动作建议，调用方按它决定跳转还是提示：
 * - none   成功，界面按 data 渲染；
 * - toast  失败但提示一次即可（用项目里的 Toast 组件，不许用原生弹窗）；
 * - login  登录态问题：清本地登录态并跳登录页；
 * - silent 静默处理，只记日志不打扰用户（模块停用、页面自己会处理的预期分支）。
 */

export const ACTION = Object.freeze({
  NONE: "none",
  TOAST: "toast",
  LOGIN: "login",
  SILENT: "silent",
});

/** 底座业务码（1001–1099，见 core/response/response.go）的中文提示。 */
export const BUSINESS_CODE_TEXT = Object.freeze({
  1001: "用户名已存在，换一个再试",
  1002: "用户名或密码不正确",
  1003: "注册功能已关闭，请联系管理员开启",
  1004: "该功能模块已停用",
  1005: "空间里至少要保留一名管理员",
  1006: "该成员已经在当前空间里",
  1007: "当前账号已经加入了一个家庭空间",
});

/**
 * 业务码对应的动作建议。
 * 1004 与 1006/1007 是页面能自己决定怎么呈现的预期分支（模块停用、重复加入、
 * 已有空间），一律静默：调用方要么本来就不该走到这里，要么会按 code 显示专门文案。
 */
export const BUSINESS_CODE_ACTION = Object.freeze({
  1001: ACTION.TOAST,
  1002: ACTION.TOAST,
  1003: ACTION.TOAST,
  1004: ACTION.SILENT,
  1005: ACTION.TOAST,
  1006: ACTION.SILENT,
  1007: ACTION.SILENT,
});

/** HTTP 状态码的中文兜底文案（服务端没给 message 时才用）。 */
export const HTTP_STATUS_TEXT = Object.freeze({
  400: "请求内容有误，请检查后重试",
  401: "登录已过期，请重新登录",
  403: "没有权限执行该操作",
  404: "要找的内容不存在，可能已被删除",
  405: "该操作不被支持",
  408: "请求超时，请稍后重试",
  409: "与现有数据冲突，请刷新后重试",
  413: "上传内容太大，请精简后重试",
  422: "填写的内容不符合要求，请检查后重试",
  429: "操作过于频繁，请稍后再试",
  500: "服务暂时不可用，请稍后重试",
  501: "该功能尚未支持",
  502: "服务连接失败，请稍后重试",
  503: "服务正在维护，请稍后重试",
  504: "服务响应超时，请稍后重试",
});

/** 只有 401 需要跳登录；其余状态提示一次或静默，不做二次跳转。 */
export const HTTP_STATUS_ACTION = Object.freeze({
  401: ACTION.LOGIN,
  403: ACTION.TOAST,
  404: ACTION.TOAST,
  408: ACTION.TOAST,
  429: ACTION.TOAST,
  500: ACTION.TOAST,
  502: ACTION.TOAST,
  503: ACTION.TOAST,
  504: ACTION.TOAST,
});

const TEXT = {
  offline: "网络不可用，请检查连接后重试",
  html: "服务返回的是页面而不是数据，请刷新后重试",
  gatewayToken: "登录状态已失效，请从飞牛桌面重新打开或刷新页面",
  badBody: "返回内容无法识别，请稍后重试",
  fallback: "操作失败，请稍后重试",
};

const MAX_MESSAGE_LENGTH = 120;

const isHtmlBody = (text, contentType) => {
  if (contentType && /html/i.test(contentType)) return true;
  const trimmed = String(text).trimStart();
  // 合法 JSON 不可能以 "<" 开头；先看正文是不是从标签开始，再判断是不是 HTML 页面。
  // 之前直接 head.includes("<html") 会把 data 里带 <html> 片段的成功响应误判成 SPA 回落。
  if (!trimmed.startsWith("<")) return false;
  const head = trimmed.slice(0, 300).toLowerCase();
  return head.startsWith("<!doctype html") || head.startsWith("<html") || head.startsWith("<head")
    || head.startsWith("<!--") || head.includes("<html");
};

/**
 * 这段服务端文案能不能直接给用户看。
 * 判定偏保守：多行、含堆栈特征、明显是英文技术串的，一律判「不能」，换成中文兜底。
 * 宁可少透出一句原文，也不要把 Go 堆栈或 SQL 报错显示在界面上。
 */
const isUserFacing = (value) => {
  if (typeof value !== "string") return false;
  const text = value.trim();
  if (!text || text.length > MAX_MESSAGE_LENGTH) return false;
  if (/[\r\n\t]/.test(text)) return false;
  if (/goroutine [0-9 ]+\[/i.test(text)) return false;
  if (/\.go:[0-9]+/i.test(text)) return false;
  if (/\bpanic:/i.test(text)) return false;
  if (/\b(sqlite|sql:|no such table|driver::?values|json: cannot)/i.test(text)) return false;
  if (/^\s*[\[{<]/.test(text)) return false;
  return true;
};

const truncateDetail = (value, limit) => {
  const text = typeof value === "string" ? value : value === undefined || value === null ? "" : String(value);
  if (!text.trim()) return "";
  return text.length > limit ? text.slice(0, limit) + "…" : text;
};

const statusText = (status) => HTTP_STATUS_TEXT[status] || TEXT.fallback;
const statusAction = (status) => HTTP_STATUS_ACTION[status] || ACTION.TOAST;

/**
 * 统一解包入口。
 *
 * @param {{status?: number, bodyText?: string, contentType?: string}} input fetch 的 status、
 *        响应正文文本、Content-Type（可省略，省略时按正文猜是否 HTML）
 * @returns {{ok:boolean, code:number|null, message:string, data:*, action:string, status:number, detail:string}}
 */
export function resolveApiResponse(input = {}) {
  const status = Number(input.status) || 0;
  const bodyText = typeof input.bodyText === "string" ? input.bodyText : "";
  const contentType = typeof input.contentType === "string" ? input.contentType : "";

  const result = (patch) => ({
    ok: false,
    code: null,
    message: TEXT.fallback,
    data: null,
    action: ACTION.TOAST,
    status,
    detail: "",
    ...patch,
  });

  // 0 号状态：fetch 直接抛错（断网、DNS、CORS、超时）。没拿到任何响应体，只能给网络文案。
  if (status === 0) return result({ message: TEXT.offline });

  // SPA 回落 / 网关兜底页：拿到的是 HTML，绝不可能是业务数据。
  if (isHtmlBody(bodyText, contentType)) {
    // 401/403 的 HTML 多半是被登录页挡回来了，按登录态处理更有用。
    if (status === 401 || status === 403) {
      return result({ message: TEXT.gatewayToken, action: ACTION.LOGIN, detail: truncateDetail(bodyText, 160) });
    }
    // 5xx 用状态码文案（多半是网关或静态资源服务炸了），其余给「刷新」提示；都只提示一次。
    return result({
      message: status >= 500 ? statusText(status) : TEXT.html,
      action: ACTION.TOAST,
      detail: truncateDetail(bodyText, 160),
    });
  }

  // 网关接入层的 200 "invalid token"：不是业务数据，是登录态问题。
  const plain = bodyText.trim();
  if (status >= 200 && status < 300 && plain && !plain.startsWith("{") && !plain.startsWith("[")
    && /invalid\s*token/i.test(plain)) {
    return result({ message: TEXT.gatewayToken, action: ACTION.LOGIN, detail: truncateDetail(plain, 160) });
  }

  let payload = null;
  if (plain) {
    try {
      payload = JSON.parse(plain);
    } catch (error) {
      // 非 2xx 时状态码更有信息量（404 页面丢失、500 服务炸了），优先按状态映射。
      if (status < 200 || status >= 300) {
        return result({ message: statusText(status), action: statusAction(status), detail: truncateDetail(bodyText, 200) });
      }
      return result({ message: TEXT.badBody, detail: truncateDetail(error && error.message, 160) });
    }
  }

  const envelope = payload && typeof payload === "object" && !Array.isArray(payload) ? payload : null;
  // 只认真正的数字或非空数字字符串：Number(null) / Number("") 都是 0，不能把缺 code 的
  // 响应误判成 code === 0 的成功。
  let code = null;
  const rawCode = envelope ? envelope.code : undefined;
  if (typeof rawCode === "number" && Number.isFinite(rawCode)) {
    code = rawCode;
  } else if (typeof rawCode === "string" && rawCode.trim() !== "" && Number.isFinite(Number(rawCode))) {
    code = Number(rawCode);
  }
  const serverMessage = envelope && typeof envelope.message === "string" ? envelope.message.trim() : "";
  const okStatus = status >= 200 && status < 300;

  // 成功：必须是 2xx 且 code === 0（0 是底座唯一的成功码）。
  if (okStatus && code === 0) {
    return result({ ok: true, code: 0, message: "", data: envelope.data === undefined ? null : envelope.data, action: ACTION.NONE });
  }

  // 失败：文案优先级 —— 服务端人类可读 message > 业务码映射 > HTTP 状态映射 > 通用兜底。
  const businessText = code !== null ? BUSINESS_CODE_TEXT[code] : undefined;
  const httpLikeText = code !== null ? HTTP_STATUS_TEXT[code] : undefined;
  let message = "";
  if (isUserFacing(serverMessage)) message = serverMessage;
  else if (businessText) message = businessText;
  else if (httpLikeText && code < 1000) message = httpLikeText;
  else if (code !== null && !okStatus) message = statusText(status);
  else if (code !== null) message = TEXT.fallback;
  else if (!okStatus) message = statusText(status);
  else if (!plain) message = TEXT.badBody;
  else message = TEXT.fallback;

  // 动作：401 一律跳登录；其余看业务码映射，没映射的按 HTTP 状态；2xx+code 非 0 提示一次。
  let action;
  if (status === 401 || code === 401) action = ACTION.LOGIN;
  else if (code !== null && BUSINESS_CODE_ACTION[code]) action = BUSINESS_CODE_ACTION[code];
  else if (!okStatus) action = statusAction(status);
  else action = ACTION.TOAST;

  return result({
    code,
    message,
    data: envelope && envelope.data !== undefined ? envelope.data : null,
    action,
    detail: truncateDetail(serverMessage || bodyText, 200),
  });
}

/**
 * fetch Response 便捷入口：一次读完正文再解包。
 * 注意 Response 正文只能读一次，需要自己处理二进制（blob）的调用方请改用 resolveApiResponse。
 */
export async function unwrapFetchResponse(response) {
  let bodyText = "";
  try {
    bodyText = await response.text();
  } catch (_) {
    bodyText = "";
  }
  let contentType = "";
  try {
    contentType = (response.headers && response.headers.get("content-type")) || "";
  } catch (_) {
    contentType = "";
  }
  return resolveApiResponse({ status: response && response.status, bodyText, contentType });
}

/** 控制台日志用的短文案：原始错误只到这里，不进界面。 */
export const describeForLog = (resolved) => {
  if (!resolved) return "";
  const parts = ["HTTP " + (resolved.status || 0)];
  if (resolved.code !== null && resolved.code !== undefined) parts.push("code " + resolved.code);
  if (resolved.detail) parts.push(resolved.detail);
  return parts.join(" | ");
};

export default resolveApiResponse;
