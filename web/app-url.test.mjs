import test from "node:test";
import assert from "node:assert/strict";
import {
  appHref,
  assignAppPage,
  isExternalHref,
  onFnOSGatewayOrigin,
  openAppPage,
  resolveAppBase,
} from "./app-url.js";

const GATEWAY_BASE = "/app/techfunway-contract/";

test("直连部署（base=/）根绝对路径原样返回", () => {
  assert.equal(resolveAppBase({}), "/");
  assert.equal(appHref("/print/contract/1"), "/print/contract/1");
});

test("网关模式下根绝对路径必须补上前缀（2026-10-11 打印页坑）", () => {
  assert.equal(appHref("/print/contract/1", { base: GATEWAY_BASE }), "/app/techfunway-contract/print/contract/1");
  assert.equal(appHref("print/contract/1", { base: GATEWAY_BASE }), "/app/techfunway-contract/print/contract/1");
});

test("base 缺尾斜杠、路径多斜杠都能归一", () => {
  assert.equal(appHref("/x", { base: "/app/p" }), "/app/p/x");
  // 以 // 开头按「协议相对 URL」处理（浏览器语义就是这样），不加前缀；
  // 想指应用内路径就老实写单斜杠。
  assert.equal(appHref("//x", { base: "/app/p/" }), "//x");
  assert.equal(appHref("/x//", { base: "/app/p/" }), "/app/p/x");
  // 子路径的尾斜杠会被归一掉（只有 base 根保留尾斜杠），网关与 Gin 都当同一资源。
  assert.equal(appHref("/x/", { base: "/app/p/" }), "/app/p/x");
});

test("已经带前缀的地址不重复加（避免 /app/p/app/p/x）", () => {
  assert.equal(appHref("/app/p/x", { base: "/app/p/" }), "/app/p/x");
  assert.equal(appHref("app/p", { base: "/app/p/" }), "/app/p");
});

test("query 与 hash 参数保留且可追加，参数写在片段之前", () => {
  assert.equal(
    appHref("/print/1?x=9#top", { base: GATEWAY_BASE }),
    "/app/techfunway-contract/print/1?x=9#top",
  );
  assert.equal(
    appHref("/print/1", { base: GATEWAY_BASE, query: { id: 7, tab: "pdf" } }),
    "/app/techfunway-contract/print/1?id=7&tab=pdf",
  );
  assert.equal(
    appHref("/print/1?keep=1", { base: GATEWAY_BASE, query: { id: 7 }, hash: "sec" }),
    "/app/techfunway-contract/print/1?keep=1&id=7#sec",
  );
  // 同名参数覆盖，不拼出 id=1&id=2。
  assert.equal(
    appHref("/x?id=1", { base: GATEWAY_BASE, query: { id: 2 } }),
    "/app/techfunway-contract/x?id=2",
  );
  // 空值参数不写进去。
  assert.equal(appHref("/x", { base: GATEWAY_BASE, query: { a: "", b: null, c: undefined } }), "/app/techfunway-contract/x");
  assert.equal(appHref("/x", { base: GATEWAY_BASE, query: { a: 0 } }), "/app/techfunway-contract/x?a=0");
  // 参数值里的特殊字符要转义。
  assert.equal(appHref("/x", { base: GATEWAY_BASE, query: { q: "a b&c" } }), "/app/techfunway-contract/x?q=a+b%26c");
});

test("外链与绝对 URL 不误加前缀", () => {
  for (const url of [
    "https://techfunway.cn/docs",
    "http://192.0.2.10:3000/x",
    "//cdn.example.com/a.js",
    "mailto:a@b.c",
    "tel:10086",
    "data:image/png;base64,AAA",
    "blob:https://x/y",
  ]) {
    assert.equal(appHref(url, { base: GATEWAY_BASE }), url, url);
  }
  assert.equal(appHref("https://a.com/b", { base: GATEWAY_BASE, query: { utm: 1 } }), "https://a.com/b?utm=1");
});

test("纯片段是同页锚点，不参与 base 拼接", () => {
  assert.equal(appHref("#top", { base: GATEWAY_BASE }), "#top");
  assert.equal(appHref("#sec", { base: GATEWAY_BASE, query: { q: 1 } }), "?q=1#sec");
});

test("__FNOS_GATEWAY__ 标志下从地址栏现算前缀（构建忘带 VITE_BASE_PATH 的兜底）", () => {
  const fakeWindow = {
    __FNOS_GATEWAY__: true,
    location: { pathname: "/app/techfunway-rental/bills/12" },
  };
  assert.equal(onFnOSGatewayOrigin(fakeWindow), true);
  assert.equal(resolveAppBase({ global: fakeWindow }), "/app/techfunway-rental/");
  assert.equal(appHref("/export/1", { global: fakeWindow }), "/app/techfunway-rental/export/1");
});

test("标志为 false 或非网关路径时不算前缀；显式 base 优先级最高", () => {
  const direct = { __FNOS_GATEWAY__: false, location: { pathname: "/bills" } };
  assert.equal(onFnOSGatewayOrigin(direct), false);
  assert.equal(resolveAppBase({ global: direct }), "/");
  const odd = { __FNOS_GATEWAY__: true, location: { pathname: "/photos/a.jpg" } };
  assert.equal(resolveAppBase({ global: odd }), "/");
  assert.equal(
    resolveAppBase({ base: GATEWAY_BASE, global: { __APPFORGE_BASE_URL__: "/app/zzz/", __FNOS_GATEWAY__: true, location: { pathname: "/app/p/x" } } }),
    GATEWAY_BASE,
  );
  // 第二来源：运行时注入的 base。
  assert.equal(resolveAppBase({ global: { __APPFORGE_BASE_URL__: "/app/injected" } }), "/app/injected/");
});

test("空路径还原 base 本身，不丢尾斜杠", () => {
  assert.equal(appHref("", { base: GATEWAY_BASE }), GATEWAY_BASE);
  assert.equal(appHref("/", { base: GATEWAY_BASE }), GATEWAY_BASE);
});

test("openAppPage 如实回报成败：拿到窗口对象才算成功", () => {
  const opened = [];
  const okWindow = { window: { open: (url, target, features) => { opened.push([url, target, features]); return {} } } };
  assert.equal(openAppPage("/print/1", { base: GATEWAY_BASE, global: okWindow }), true);
  assert.deepEqual(opened, [["/app/techfunway-contract/print/1", "_blank", undefined]]);
  assert.equal(openAppPage("/print/1", { base: GATEWAY_BASE, target: "_self", global: okWindow }), true);
  // WebView / 内置浏览器拦截：返回 null 或抛错都算失败，调用方要退回同标签跳转。
  assert.equal(openAppPage("/p", { base: GATEWAY_BASE, global: { window: { open: () => null } } }), false);
  assert.equal(openAppPage("/p", { base: GATEWAY_BASE, global: { window: { open: () => { throw new Error("blocked") } } } }), false);
});

test("assignAppPage 走 location.assign 并返回拼好的地址", () => {
  const calls = [];
  const url = assignAppPage("/print/1", { base: GATEWAY_BASE, global: { location: { assign: (v) => calls.push(v) } } });
  assert.equal(url, "/app/techfunway-contract/print/1");
  assert.deepEqual(calls, [url]);
  // 没有 location（Node / 单测环境）不抛错。
  assert.equal(assignAppPage("/print/1", { base: GATEWAY_BASE, global: {} }), "/app/techfunway-contract/print/1");
});

test("isExternalHref 判定口径", () => {
  assert.equal(isExternalHref("https://a.com"), true);
  assert.equal(isExternalHref("//a.com"), true);
  assert.equal(isExternalHref("HTTP://A.COM"), true);
  assert.equal(isExternalHref("javascript:alert(1)"), true);
  assert.equal(isExternalHref("/app/p/x"), false);
  assert.equal(isExternalHref("#x"), false);
  assert.equal(isExternalHref(""), false);
});
