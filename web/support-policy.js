/**
 * Fungo 前端纯策略：支持作者提示频次与按目标版本关闭的提醒。
 * 不依赖 Vue/Pinia/DOM，可在浏览器、Node 或单元测试中复用。
 */

const memoryStorage = () => {
  const values = new Map();
  return {
    getItem: (key) => (values.has(key) ? values.get(key) : null),
    setItem: (key, value) => values.set(key, String(value)),
    removeItem: (key) => values.delete(key),
  };
};

const defaultStorage = () => {
  try {
    if (globalThis.localStorage) return globalThis.localStorage;
  } catch (_) {
    // 隐私模式或禁用存储时退回内存实现。
  }
  return memoryStorage();
};

const normalizeVersion = (version) => String(version ?? "").trim();

const createNamespacedStorage = (appID, storage) => {
  const prefix = "fungo:" + String(appID) + ":";
  const target = storage || defaultStorage();
  return {
    get(key) {
      try { return target.getItem(prefix + key); } catch (_) { return null; }
    },
    set(key, value) {
      try { target.setItem(prefix + key, value); } catch (_) { /* 存储失败不阻断业务 */ }
    },
    remove(key) {
      try { target.removeItem(prefix + key); } catch (_) { /* 同上 */ }
    },
  };
};

const assertAppID = (appID) => {
  if (!String(appID ?? "").trim()) throw new Error("appID 不能为空");
};

/**
 * 支持作者提示策略。
 * 永久“已支持”与“当前版本已提示”是两个独立状态：
 * - 关闭、暂不支持、手动打开只记当前版本；
 * - 只有 markSupported 写永久标记；
 * - 2026-12-26 全应用统一：界面只保留横幅/按钮手动入口，不再自动弹窗；
 *   shouldAutoPrompt 仅保留给旧测试与兼容查询，界面层不得再调用它弹窗。
 */
export const createSupportPromptPolicy = ({ appID, storage, legacy } = {}) => {
  assertAppID(appID);
  const store = createNamespacedStorage(appID, storage);
  const supportedKey = "support:permanent";
  const seenKey = "support:prompt-seen";

  // 旧 supported_version 代表已支持；旧 dismissed/seen 不代表已支持。
  if (!store.get(supportedKey) && normalizeVersion(legacy?.supportedVersion)) {
    store.set(supportedKey, "1");
  }

  const isSupported = () => store.get(supportedKey) === "1";
  const markVersionSeen = (version) => {
    const normalized = normalizeVersion(version);
    if (normalized) store.set(seenKey, normalized);
  };

  return {
    isSupported,
    shouldAutoPrompt(version) {
      const normalized = normalizeVersion(version);
      return !!normalized && !isSupported() && store.get(seenKey) !== normalized;
    },
    markAutoShown: markVersionSeen,
    dismiss: markVersionSeen,
    markManualShown: markVersionSeen,
    markSupported() {
      store.set(supportedKey, "1");
    },
    snapshot() {
      return { supported: isSupported(), seenVersion: store.get(seenKey) };
    },
    reset() {
      store.remove(supportedKey);
      store.remove(seenKey);
    },
  };
};

/**
 * 按“目标版本”关闭提醒，例如升级横幅关闭 v1 后，v1 不再出现，v2 会出现。
 */
export const createVersionedDismissal = ({ appID, channel = "update", storage } = {}) => {
  assertAppID(appID);
  const store = createNamespacedStorage(appID, storage);
  const key = "dismiss:" + String(channel);
  return {
    shouldShow(version) {
      const normalized = normalizeVersion(version);
      return !!normalized && store.get(key) !== normalized;
    },
    dismiss(version) {
      const normalized = normalizeVersion(version);
      if (normalized) store.set(key, normalized);
    },
    snapshot() {
      return { dismissedVersion: store.get(key) };
    },
    reset() {
      store.remove(key);
    },
  };
};
