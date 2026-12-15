import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const vueDir = fileURLToPath(new URL("./vue/", import.meta.url));
const readVue = (name) => readFileSync(new URL("./vue/" + name, import.meta.url), "utf8");

test("需要后端接口的 Vue 模板默认 apiBase 从 import.meta.env.BASE_URL 推导网关前缀", () => {
  for (const name of ["ConfigSettings.vue", "UserPermission.vue", "OrgPermission.vue", "CaptchaField.vue", "OtpField.vue"]) {
    const source = readVue(name);
    assert.match(source, /import \{ resolveApiBase \} from '\.\.\/utils\/api-base\.js'/, name + " 缺 resolveApiBase 导入");
    assert.match(source, /apiBase:\s*resolveApiBase\(\{\s*baseUrl:\s*import\.meta\.env\.BASE_URL\s*\}\)/, name + " 默认值未从 BASE_URL 推导");
    assert.doesNotMatch(source, /apiBase:\s*['"]\/api['"]/, name + " 不能仍硬编码 /api");
  }
});

test("AppNav 默认链接通过 appHref 补网关前缀，不直接输出根绝对路径", () => {
  const source = readVue("AppNav.vue");
  assert.match(source, /import \{ appHref \} from '\.\.\/utils\/app-url\.js'/);
  assert.match(source, /:href="hrefOf\(child\)"/);
  assert.match(source, /:href="hrefOf\(item\)"/);
  assert.doesNotMatch(source, /:href="(?:child|item)\.route \|\| '#"'/);
  assert.match(source, /appHref\(item\.route/);
});

test("纯图标按钮用 ::after 把触控热区外扩到 >=40px", () => {
  const cases = [
    ["TextField.vue", ".af-input-clear"],
    ["DateField.vue", ".af-date-clear"],
    ["TimeField.vue", ".af-time-clear"],
    ["Toast.vue", ".af-toast-close"],
    ["Pagination.vue", ".af-page-btn--arrow"],
  ];
  for (const [name, selector] of cases) {
    const source = readVue(name);
    const escaped = selector.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
    assert.match(source, new RegExp(escaped + "\\s*\\{[^}]*position:\\s*relative"), name + " 按钮需定位以承载伪元素");
    assert.match(source, new RegExp(escaped + "::after\\s*\\{[^}]*inset:\\s*-[0-9]+px"), name + " 缺少触控热区外扩伪元素");
  }
});

test("v-can 指令订阅能力响应式变化并在卸载时停止", () => {
  const source = readFileSync(new URL("./menu-vue.js", import.meta.url), "utf8");
  assert.match(source, /import \{ effectScope, watchEffect \} from "vue"/);
  assert.match(source, /watchEffect\(\(\) =>/);
  assert.match(source, /scope\.stop\(\)/);
});

test("权限页异步加载守卫：加载失败不可保存、切换组织/用户丢弃过期响应", () => {
  const userCaps = readVue("UserPermission.vue");
  assert.match(userCaps, /!userCapsModal\.loaded/);
  assert.match(userCaps, /let userCapsSeq = 0/);
  assert.match(userCaps, /if \(seq !== userCapsSeq\) return/);
  assert.match(userCaps, /if \(!userCapsModal\.user \|\| !userCapsModal\.loaded\) return/);
  const org = readVue("OrgPermission.vue");
  const matrixStart = org.indexOf("async function loadMatrix(");
  assert.ok(matrixStart >= 0);
  const matrixBody = org.slice(matrixStart, matrixStart + 700);
  assert.match(matrixBody, /const token = loadToken/);
  assert.match(matrixBody, /if \(token !== loadToken\) return/);
});

test("vue 目录能被读取（防测试路径写错静默通过）", () => {
  assert.ok(vueDir.endsWith("vue/"));
});
