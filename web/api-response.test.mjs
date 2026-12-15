import test from "node:test";
import assert from "node:assert/strict";
import {
  ACTION,
  BUSINESS_CODE_ACTION,
  BUSINESS_CODE_TEXT,
  HTTP_STATUS_TEXT,
  describeForLog,
  resolveApiResponse,
  unwrapFetchResponse,
} from "./api-response.js";

const json = (status, payload, contentType = "application/json") =>
  resolveApiResponse({ status, bodyText: JSON.stringify(payload), contentType });

test("200 + code 0 算成功，取 data 且不提示", () => {
  const result = json(200, { code: 0, message: "success", data: { id: 7 } });
  assert.deepEqual(result, {
    ok: true, code: 0, message: "", data: { id: 7 },
    action: ACTION.NONE, status: 200, detail: "",
  });
});

test("code 0 但 data 缺省时归一成 null", () => {
  const result = json(200, { code: 0 });
  assert.equal(result.ok, true);
  assert.equal(result.data, null);
});

test("非 2xx 必须判失败，不能因为能解析 JSON 就当成功", () => {
  const result = json(400, { code: 400, message: "房东还未配置 AI 识别服务，请手动填写各项信息" });
  assert.equal(result.ok, false);
  assert.equal(result.action, ACTION.TOAST);
  // 服务端说清楚的原因必须透出，不许吞成「网络异常」。
  assert.match(result.message, /AI 识别服务/);
});

test("HTTP 200 但正文是 HTML（SPA 回落）判失败并提示刷新", () => {
  const result = resolveApiResponse({
    status: 200,
    contentType: "text/html; charset=utf-8",
    bodyText: "<!DOCTYPE html><html><head><title>文档阁</title></head><body><div id=app></div></body></html>",
  });
  assert.equal(result.ok, false);
  assert.equal(result.code, null);
  assert.equal(result.action, ACTION.TOAST);
  assert.match(result.message, /页面而不是数据/);
  // 原文只进 detail，不进 message。
  assert.doesNotMatch(result.message, /html/i);
});

test("没有 Content-Type 也能按正文首行认出 HTML", () => {
  const result = resolveApiResponse({ status: 200, bodyText: "  <html><body>x</body></html>" });
  assert.equal(result.ok, false);
  assert.match(result.message, /页面而不是数据/);
});

test("网关 200 纯文本 invalid token 归成登录态问题", () => {
  const result = resolveApiResponse({ status: 200, contentType: "text/plain", bodyText: "invalid token" });
  assert.equal(result.ok, false);
  assert.equal(result.action, ACTION.LOGIN);
  assert.match(result.message, /飞牛/);
});

test("正文非法 JSON 时按状态码兜底，不抛异常", () => {
  const broken = resolveApiResponse({ status: 200, bodyText: "{code:0," });
  assert.equal(broken.ok, false);
  assert.match(broken.message, /无法识别/);
  const notFoundHtml = resolveApiResponse({ status: 502, bodyText: "Bad Gateway" });
  assert.equal(notFoundHtml.ok, false);
  assert.equal(notFoundHtml.message, HTTP_STATUS_TEXT[502]);
});

test("code != 0 优先取服务端 message", () => {
  const result = json(200, { code: 1002, message: "用户名或密码不正确" });
  assert.equal(result.code, 1002);
  assert.equal(result.message, "用户名或密码不正确");
  assert.equal(result.action, ACTION.TOAST);
});

test("code != 0 且 message 缺失时用业务码中文映射", () => {
  for (const code of Object.keys(BUSINESS_CODE_TEXT)) {
    const result = json(400, { code: Number(code) });
    assert.equal(result.message, BUSINESS_CODE_TEXT[code], "码 " + code);
  }
});

test("1004 模块停用是静默动作，不打扰用户", () => {
  const result = json(404, { code: 1004 });
  assert.equal(result.code, 1004);
  assert.equal(result.action, ACTION.SILENT);
  assert.equal(BUSINESS_CODE_ACTION[1004], ACTION.SILENT);
});

test("401 一律跳登录，即使 401 出现在 code 里", () => {
  assert.equal(json(401, { code: 401 }).action, ACTION.LOGIN);
  assert.equal(json(200, { code: 401 }).action, ACTION.LOGIN);
  // 底座偶尔会以 200 + code 401 回未登录（旧中间件），同样要按登录态处理。
  assert.equal(json(200, { code: 401 }).message, HTTP_STATUS_TEXT[401]);
  assert.equal(json(401, { code: 401, message: "未登录" }).message, "未登录");
});

test("403 只提示不跳登录，404 提示", () => {
  assert.equal(json(403, { code: 403 }).action, ACTION.TOAST);
  assert.equal(json(403, { code: 403 }).message, HTTP_STATUS_TEXT[403]);
  assert.equal(json(404, { code: 404 }).message, HTTP_STATUS_TEXT[404]);
});

test("未登记的业务码（应用从 2001 起）不猜含义，只透出自己的文案", () => {
  const result = json(400, { code: 2001, message: "你已经提交过了，请等待房东审核" });
  assert.equal(result.code, 2001);
  assert.match(result.message, /已经提交过/);
  assert.equal(result.action, ACTION.TOAST);
  const bare = json(400, { code: 2001 });
  assert.equal(bare.message, HTTP_STATUS_TEXT[400]);
});

test("后端原始错误不许进 message，只进 detail", () => {
  const stack = json(500, { code: 500, message: "runtime error: invalid memory address\n\t/app/server/main.go:88 +0x1c" });
  assert.equal(stack.message, HTTP_STATUS_TEXT[500]);
  assert.doesNotMatch(stack.message, /main\.go/);
  assert.match(stack.detail, /main\.go/);

  const sql = json(400, { code: 400, message: "SQLITE_ERROR: no such table: rental_bills" });
  assert.equal(sql.message, HTTP_STATUS_TEXT[400]);
  assert.doesNotMatch(sql.message, /no such table/);

  const english = json(400, { code: 400, message: "json: cannot unmarshal object into Go value of type []string" });
  assert.equal(english.message, HTTP_STATUS_TEXT[400]);

  const log = describeForLog(stack);
  assert.match(log, /HTTP 500/);
  assert.match(log, /main\.go/);
});

test("过长的服务端文案也不透出（当成原始错误）", () => {
  const long = json(400, { code: 400, message: "错".repeat(200) });
  assert.equal(long.message, HTTP_STATUS_TEXT[400]);
});

test("status 0（fetch 抛错、离线）给网络文案", () => {
  const result = resolveApiResponse({ status: 0, bodyText: "" });
  assert.equal(result.ok, false);
  assert.match(result.message, /网络不可用/);
});

test("204 空正文按状态码处理：2xx 空正文不是成功数据，但也不许当 HTML", () => {
  const result = resolveApiResponse({ status: 204, bodyText: "" });
  assert.equal(result.ok, false);
  assert.equal(result.action, ACTION.TOAST);
});

test("裸数组正文没有信封，按状态码判失败而不是崩溃", () => {
  const result = resolveApiResponse({ status: 200, bodyText: "[1,2,3]" });
  assert.equal(result.ok, false);
  assert.equal(result.code, null);
});

test("unwrapFetchResponse 从 Response 上读 status / content-type / 正文", async () => {
  const ok = new Response(JSON.stringify({ code: 0, data: "x" }), { status: 200, headers: { "content-type": "application/json" } });
  assert.equal((await unwrapFetchResponse(ok)).data, "x");

  const fallback = new Response("<!doctype html><html><body>hi</body></html>", { status: 200, headers: { "content-type": "text/html" } });
  const resolved = await unwrapFetchResponse(fallback);
  assert.equal(resolved.ok, false);
  assert.match(resolved.message, /页面而不是数据/);
});

test("code 为 null / 空串 / 布尔时不能按 Number 当成功码 0", () => {
  for (const code of [null, "", false]) {
    const result = json(200, { code, message: "服务端异常" });
    assert.equal(result.ok, false, "code=" + JSON.stringify(code));
    assert.notEqual(result.code, 0);
  }
  // 缺 code 的裸对象也不是成功
  assert.equal(json(200, { data: { id: 1 } }).ok, false);
  // 合法数字与纯数字字符串仍然可用
  assert.equal(json(200, { code: 0, data: 1 }).ok, true);
  assert.equal(json(200, { code: "0", data: 1 }).ok, true);
});

test("合法 JSON 数据里包含 <html> 片段时仍判成功，不按 HTML 回落处理", () => {
  const result = json(200, { code: 0, data: { snippet: "<html><body>hi</body></html>" } });
  assert.equal(result.ok, true);
  assert.deepEqual(result.data, { snippet: "<html><body>hi</body></html>" });
  // 前面带 HTML 注释的页面仍能识别
  const commented = resolveApiResponse({ status: 200, bodyText: "<!-- guard --><html><body>x</body></html>" });
  assert.equal(commented.ok, false);
  assert.match(commented.message, /页面而不是数据/);
});
