// web/menu.test.mjs：菜单消费件的纯函数测试。
import { strict as assert } from "node:assert";
import { test } from "node:test";

import {
  buildMenuTree,
  can,
  canAll,
  canAny,
  findMenuByPath,
  flattenMenus,
  normalizeMenus,
} from "./menu.js";

test("can / canAll / canAny 按能力键判断，空键放行", () => {
  const caps = ["order:view", "order:create"];
  assert.equal(can(caps, "order:view"), true);
  assert.equal(can(caps, "order:delete"), false);
  assert.equal(can(caps, ""), true);
  assert.equal(can(null, "order:view"), false);
  assert.equal(canAll(caps, ["order:view", "order:create"]), true);
  assert.equal(canAll(caps, ["order:view", "order:delete"]), false);
  assert.equal(canAll(caps, []), true);
  assert.equal(canAny(caps, ["order:delete", "order:view"]), true);
  assert.equal(canAny(caps, ["order:delete"]), false);
});

test("canAll / canAny 传单个字符串按一个能力键判断，非法类型默认拒绝", () => {
  const caps = ["order:view", "order:create"];
  assert.equal(canAny(caps, "order:view"), true);
  assert.equal(canAny(caps, "order:delete"), false);
  assert.equal(canAll(caps, "order:view"), true);
  assert.equal(canAll(caps, "order:delete"), false);
  // undefined/null 仍当空能力列表（与空数组一致：可选动作放行）
  assert.equal(canAll(caps, undefined), true);
  assert.equal(canAny(caps, null), true);
  // 非法类型不能 fail-open
  for (const bad of [{ key: "order:view" }, 123, true]) {
    assert.equal(canAll(caps, bad), false, JSON.stringify(bad));
    assert.equal(canAny(caps, bad), false, JSON.stringify(bad));
  }
});

test("normalizeMenus 兼容 items 包装、丢弃残缺节点并按 sort/id 排序", () => {
  const tree = normalizeMenus({
    items: [
      { id: "report", label: "报表", sort: 10, route: "/reports" },
      { id: "order", label: "工单", sort: 20, children: [{ id: "order.list", label: "列表", sort: 1 }] },
      { id: "broken" },
      { label: "没有 id" },
      null,
    ],
  });
  assert.deepEqual(tree.map((node) => node.id), ["report", "order"]);
  assert.equal(tree[1].children[0].id, "order.list");
  assert.equal(tree[0].cap, "");
  assert.equal(tree[0].module, "");
});

test("buildMenuTree 与 normalizeMenus 同语义，空输入返回空数组", () => {
  assert.deepEqual(buildMenuTree(null), []);
  assert.deepEqual(buildMenuTree({ items: [] }), []);
  const tree = buildMenuTree([{ id: "a", label: "甲" }]);
  assert.equal(tree.length, 1);
  assert.deepEqual(tree[0].children, []);
});

test("flattenMenus 带 depth 拍平；findMenuByPath 命中路径边界内最深的菜单", () => {
  const tree = normalizeMenus([
    {
      id: "order",
      label: "工单",
      route: "/orders",
      children: [
        { id: "order.settings", label: "设置", route: "/orders/settings" },
        { id: "order.list", label: "列表", route: "/orders/list" },
      ],
    },
    { id: "report", label: "报表", route: "/reports" },
  ]);
  const flat = flattenMenus(tree);
  assert.deepEqual(flat.map((node) => `${node.depth}:${node.id}`), [
    "0:order",
    "1:order.list",
    "1:order.settings",
    "0:report",
  ]);
  assert.equal(findMenuByPath(tree, "/orders/settings?tab=1")?.id, "order.settings");
  assert.equal(findMenuByPath(tree, "/orders/list/")?.id, "order.list");
  assert.equal(findMenuByPath(tree, "/orders")?.id, "order");
  assert.equal(findMenuByPath(tree, "/orders-archive"), null);
  assert.equal(findMenuByPath(tree, ""), null);
});
