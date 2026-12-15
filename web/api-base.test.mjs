import test from "node:test";
import assert from "node:assert/strict";
import { resolveApiBase } from "./api-base.js";

test("直连部署默认 /api，构建 base 带网关前缀时补 /app/<包名>", () => {
  assert.equal(resolveApiBase({}), "/api");
  assert.equal(resolveApiBase({ baseUrl: "/" }), "/api");
  assert.equal(resolveApiBase({ baseUrl: "/app/techfunway-rental/" }), "/app/techfunway-rental/api");
  assert.equal(resolveApiBase({ baseUrl: "app/techfunway-rental" }), "/app/techfunway-rental/api");
  assert.equal(resolveApiBase({ baseUrl: "/assets/" }), "/api");
});

test("构建忘带 base 时按 __FNOS_GATEWAY__ 与 location.pathname 兜底", () => {
  const gateway = {
    __FNOS_GATEWAY__: true,
    location: { pathname: "/app/techfunway-rental/bills/12" },
  };
  assert.equal(resolveApiBase({ baseUrl: "/", global: gateway }), "/app/techfunway-rental/api");
  assert.equal(resolveApiBase({ baseUrl: "/app/techfunway-other/", global: gateway }), "/app/techfunway-other/api");
  assert.equal(resolveApiBase({ global: { __FNOS_GATEWAY__: true, location: { pathname: "/photos/a.jpg" } } }), "/api");
  assert.equal(resolveApiBase({ global: { __FNOS_GATEWAY__: false, location: { pathname: "/app/techfunway-rental/x" } } }), "/api");
});
