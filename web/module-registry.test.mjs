import test from "node:test";
import assert from "node:assert/strict";

import {
  MODULE_DISABLED_TEXT,
  MODULE_MISSING_DEPS_PREFIX,
  buildModuleNav,
  canOpenModule,
  describeState,
  labelsOf,
  normalizeModules,
} from "./module-registry.js";

const sample = [
  { id: "space", displayName: "空间", routePrefix: "/space", navPosition: 10, enabled: true, available: true },
  { id: "chores", displayName: "家务", routePrefix: "/chores", navPosition: 20, enabled: true, available: false, missing: ["space"], requires: ["space"] },
  { id: "points", displayName: "积分", routePrefix: "points", navPosition: 5, enabled: false, available: false },
  { id: "calendar", displayName: "日历", routePrefix: "/calendar/", navPosition: 15, enabled: true },
];

test("归一化：字段缺失按可用处理，绝不因后端少给字段而藏入口", () => {
  const [calendar] = normalizeModules(sample).filter((m) => m.id === "calendar");
  assert.equal(calendar.enabled, true);
  assert.equal(calendar.available, true, "available 未给出时应回落到 enabled 的值");
});

test("归一化：只认非空 id，脏条目直接丢弃", () => {
  const got = normalizeModules([null, undefined, {}, { id: "  " }, { id: "ok", displayName: "  " }]);
  assert.deepEqual(got.map((m) => m.id), ["ok"]);
  assert.equal(got[0].displayName, "ok", "缺显示名时回落 id，不能显示空白");
});

test("归一化：兼容 items 包装与 snake_case 字段", () => {
  const got = normalizeModules({ items: [{ id: "a", route_prefix: "/a/x/", enabled: true }] });
  assert.equal(got[0].routePrefix, "/a/x", "尾斜杠应被去掉");
  assert.equal(normalizeModules([{ id: "b", routePrefix: "b" }])[0].routePrefix, "/b", "缺前导斜杠应补上");
  assert.equal(normalizeModules([]).length, 0);
  assert.equal(normalizeModules(null).length, 0);
});

test("导航分三档：可用 / 被依赖挡住 / 已停用", () => {
  const nav = buildModuleNav(sample);
  assert.deepEqual(nav.visible.map((m) => m.id), ["space", "calendar"], "应按 navPosition 升序（空间 10 在日历 15 前）");
  assert.deepEqual(nav.blocked.map((m) => m.id), ["chores"]);
  assert.deepEqual(nav.hidden.map((m) => m.id), ["points"]);
  assert.match(nav.blocked[0].reason, new RegExp(MODULE_MISSING_DEPS_PREFIX + "空间"), "依赖要用中文名点名");
  assert.equal(nav.visible[0].reason, "");
});

test("navPosition 相同按 id 稳定排序，重复调用结果一致", () => {
  const items = [
    { id: "zeta", navPosition: 7 },
    { id: "alpha", navPosition: 7 },
    { id: "mid", navPosition: 7 },
  ];
  const first = buildModuleNav(items).visible.map((m) => m.id).join(",");
  const second = buildModuleNav(items).visible.map((m) => m.id).join(",");
  assert.equal(first, "alpha,mid,zeta");
  assert.equal(second, first);
});

test("active 只匹配自己的前缀，不被相似路径误判", () => {
  const nav = buildModuleNav(sample, { currentPath: "/chores/list" });
  const chores = nav.blocked.find((m) => m.id === "chores");
  assert.equal(chores.active, true);
  assert.equal(nav.visible.every((m) => m.active === false), true);
  assert.equal(buildModuleNav(sample, { currentPath: "/choresx" }).blocked.find((m) => m.id === "chores").active, false, "/choresx 不该点亮 /chores");
  assert.equal(buildModuleNav(sample).visible[0].active, false, "没给 currentPath 时全部非激活");
});

test("依赖没给 missing 时退回 requires 点名", () => {
  const state = describeState({ id: "a", enabled: true, available: false, requires: ["space"], missing: [] }, { space: "空间" });
  assert.equal(state, MODULE_MISSING_DEPS_PREFIX + "空间");
});

test("既停用又缺依赖时以停用为准（更贴近管理员操作）", () => {
  assert.equal(describeState({ id: "a", enabled: false, available: false, missing: ["b"] }), MODULE_DISABLED_TEXT);
  assert.equal(describeState({ id: "a", enabled: true, available: true }), "");
});

test("缺依赖但一个名字都点不出来时给通用文案，不留空串", () => {
  const state = describeState({ id: "a", enabled: true, available: false, missing: [], requires: [] });
  assert.equal(state, MODULE_DISABLED_TEXT);
});

test("canOpenModule：路由守卫用得上", () => {
  assert.deepEqual(canOpenModule(sample, "space"), { ok: true, reason: "" });
  assert.match(canOpenModule(sample, "chores").reason, /空间/);
  assert.equal(canOpenModule(sample, "points").reason, MODULE_DISABLED_TEXT);
  assert.equal(canOpenModule(sample, "ghost").ok, false, "未注册的模块不能放行");
  assert.match(canOpenModule(sample, "ghost").reason, /未在当前版本启用/);
  assert.equal(canOpenModule(null, "space").ok, false);
});

test("labelsOf 供页面反查依赖名", () => {
  assert.deepEqual(labelsOf(normalizeModules(sample)), { space: "空间", chores: "家务", points: "积分", calendar: "日历" });
});