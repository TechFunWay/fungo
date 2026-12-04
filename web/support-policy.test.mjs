import test from "node:test";
import assert from "node:assert/strict";
import { createSupportPromptPolicy, createVersionedDismissal } from "./support-policy.js";

const makeStorage = () => {
  const values = new Map();
  return {
    getItem: (key) => (values.has(key) ? values.get(key) : null),
    setItem: (key, value) => values.set(key, String(value)),
    removeItem: (key) => values.delete(key),
  };
};

test("支持提示：同版本一次，升级后再提示", () => {
  const policy = createSupportPromptPolicy({ appID: "demo", storage: makeStorage() });
  assert.equal(policy.shouldAutoPrompt("v1.0.0"), true);
  policy.markAutoShown("v1.0.0");
  assert.equal(policy.shouldAutoPrompt("v1.0.0"), false);
  assert.equal(policy.shouldAutoPrompt("v1.1.0"), true);
});

test("关闭、暂不支持、手动打开都不会永久抑制", () => {
  for (const action of ["dismiss", "markManualShown"]) {
    const policy = createSupportPromptPolicy({ appID: "demo", storage: makeStorage() });
    policy[action]("v1.0.0");
    assert.equal(policy.shouldAutoPrompt("v1.0.0"), false);
    assert.equal(policy.shouldAutoPrompt("v1.1.0"), true);
    assert.equal(policy.isSupported(), false);
  }
});

test("只有已支持写永久标记", () => {
  const policy = createSupportPromptPolicy({ appID: "demo", storage: makeStorage() });
  policy.markSupported();
  assert.equal(policy.isSupported(), true);
  assert.equal(policy.shouldAutoPrompt("v2.0.0"), false);
});

test("旧 supported_version 迁移为永久支持，旧 dismissed 不迁移", () => {
  const supported = createSupportPromptPolicy({
    appID: "demo", storage: makeStorage(), legacy: { supportedVersion: "v0.9.0" },
  });
  assert.equal(supported.isSupported(), true);

  const dismissed = createSupportPromptPolicy({
    appID: "demo", storage: makeStorage(), legacy: { dismissedVersion: "v0.9.0" },
  });
  assert.equal(dismissed.isSupported(), false);
  assert.equal(dismissed.shouldAutoPrompt("v1.0.0"), true);
});

test("空版本不提示，存储异常不阻断", () => {
  const broken = { getItem() { throw new Error("blocked"); }, setItem() { throw new Error("blocked"); }, removeItem() { throw new Error("blocked"); } };
  const policy = createSupportPromptPolicy({ appID: "demo", storage: broken });
  assert.equal(policy.shouldAutoPrompt(""), false);
  assert.equal(policy.shouldAutoPrompt("v1.0.0"), true);
  policy.dismiss("v1.0.0");
  policy.markSupported();
  assert.equal(policy.isSupported(), false); // 写不进去时安全降级为不永久抑制
});

test("升级提醒按目标版本关闭", () => {
  const reminder = createVersionedDismissal({ appID: "demo", storage: makeStorage() });
  assert.equal(reminder.shouldShow("v1.0.0"), true);
  reminder.dismiss("v1.0.0");
  assert.equal(reminder.shouldShow("v1.0.0"), false);
  assert.equal(reminder.shouldShow("v2.0.0"), true);
});

test("同一 origin 下不同应用互不影响", () => {
  const storage = makeStorage();
  const a = createSupportPromptPolicy({ appID: "a", storage });
  const b = createSupportPromptPolicy({ appID: "b", storage });
  a.markSupported();
  assert.equal(a.isSupported(), true);
  assert.equal(b.isSupported(), false);
});

test("旧 dismissed/seen 裸键不被信任或删除", () => {
  const storage = makeStorage();
  const legacyBareKeys = {
    donate_dismissed_start: "run-1",
    donate_dismissed_version: "v1.0.0",
    donate_prompt_seen: "v1.0.0",
    donate_support_seen: "v1.0.0",
    "demo.donate_prompt_dismissed": "v1.0.0",
  };
  for (const [key, value] of Object.entries(legacyBareKeys)) storage.setItem(key, value);

  const policy = createSupportPromptPolicy({
    appID: "demo",
    storage,
    legacy: {
      dismissedStart: "run-1",
      dismissedVersion: "v1.0.0",
      promptSeen: "v1.0.0",
      supportSeen: "v1.0.0",
    },
  });

  assert.equal(policy.isSupported(), false);
  assert.equal(policy.shouldAutoPrompt("v1.0.0"), true);
  policy.markAutoShown("v1.0.0");
  assert.equal(storage.getItem("appforge:demo:support:prompt-seen"), "v1.0.0");
  for (const [key, value] of Object.entries(legacyBareKeys)) {
    assert.equal(storage.getItem(key), value);
  }
});

test("支持横幅可复用按版本关闭策略，升级后恢复但永久支持者不再自动弹", () => {
  const storage = makeStorage();
  const prompt = createSupportPromptPolicy({ appID: "demo", storage });
  const banner = createVersionedDismissal({ appID: "demo", channel: "support-banner", storage });

  prompt.markSupported();
  banner.dismiss("v1.0.0");
  assert.equal(prompt.shouldAutoPrompt("v2.0.0"), false);
  assert.equal(banner.shouldShow("v1.0.0"), false);
  assert.equal(banner.shouldShow("v2.0.0"), true);
});

test("空版本不提示也不写版本关闭标记", () => {
  const storage = makeStorage();
  const reminder = createVersionedDismissal({ appID: "demo", storage });
  assert.equal(reminder.shouldShow(""), false);
  reminder.dismiss("");
  assert.deepEqual(reminder.snapshot(), { dismissedVersion: null });
});
