// 模块注册表的前端消费件（M2+）：把 GET /api/modules 的响应变成
// 「导航该显示什么、点不动时要说什么」的一份数据。
//
// 为什么要它：后端已经给出了 enabled / available / missing 三态（core/apps），
// 但各应用前端普遍只看 enabled 或直接写死导航数组，于是出现两种坏味道——
//   1. 模块被停用，导航里还在，点进去吃一个 404 + 1004；
//   2. 模块自身开着、依赖被停用，导航照常显示，用户以为是坏了。
// 本模块把判定收在一处，纯函数、零依赖，可单独测。
//
// 典型用法（Vue 里）：
//
//	import { buildModuleNav } from "../utils/module-registry.js";
//	const nav = buildModuleNav(await res.json().then(unwrapData), { currentPath: location.pathname });
//	nav.visible.forEach(render);           // 正常入口
//	nav.blocked.forEach(showDisabledHint); // 置灰 + 原因（"需要先启用：空间"）
//
// 后端字段（core/apps.ModuleView）：
//   id / displayName / icon / routePrefix / navPosition /
//   enabled（自身开关）/ available（真的可用）/ missing（缺哪些依赖）/
//   summary / requires / events / jobs

/** 停用提示文案：管理员与普通人看到的措辞一致，避免各处自造。 */
export const MODULE_DISABLED_TEXT = "该功能已被管理员停用";
/** 依赖缺失提示文案前缀，后面接依赖模块名列表。 */
export const MODULE_MISSING_DEPS_PREFIX = "需要先启用：";

/**
 * 把后端模块列表归一化成本地稳定形状。
 * 容错原则：字段缺失一律按「未知但可用」处理，绝不因为后端少给一个字段就把模块藏起来
 * （导航凭空少一项比文案不友好更难排查）。
 *
 * @param {Array<object>|null|undefined} payload GET /api/modules 的 data
 * @returns {Array<object>} 归一化后的模块数组
 */
export function normalizeModules(payload) {
  const list = Array.isArray(payload) ? payload : Array.isArray(payload?.items) ? payload.items : [];
  return list
    .filter((item) => item && typeof item === "object" && text(item.id))
    .map((item) => {
      const enabled = item.enabled !== false;
      const available = item.available === undefined ? enabled : item.available !== false;
      const missing = unique((Array.isArray(item.missing) ? item.missing : []).map(text).filter(Boolean));
      const requires = unique((Array.isArray(item.requires) ? item.requires : []).map(text).filter(Boolean));
      return {
        id: text(item.id),
        displayName: text(item.displayName) || text(item.id),
        icon: text(item.icon),
        routePrefix: normalizeRoutePrefix(item.routePrefix ?? item.route_prefix),
        navPosition: Number.isFinite(Number(item.navPosition)) ? Number(item.navPosition) : 0,
        summary: text(item.summary),
        enabled,
        available,
        missing,
        requires,
        events: Array.isArray(item.events) ? item.events : [],
        jobs: Array.isArray(item.jobs) ? item.jobs : [],
      };
    });
}

/**
 * 生成导航数据。
 *
 * @param {Array<object>} payload 后端模块列表
 * @param {{currentPath?: string, labelsById?: Record<string,string>}} [options]
 *        currentPath 用来判断 active；labelsById 用依赖 ID 反查中文名（一般传全量模块名表）
 * @returns {{visible: Array<object>, blocked: Array<object>, hidden: Array<object>, byId: Record<string,object>}}
 *          visible：可用入口（含 active 标记）；blocked：自身开着但依赖缺失（置灰 + 原因）；
 *          hidden：被停用（前端直接不渲染，但要能统计到，别悄悄丢数据）
 */
export function buildModuleNav(payload, options = {}) {
  const modules = normalizeModules(payload);
  const labels = { ...labelsOf(modules), ...(options.labelsById || {}) };
  const visible = [];
  const blocked = [];
  const hidden = [];
  for (const item of modules) {
    const view = {
      ...item,
      label: item.displayName,
      reason: describeState(item, labels),
      active: isCurrentPath(options.currentPath, item.routePrefix),
    };
    if (!view.enabled) {
      hidden.push(view);
    } else if (!view.available) {
      blocked.push(view);
    } else {
      visible.push(view);
    }
  }
  const sort = (a, b) => a.navPosition - b.navPosition || compare(a.id, b.id);
  return { visible: visible.sort(sort), blocked: blocked.sort(sort), hidden: hidden.sort(sort), byId: indexById(modules) };
}

/**
 * 单个模块该怎么向用户解释当前状态。返回空串表示正常可用。
 *
 * @param {object} module normalizeModules 产出的单项
 * @param {Record<string,string>} [labelsById] 依赖 ID → 中文名
 * @returns {string}
 */
export function describeState(module, labelsById = {}) {
  if (!module || !module.id) return "";
  if (!module.enabled) return MODULE_DISABLED_TEXT;
  if (!module.available) {
    const names = (module.missing && module.missing.length ? module.missing : module.requires || []).map((id) => labelsById[id] || id);
    return names.length ? MODULE_MISSING_DEPS_PREFIX + names.join("、") : MODULE_DISABLED_TEXT;
  }
  return "";
}

/**
 * 用户要进某个模块时的放行判断：路由守卫里用它替代「只看后端 404」。
 *
 * @param {Array<object>} payload 后端模块列表
 * @param {string} moduleId 想进的模块 ID
 * @returns {{ok: boolean, reason: string}}
 */
export function canOpenModule(payload, moduleId) {
  const hit = normalizeModules(payload).find((m) => m.id === text(moduleId));
  if (!hit) return { ok: false, reason: "该功能未在当前版本启用" };
  if (!hit.enabled) return { ok: false, reason: MODULE_DISABLED_TEXT };
  if (!hit.available) return { ok: false, reason: describeState(hit, labelsOf(normalizeModules(payload))) };
  return { ok: true, reason: "" };
}

/** 供 UI 直接展示的模块元信息表（ID → 中文名），避免各页面重复拼。 */
export function labelsOf(modules) {
  return indexByKey(modules, "displayName");
}

function indexById(modules) {
  return indexByKey(modules, null);
}

function indexByKey(modules, field) {
  const out = {};
  for (const item of modules) {
    out[item.id] = field ? item[field] : item;
  }
  return out;
}

function normalizeRoutePrefix(value) {
  const raw = text(value);
  if (!raw) return "";
  const withSlash = raw.startsWith("/") ? raw : "/" + raw;
  return withSlash.length > 1 ? withSlash.replace(/\/+$/, "") : withSlash;
}

function isCurrentPath(currentPath, routePrefix) {
  const path = text(currentPath);
  const prefix = text(routePrefix);
  if (!path || !prefix) return false;
  return path === prefix || path.startsWith(prefix + "/");
}

function text(value) {
  if (value === null || value === undefined) return "";
  return typeof value === "string" ? value.trim() : String(value).trim();
}

function unique(list) {
  return Array.from(new Set(list));
}

function compare(a, b) {
  return String(a).localeCompare(String(b));
}
