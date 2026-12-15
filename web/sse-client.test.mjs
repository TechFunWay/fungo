import test from "node:test";
import assert from "node:assert/strict";
import { parseSSEStream, connectSSE, isConsumerError } from "./sse-client.js";

const streamOf = (chunks) => new ReadableStream({
  start(controller) {
    for (const chunk of chunks) controller.enqueue(typeof chunk === "string" ? new TextEncoder().encode(chunk) : chunk);
    controller.close();
  },
});

test("SSE 解析任意拆包、中文、CRLF、多行 data 与元数据", async () => {
  const bytes = new TextEncoder().encode(": comment\r\nevent: message\r\nid: 7\r\nretry: 1000\r\ndata: 第一行\r\ndata: 第二行\r\n\r\ndata: {\"ok\":true}\n\n");
  const chunks = [];
  for (let i = 0; i < bytes.length; i += 3) chunks.push(bytes.slice(i, i + 3));
  const events = [];
  await parseSSEStream(streamOf(chunks), (event) => events.push(event));
  assert.deepEqual(events, [
    { event: "message", data: "第一行\n第二行", id: "7", retry: 1000 },
    { event: "message", data: "{\"ok\":true}", id: undefined, retry: undefined },
  ]);
});

test("并发 SSE 流使用独立 UTF-8 解码器", async () => {
  const firstBytes = new TextEncoder().encode("data: 中文事件\n\n");
  const a = new ReadableStream({ start(controller) { controller.enqueue(firstBytes.slice(0, 7)); controller.close(); } });
  const b = new ReadableStream({ start(controller) { controller.enqueue(new TextEncoder().encode("data: B事件\n\n")); controller.close(); } });
  const eventsA = [];
  const eventsB = [];
  await Promise.all([
    parseSSEStream(a, (event) => eventsA.push(event)),
    parseSSEStream(b, (event) => eventsB.push(event)),
  ]);
  assert.deepEqual(eventsB, [{ event: "message", data: "B事件", id: undefined, retry: undefined }]);
});

test("SSE 空帧与注释不产生事件", async () => {
  const events = [];
  await parseSSEStream(streamOf([": heartbeat\n\n\n"]), (event) => events.push(event));
  assert.deepEqual(events, []);
});

test("SSE 解析可取消", async () => {
  const controller = new AbortController();
  const stream = new ReadableStream({ start(c) { c.enqueue(new TextEncoder().encode("data: x\n\n")); } });
  const pending = parseSSEStream(stream, () => {}, { signal: controller.signal });
  controller.abort();
  await assert.rejects(pending, /abort/i);
});

test("SSE 401 不重试", async () => {
  let calls = 0;
  const states = [];
  const stop = connectSSE({
    url: "http://example.invalid/events",
    fetchImpl: async () => { calls += 1; return new Response("", { status: 401 }); },
    onState: (state) => states.push(state),
    retry: { initialDelay: 1 },
  });
  await new Promise((resolve) => setTimeout(resolve, 20));
  stop();
  assert.equal(calls, 1);
  assert.deepEqual(states, ["connecting", "closed"]);
});

test("SSE 200 后立即断流也受重试上限约束", async () => {
  let calls = 0;
  const states = [];
  const stop = connectSSE({
    url: "http://example.invalid/events",
    fetchImpl: async () => {
      calls += 1;
      return new Response(new ReadableStream({ start(controller) { controller.close(); } }), { status: 200 });
    },
    onState: (state) => states.push(state),
    retry: { maxRetries: 2, initialDelay: 1, maxDelay: 1, resetAfter: 30000 },
  });
  await new Promise((resolve) => setTimeout(resolve, 40));
  stop();
  assert.equal(calls, 3);
  assert.equal(states.filter((state) => state === "retrying").length, 2);
  assert.equal(states.at(-1), "closed");
});

test("SSE 网络错误有限重试", async () => {
  let calls = 0;
  const states = [];
  const stop = connectSSE({
    url: "http://example.invalid/events",
    fetchImpl: async () => { calls += 1; throw new Error("offline"); },
    onState: (state) => states.push(state),
    retry: { maxRetries: 2, initialDelay: 1 },
  });
  await new Promise((resolve) => setTimeout(resolve, 30));
  stop();
  assert.equal(calls, 3);
  assert.equal(states.filter((state) => state === "retrying").length, 2);
  assert.equal(states.at(-1), "closed");
});

test("onEvent 回调抛错按消费端错误处理：不重连、不重放事件，并取消底层流", async () => {
  let calls = 0;
  let canceled = false;
  const states = [];
  const stop = connectSSE({
    url: "http://example.invalid/events",
    fetchImpl: async () => {
      calls += 1;
      return new Response(new ReadableStream({
        start(controller) { controller.enqueue(new TextEncoder().encode("data: x\n\n")); },
        cancel() { canceled = true; },
      }), { status: 200 });
    },
    onEvent: () => { throw new Error("boom"); },
    onState: (state) => states.push(state),
    retry: { maxRetries: 3, initialDelay: 1 },
  });
  await new Promise((resolve) => setTimeout(resolve, 30));
  stop();
  assert.equal(calls, 1, "回调异常不应触发重连");
  assert.equal(canceled, true, "出错时应取消 response.body 流");
  assert.deepEqual(states, ["connecting", "open", "closed"]);
});

test("parseSSEStream 透传 onEvent 错误并标记为消费端错误", async () => {
  const error = new Error("consumer fail");
  const pending = parseSSEStream(streamOf(["data: 1\n\n"]), () => { throw error; });
  await assert.rejects(pending, (caught) => {
    assert.equal(caught, error);
    assert.equal(isConsumerError(caught), true);
    return true;
  });
  assert.equal(isConsumerError(new Error("network")), false);
});
