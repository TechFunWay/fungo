/** Fungo 无框架 SSE 客户端：流解析 + 可取消的有限重连。 */

const abortError = () => new DOMException("The operation was aborted", "AbortError");

// 标记「消费端回调 onEvent 自己抛出的错误」：这不是网络中断，connectSSE 不能重连重放事件。
const CONSUMER_ERROR = Symbol("sse-consumer-error");
const markConsumerError = (error) => {
  if (error && (typeof error === "object" || typeof error === "function")) {
    try {
      error[CONSUMER_ERROR] = true;
      return error;
    } catch (_) {
      // 冻结对象等不可写场景退回包装。
    }
  }
  const wrapped = new Error(error === undefined ? "SSE onEvent failed" : String(error));
  wrapped[CONSUMER_ERROR] = true;
  wrapped.cause = error;
  return wrapped;
};

/** 判断错误是否来自 onEvent 消费回调（非网络/协议错误）。 */
export const isConsumerError = (error) => !!(error && error[CONSUMER_ERROR]);

const parseLine = (line, frame) => {
  if (line === "") {
    if (frame.data.length > 0) frame.frames.push({
      event: frame.event || "message",
      data: frame.data.join("\n"),
      id: frame.id,
      retry: frame.retry,
    });
    frame.data = [];
    frame.event = "";
    frame.id = undefined;
    frame.retry = undefined;
    return;
  }
  if (line.startsWith(":")) return;
  const colon = line.indexOf(":");
  const field = colon < 0 ? line : line.slice(0, colon);
  let value = colon < 0 ? "" : line.slice(colon + 1);
  if (value.startsWith(" ")) value = value.slice(1);
  switch (field) {
    case "data": frame.data.push(value); break;
    case "event": frame.event = value; break;
    case "id": if (!value.includes("\0")) frame.id = value; break;
    case "retry": if (/^\d+$/.test(value)) frame.retry = Number(value); break;
    default: break;
  }
};

/**
 * 解析 SSE ReadableStream。onEvent 收到 {event,data,id,retry}，data 为多行原文，
 * 由业务决定是否 JSON.parse。支持任意字节拆包、UTF-8 中文、CRLF/LF/CR、注释与取消。
 */
export const parseSSEStream = async (stream, onEvent, { signal } = {}) => {
  // 每条流必须独立解码，避免并发流的 UTF-8 半包序列互相污染。
  const decoder = new TextDecoder();
  const reader = stream.getReader();
  let buffer = "";
  let pendingCR = false;
  const frame = { data: [], event: "", id: undefined, retry: undefined, frames: [] };
  const consumeLine = async (line) => {
    const before = frame.frames.length;
    parseLine(line, frame);
    if (frame.frames.length > before) {
      const event = frame.frames.shift();
      try {
        await onEvent?.(event);
      } catch (error) {
        throw markConsumerError(error);
      }
    }
  };
  const consumeBuffer = async (final = false) => {
    while (buffer.length > 0) {
      const lf = buffer.indexOf("\n");
      const cr = buffer.indexOf("\r");
      let index = -1;
      let skip = 1;
      if (cr >= 0 && (lf < 0 || cr < lf)) {
        index = cr;
        if (cr + 1 < buffer.length) {
          if (buffer[cr + 1] === "\n") skip = 2;
        } else if (!final) {
          // CR 本身已经结束一行；先消费该行，下一块若以 LF 开头则跳过。
          const line = buffer.slice(0, cr);
          buffer = "";
          pendingCR = true;
          await consumeLine(line);
          return;
        }
      } else if (lf >= 0) {
        index = lf;
      }
      if (index < 0) break;
      const line = buffer.slice(0, index);
      buffer = buffer.slice(index + skip);
      await consumeLine(line);
    }
    if (final && buffer.length > 0) {
      await consumeLine(buffer);
      buffer = "";
    }
  };

  const onAbort = () => { reader.cancel(abortError()).catch(() => {}); };
  if (signal) {
    if (signal.aborted) { await reader.cancel(); throw abortError(); }
    signal.addEventListener("abort", onAbort, { once: true });
  }
  try {
    while (true) {
      const { value, done } = await reader.read();
      if (signal?.aborted) throw abortError();
      if (done) {
        buffer += decoder.decode();
        await consumeBuffer(true);
        break;
      }
      let text = decoder.decode(value, { stream: true });
      if (pendingCR) {
        // 上一块以 CR 结尾；若这块以 LF 开头，它们组成一个 CRLF。
        if (text.startsWith("\n")) text = text.slice(1);
        pendingCR = false;
      }
      buffer += text;
      await consumeBuffer(false);
    }
  } catch (error) {
    // 出错时取消底层流，避免连接继续占用；正常读完（done）不走这里。
    try { await reader.cancel(error); } catch (_) { /* 已取消/已关闭 */ }
    throw error;
  } finally {
    signal?.removeEventListener("abort", onAbort);
    try { reader.releaseLock(); } catch (_) { /* 已释放 */ }
  }
};

const buildURL = (url, query) => {
  if (!query) return url;
  const target = new URL(url, globalThis.location?.href);
  for (const [key, value] of Object.entries(query)) {
    if (value !== undefined && value !== null && value !== "") target.searchParams.set(key, String(value));
  }
  return target.toString();
};

const sleep = (milliseconds, signal) => new Promise((resolve, reject) => {
  if (signal?.aborted) return reject(abortError());
  const timer = setTimeout(() => { signal?.removeEventListener("abort", onAbort); resolve(); }, milliseconds);
  const onAbort = () => { clearTimeout(timer); reject(abortError()); };
  signal?.addEventListener("abort", onAbort, { once: true });
});

/**
 * 建立可取消的 SSE 连接。401/403 不重试；网络错误、5xx 与流中断按指数退避，
 * 默认最多重试 5 次。返回 stop 函数，调用后不会再次重连。
 */
export const connectSSE = ({
  url,
  headers,
  credentials,
  query,
  onEvent,
  onState,
  retry = {},
  fetchImpl = globalThis.fetch,
}) => {
  const maxRetries = retry.maxRetries ?? 5;
  const initialDelay = retry.initialDelay ?? 500;
  const maxDelay = retry.maxDelay ?? 30000;
  // 只有连接维持足够久才视为稳定并重置重试预算，防止 200 + 立即断流风暴。
  const resetAfter = retry.resetAfter ?? 30000;
  const controller = new AbortController();
  let stopped = false;
  let finished = false;
  let retries = 0;

  const run = async () => {
    while (!stopped) {
      let openedAt = 0;
      try {
        onState?.("connecting");
        const response = await fetchImpl(buildURL(url, query), {
          headers,
          credentials,
          signal: controller.signal,
        });
        if (!response.ok) {
          if (response.status === 401 || response.status === 403) {
            finished = true;
            try { await response.body?.cancel?.(); } catch (_) { /* ignore */ }
            onState?.("closed", new Error("HTTP " + response.status));
            return;
          }
          try { await response.body?.cancel?.(); } catch (_) { /* ignore */ }
          throw new Error("HTTP " + response.status);
        }
        openedAt = Date.now();
        onState?.("open");
        await parseSSEStream(response.body, onEvent, { signal: controller.signal });
        if (stopped) return;
        throw new Error("SSE stream ended");
      } catch (error) {
        if (stopped || controller.signal.aborted) return;
        if (isConsumerError(error)) {
          finished = true;
          onState?.("closed", error);
          return;
        }
        if (openedAt > 0 && Date.now() - openedAt >= resetAfter) retries = 0;
        if (retries >= maxRetries) {
          finished = true;
          onState?.("closed", error);
          return;
        }
        const delay = Math.min(maxDelay, initialDelay * 2 ** retries);
        retries += 1;
        onState?.("retrying", error, delay);
        try { await sleep(delay, controller.signal); } catch (_) { return; }
      }
    }
  };

  run();
  return () => {
    if (stopped || finished) return;
    stopped = true;
    finished = true;
    controller.abort();
    onState?.("closed");
  };
};
