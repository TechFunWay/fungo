// web/menu.js：GET /api/menus 的前端消费件。
//
// 后端已经按「能力 + 模块可用性 + 隐藏配置」过滤好了树，这里只做三件事：
// 归一化（容错）、按钮级能力判断、按路径找当前菜单。
// 与 module-registry.js 同风格：纯函数、零依赖，可直接 node --test。
//
// 典型用法：
//   import { normalizeMenus, can, canAll } from "../utils/menu.js";
//   const tree = normalizeMenus((await res.json()).data);
//   navItems.value = tree;
//   <button v-if="can(caps, 'order:create')">新建工单</button>

/**
 * 单个能力判断。key 为空视为「登录即可」。
 * @param {string[]|null|undefined} caps 当前用户能力键
 * @param {string|null|undefined} key 能力键，如 order:create
 * @returns {boolean}
 */
export function can(caps, key) {
  if (!key) return true;
  const list = Array.isArray(caps) ? caps : [];
  return list.includes(key);
}

/**
 * 多个能力全中判断。空数组视为 true，便于可选动作。
 * @param {string[]|null|undefined} caps
 * @param {string[]|null|undefined} keys
 * @returns {boolean}
 */
export function canAll(caps, keys) {
  const list = Array.isArray(caps) ? caps : [];
  const wanted = normalizeKeys(keys);
  if (wanted === null) return false;
  return wanted.every((key) => !key || list.includes(key));
}

/**
 * 任意一个能力命中。
 * @param {string[]|null|undefined} caps
 * @param {string[]|null|undefined} keys
 * @returns {boolean}
 */
export function canAny(caps, keys) {
  const list = Array.isArray(caps) ? caps : [];
  const wanted = normalizeKeys(keys);
  if (wanted === null) return false;
  if (!wanted.length) return true;
  return wanted.some((key) => !key || list.includes(key));
}

/**
 * 能力键归一化：数组原样使用；单个字符串按一个能力键处理（与 can 口径一致）；
 * null/undefined 视为空；其它非法类型返回 null，由调用方按拒绝处理（不 fail-open）。
 * @param {string[]|string|null|undefined} keys
 * @returns {string[]|null}
 */
function normalizeKeys(keys) {
  if (Array.isArray(keys)) return keys;
  if (typeof keys === "string") return keys ? [keys] : [];
  if (keys === null || keys === undefined) return [];
  return null;
}

function text(value) {
  return typeof value === "string" ? value.trim() : "";
}

function normalizeNode(raw) {
  if (!raw || typeof raw !== "object") return null;
  const id = text(raw.id);
  const label = text(raw.label);
  if (!id || !label) return null;
  return {
    id,
    label,
    route: text(raw.route),
    icon: text(raw.icon),
    sort: Number.isFinite(raw.sort) ? raw.sort : 0,
    cap: text(raw.cap),
    module: text(raw.module),
    children: normalizeMenus(raw.children),
  };
}

/**
 * 把接口返回归一化成稳定树：去掉没有 id/label 的节点，同级按 sort、id 排序。
 * 字段缺失按「无路由、无图标、不需要能力」处理，绝不因为后端少给字段把菜单藏掉。
 * @param {Array<object>|{items?: Array<object>}|null|undefined} payload
 * @returns {Array<object>}
 */
export function normalizeMenus(payload) {
  const list = Array.isArray(payload)
    ? payload
    : Array.isArray(payload?.items)
      ? payload.items
      : [];
  return list
    .map(normalizeNode)
    .filter(Boolean)
    .sort((left, right) => left.sort - right.sort || left.id.localeCompare(right.id));
}

/**
 * 语义别名：接口已经返回树，buildMenuTree 只做归一化，方便应用侧读起来像「建树」。
 * @param {Array<object>|{items?: Array<object>}|null|undefined} payload
 * @returns {Array<object>}
 */
export function buildMenuTree(payload) {
  return normalizeMenus(payload);
}

/**
 * 拍平成带 depth 的列表，用于面包屑、搜索与「当前菜单」高亮。
 * @param {Array<object>} nodes
 * @param {number} depth
 * @returns {Array<object>}
 */
export function flattenMenus(nodes, depth = 0) {
  const out = [];
  for (const node of Array.isArray(nodes) ? nodes : []) {
    out.push({ ...node, depth });
    out.push(...flattenMenus(node.children, depth + 1));
  }
  return out;
}

/**
 * 按路径找最深的匹配菜单（精确或前缀，要求路径落在段落边界上）。
 * @param {Array<object>} nodes
 * @param {string} path
 * @returns {object|null}
 */
export function findMenuByPath(nodes, path) {
  const target = text(path).split("?")[0].replace(/\/+$/, "");
  if (!target) return null;
  let best = null;
  for (const node of flattenMenus(nodes)) {
    if (!node.route) continue;
    const route = node.route.replace(/\/+$/, "");
    if (target === route || target.startsWith(route + "/")) {
      if (!best || route.length > best.route.replace(/\/+$/, "").length) best = node;
    }
  }
  return best;
}
