import test from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdirSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { tmpdir } from "node:os";
import { SMALL_FONT_CLASSES } from '../web/control-sizes.js'
import {
  attrValues,
  collectFiles,
  fontPxOfToken,
  indexToLine,
  lineStarts,
  maskHtmlComments,
  maskScript,
  prepare,
  run,
  sizePxOfToken,
} from "./check-web-conventions.mjs";

/**
 * 门禁自测：每类命中都配一个反例（不该报的写法），断言的是「判定边界」而不只是「能报错」。
 * 夹具写成临时目录里的真实文件，走 run() 全流程，避免只测内部函数却漏了文件遍历与行号映射。
 */

const FIXTURE_ROOT = join(tmpdir(), "fungo-web-conventions-" + process.pid)

/** 把源码写成夹具文件，返回可直接喂给 run() 的 cwd 与相对路径。 */
function fixture(name, source) {
  const dir = join(FIXTURE_ROOT, "case-" + Math.random().toString(36).slice(2, 10))
  mkdirSync(dir, { recursive: true })
  if (source !== "") writeFileSync(join(dir, name), source)
  return { cwd: dir, target: name }
}

function hitsOf(name, source) {
  const context = fixture(name, source)
  return run([context.target], context.cwd).findings
}

function rulesOf(name, source) {
  return hitsOf(name, source).map((finding) => finding.rule).sort()
}

test("夹具目录收尾统一清理", (t) => {
  t.after(() => rmSync(FIXTURE_ROOT, { recursive: true, force: true }))
})

/* ---------------- 预处理：注释与字符串不算命中 ---------------- */

test("maskScript 抹掉注释与字符串但保留长度与行号", () => {
  const source = [
    "const a = 1 // alert(1)",
    "/* prompt(2)",
    "confirm(3) */",
    "const b = 2",
    "real();",
  ].join("\n")
  const masked = maskScript(source)
  assert.equal(masked.length, source.length)
  assert.doesNotMatch(masked, /alert\(1\)/)
  assert.doesNotMatch(masked, /prompt\(2\)/)
  assert.doesNotMatch(masked, /confirm\(3\)/)
  assert.match(masked, /real\(\);/)
  assert.deepEqual(lineStarts(masked), lineStarts(source))
})

test("maskHtmlComments 只抹注释，属性值保留", () => {
  const source = "<!-- alert(1) --><button @click=\"prompt(2)\">x</button>"
  const masked = maskHtmlComments(source)
  assert.doesNotMatch(masked, /alert\(1\)/)
  assert.match(masked, /prompt\(2\)/)
})

test("prepare 按文件类型分区且长度不变", () => {
  const vue = [
    "<template>",
    "  <input class=\"text-xs\" />",
    "</template>",
    "<script setup>",
    "// confirm(1)",
    "</script>",
  ].join("\n")
  const views = prepare(vue, ".vue")
  assert.equal(views.template.length, vue.length)
  assert.equal(views.script.length, vue.length)
  assert.match(views.template, /text-xs/)
  assert.doesNotMatch(views.script, /confirm\(1\)/)
})

test("attrValues 支持 class / :class / 单双引号与无引号", () => {
  assert.deepEqual(attrValues(" class=\"a b\"", "class"), ["a b"])
  assert.deepEqual(attrValues(" :class=\"tiny\"", "class"), ["tiny"])
  assert.deepEqual(attrValues(" class=a", "class"), ["a"])
  assert.deepEqual(attrValues(" className=\"x\"", "class"), [], "不能把 className 当成 class")
})

test("行号定位对得上原文", () => {
  const source = "a\nb\nalert(1)\nd"
  const starts = lineStarts(source)
  assert.equal(indexToLine(starts, source.indexOf("alert")), 3)
  assert.equal(indexToLine(starts, 0), 1)
  assert.equal(indexToLine(starts, source.length - 1), 4)
})/* ---------------- 规则 1：原生弹窗 ---------------- */

test("命中：裸调用与 window.* 全部报出，行号逐条对上", () => {
  const source = [
    "<script setup>",
    "alert(1)",
    "confirm(2)",
    "prompt(3)",
    "window.alert(4)",
    "globalThis.confirm(5)",
    "</script>",
  ].join("\n")
  const findings = hitsOf("DialogBad.vue", source)
  assert.equal(findings.length, 5)
  assert.deepEqual([...new Set(findings.map((finding) => finding.rule))], ["native-dialog"])
  assert.deepEqual(findings.map((finding) => finding.line), [2, 3, 4, 5, 6])
})

test("不该报：美化组件的成员方法与自身声明的同名函数", () => {
  const source = [
    "<script setup>",
    "const ok = await ui.confirm({ title: '删除？' })",
    "store.confirm(1)",
    "function confirm() {}",
    "export function confirm(a: string) { return a }",
    "obj.confirm(5)",
    "interface X { confirm(message: string): Promise<boolean> }",
    "const alert = (message: string) => message",
    "</script>",
  ].join("\n")
  assert.deepEqual(rulesOf("DialogGood.vue", source), [])
})

test("命中：调用写法矩阵（if / 赋值 / 回调 / 全局对象 / 实参内）全部要报", () => {
  const source = [
    "<script setup>",
    "if (confirm(1)) return",
    "const ok = confirm(2)",
    "setTimeout(() => alert(3), 1)",
    "window.confirm(4)",
    "doThing(prompt(5))",
    "</script>",
  ].join("\n")
  const findings = hitsOf("DialogCalls.vue", source)
  assert.equal(findings.length, 5)
  assert.deepEqual(findings.map((finding) => finding.line), [2, 3, 4, 5, 6])
})

test("不该报：注释里的反例文案", () => {
  const source = [
    "<script setup>",
    "// 不许用 alert(1) 与 confirm(2)",
    "toast('ok')",
    "</script>",
  ].join("\n")
  assert.deepEqual(rulesOf("DialogComment.vue", source), [])
})

test("命中：模板内联事件里的原生弹窗", () => {
  const source = "<template><button @click=\"alert(1)\">点</button></template>"
  const findings = hitsOf("InlineBad.vue", source)
  assert.deepEqual(findings.map((finding) => finding.rule), ["native-dialog"])
  assert.equal(findings[0].line, 1)
})

test("不该报：模板里的普通属性与文本不参与弹窗判定", () => {
  const source = "<template><div class=\"alert-box\" title=\"confirm\">提示</div></template>"
  assert.deepEqual(rulesOf("InlineGood.vue", source), [])
})

/* ---------------- 规则 2/3：form 与提交按钮 ---------------- */

test("命中：登录 form 只有 type=button 的登录按钮", () => {
  const source = [
    "<template>",
    "  <form @submit.prevent=\"onLogin\">",
    "    <input type=\"password\" />",
    "    <button type=\"button\" @click=\"onLogin\">登录</button>",
    "  </form>",
    "</template>",
  ].join("\n")
  const findings = hitsOf("FormBad.vue", source)
  assert.deepEqual(findings.map((finding) => finding.rule).sort(), ["form-no-submit", "submit-is-button"])
  assert.deepEqual(findings.map((finding) => finding.line), [2, 4])
})

test("不该报：正确的 form + type=submit，同表单其它按钮 type=button", () => {
  const source = [
    "<template>",
    "  <form @submit.prevent=\"onLogin\">",
    "    <input autocomplete=\"username\" />",
    "    <input type=\"password\" />",
    "    <button type=\"submit\">登录</button>",
    "    <button type=\"button\" @click=\"onFnos\">使用飞牛 NAS 登录</button>",
    "  </form>",
    "</template>",
  ].join("\n")
  assert.deepEqual(rulesOf("FormGood.vue", source), [])
})

test("不该报：button 没写 type（HTML 默认即 submit，回车照样有效）", () => {
  const source = [
    "<template>",
    "  <form @submit.prevent=\"onLogin\">",
    "    <input type=\"password\" />",
    "    <button>登录</button>",
    "  </form>",
    "</template>",
  ].join("\n")
  assert.deepEqual(rulesOf("FormImplicit.vue", source), [])
})

test("不该报：type 是动态绑定时不猜（判不出就不报）", () => {
  const source = [
    "<template>",
    "  <form @submit.prevent=\"onLogin\">",
    "    <input type=\"password\" />",
    "    <button :type=\"step === 1 ? 'submit' : 'button'\">下一步</button>",
    "  </form>",
    "</template>",
  ].join("\n")
  assert.deepEqual(rulesOf("FormDynamic.vue", source), [])
})

test("命中：同一 form 两个 type=submit，只报第二个", () => {
  const source = [
    "<template>",
    "  <form @submit.prevent=\"onLogin\">",
    "    <input type=\"password\" />",
    "    <button type=\"submit\">登录</button>",
    "    <button type=\"submit\">忘记密码</button>",
    "  </form>",
    "</template>",
  ].join("\n")
  const findings = hitsOf("FormTwoSubmit.vue", source)
  assert.deepEqual(findings.map((finding) => finding.rule), ["multiple-submit"])
  assert.equal(findings[0].line, 5)
})

test("不该报：分步表单两个 submit 分处 v-if / v-else（运行时只存在一个）", () => {
  const source = [
    "<template>",
    "  <form @submit.prevent=\"next\">",
    "    <template v-if=\"step === 1\"><input v-model=\"u\" /><button type=\"submit\">下一步</button></template>",
    "    <template v-else><input type=\"password\" /><button type=\"submit\">重置密码</button></template>",
    "  </form>",
    "</template>",
  ].join("\n")
  assert.deepEqual(rulesOf("FormStepSubmit.vue", source), [])
})

test("不该报：业务表单（无密码框、处理函数不像认证）不进 form 规则", () => {
  const source = [
    "<template>",
    "  <form @submit.prevent=\"filter\">",
    "    <input v-model=\"kw\" />",
    "    <button type=\"button\" @click=\"apply\">筛选</button>",
    "  </form>",
    "</template>",
  ].join("\n")
  assert.deepEqual(rulesOf("FormBusiness.vue", source), [])
})

test("不该报：唯一按钮文字不是提交动作时只报 form-no-submit", () => {
  const source = [
    "<template>",
    "  <form @submit.prevent=\"onLogin\">",
    "    <input type=\"password\" />",
    "    <button type=\"button\" @click=\"toggle\">显示密码</button>",
    "  </form>",
    "</template>",
  ].join("\n")
  assert.deepEqual(rulesOf("FormOnlyToggle.vue", source), ["form-no-submit"])
})
/* ---------------- 规则 4：输入框小字号 ---------------- */

test("fontPxOfToken 折算与变体豁免", () => {
  assert.equal(fontPxOfToken("text-xs"), 12)
  assert.equal(fontPxOfToken("text-sm"), 14)
  assert.equal(fontPxOfToken("text-[13px]"), 13)
  assert.equal(fontPxOfToken("text-[0.875rem]"), 14)
  assert.equal(fontPxOfToken("text-base"), 16, "16px 及以上要认出来，用于豁免判定")
  assert.equal(fontPxOfToken("sm:text-xs"), null, "桌面变体不算手机端命中")
  assert.equal(fontPxOfToken("focus:text-xs"), null)
  assert.equal(fontPxOfToken("placeholder:text-xs"), null)
  assert.equal(fontPxOfToken("bg-red-500"), null)
})

test("命中：input / textarea / select 上的小字号 class 与内联 style", () => {
  const source = [
    "<template>",
    "  <input class=\"input-field text-xs\" />",
    "  <textarea class=\"text-[13px]\"></textarea>",
    "  <select class=\"text-sm\"></select>",
    "  <input style=\"font-size: 13px\" />",
    "</template>",
  ].join("\n")
  const findings = hitsOf("TinyBad.vue", source)
  assert.equal(findings.length, 4)
  assert.deepEqual([...new Set(findings.map((finding) => finding.rule))], ["input-tiny-font"])
  assert.deepEqual(findings.map((finding) => finding.line), [2, 3, 4, 5])
  assert.match(findings[0].message, /12px/)
  assert.match(findings[0].message, /下限 16px/)
})

test("不该报：手机端基类 text-base、桌面才缩；小字号只在标签文字上", () => {
  const source = [
    "<template>",
    "  <input class=\"px-3 py-2 rounded-lg text-base sm:px-4 sm:text-sm\" />",
    "  <span class=\"text-xs\">用户名</span><input class=\"input-field\" />",
    "  <input class=\"text-base\" style=\"font-size: 16px\" />",
    "</template>",
  ].join("\n")
  assert.deepEqual(rulesOf("TinyGood.vue", source), [])
})

test("不该报：封装组件、type=hidden、hidden 元素、混写两档字号都放过", () => {
  const source = [
    "<template>",
    "  <AuthField class=\"text-xs\" />",
    "  <input type=\"hidden\" class=\"text-xs\" />",
    "  <input class=\"text-xs hidden\" />",
    "  <input class=\"text-xs text-base\" />",
    "</template>",
  ].join("\n")
  assert.deepEqual(rulesOf("TinyPass.vue", source), [])
})

test("命中：动态 class 绑定里的字面量小字号也算（动态不是豁免）", () => {
  const source = "<template><input :class=\"{ 'text-xs': ok, 'font-bold': true }\" /></template>"
  assert.deepEqual(rulesOf("TinyDynamic.vue", source), ["input-tiny-font"])
})

test("不该报：样式注释与样式规则里的字样不参与判定（本门禁不判 CSS）", () => {
  const source = [
    "<template><input class=\"plain-field\" /></template>",
    "<style scoped>",
    "/* 不许用 alert(1) 与 confirm(2) */",
    ".plain-field { font-size: 13px; }",
    "</style>",
  ].join("\n")
  assert.deepEqual(rulesOf("StyleMask.vue", source), [])
})

test("不该报：字号只写在 CSS 规则里（静态扫描不做级联，明确按漏报处理）", () => {
  const source = [
    "<template><input class=\"plain-field\" /></template>",
    "<style scoped>",
    ".plain-field { font-size: 13px; }",
    "</style>",
  ].join("\n")
  assert.deepEqual(rulesOf("TinyCss.vue", source), [])
})

test("防漂移：control-sizes 的小字号清单与门禁折算必须一致", () => {
  for (const token of SMALL_FONT_CLASSES) {
    const px = fontPxOfToken(token)
    assert.notEqual(px, null, token + " 应当被门禁认成字号类")
    assert.ok(px < 16, token + " 应当低于 16px，否则不该列进小字号清单")
  }
})

/* ---------------- 规则 5：纯图标按钮热区 ---------------- */

test("sizePxOfToken 折算尺寸类", () => {
  assert.equal(sizePxOfToken("size-10"), 40)
  assert.equal(sizePxOfToken("h-9"), 36)
  assert.equal(sizePxOfToken("min-h-11"), 44)
  assert.equal(sizePxOfToken("min-h-[2.75rem]"), 44)
  assert.equal(sizePxOfToken("size-[44px]"), 44)
  assert.equal(sizePxOfToken("size-full"), Number.POSITIVE_INFINITY)
  assert.equal(sizePxOfToken("sm:size-9"), null)
  assert.equal(sizePxOfToken("p-2"), null)
})

test("命中：只有图标且显式尺寸 36px", () => {
  const source = "<template><button class=\"w-9 h-9 flex items-center\"><svg viewBox=\"0 0 24 24\" /></button></template>"
  const findings = hitsOf("IconBad.vue", source)
  assert.deepEqual(findings.map((finding) => finding.rule), ["icon-touch"])
  assert.match(findings[0].message, /36px/)
  assert.match(findings[0].message, /40px/)
})

test("不该报：热区达标、无尺寸类、有文字、含插槽", () => {
  const source = [
    "<template>",
    "  <button class=\"size-10\"><AppIcon name=\"close\" /></button>",
    "  <button class=\"h-9 min-h-11\"><svg /></button>",
    "  <button class=\"min-h-[44px]\"><i class=\"icon-x\" /></button>",
    "  <button class=\"icon-btn rounded-full\"><svg /></button>",
    "  <button class=\"h-8 w-8\"><svg />保存</button>",
    "  <button class=\"h-8\"><slot /></button>",
    "</template>",
  ].join("\n")
  assert.deepEqual(rulesOf("IconGood.vue", source), [])
})

/* ---------------- 目录遍历与 CLI ---------------- */

test("collectFiles 跳过依赖与产物目录，只收源码后缀", () => {
  const context = fixture("root.vue", "<template><div /></template>")
  const root = context.cwd
  mkdirSync(join(root, "node_modules", "pkg"), { recursive: true })
  mkdirSync(join(root, "dist"), { recursive: true })
  mkdirSync(join(root, ".cache"), { recursive: true })
  mkdirSync(join(root, "src", "views"), { recursive: true })
  writeFileSync(join(root, "node_modules", "pkg", "a.vue"), "alert(1)")
  writeFileSync(join(root, "dist", "b.vue"), "alert(1)")
  writeFileSync(join(root, ".cache", "c.vue"), "alert(1)")
  writeFileSync(join(root, "src", "views", "D.vue"), "<template><div /></template>")
  writeFileSync(join(root, "src", "index.css"), ".a { color: red }")
  writeFileSync(join(root, "src", "logo.png"), "x")
  const files = collectFiles(root).map((file) => file.slice(root.length + 1)).sort()
  assert.deepEqual(files, ["root.vue", "src/index.css", "src/views/D.vue"])
})

test("CLI：命中 1、干净 0、--help 0、未知选项 2、默认目标 web/src", () => {
  const script = new URL("./check-web-conventions.mjs", import.meta.url).pathname
  const clean = fixture("Clean.vue", "<template><form @submit.prevent=\"onLogin\"><input type=\"password\" /><button type=\"submit\">登录</button></form></template>")
  const dirty = fixture("Dirty.vue", "<script setup>alert(1)</script>")
  const ok = spawnSync(process.execPath, [script, "Clean.vue"], { cwd: clean.cwd })
  assert.equal(ok.status, 0, ok.stdout.toString() + ok.stderr.toString())
  const bad = spawnSync(process.execPath, [script, "Dirty.vue"], { cwd: dirty.cwd })
  assert.equal(bad.status, 1)
  assert.match(bad.stdout.toString(), /Dirty\.vue:1  \[native-dialog\]/)
  const help = spawnSync(process.execPath, [script, "--help"], { cwd: clean.cwd })
  assert.equal(help.status, 0)
  assert.match(help.stdout.toString(), /用法：node scripts\/check-web-conventions\.mjs/)
  const unknown = spawnSync(process.execPath, [script, "--nope"], { cwd: clean.cwd })
  assert.equal(unknown.status, 2)
  const json = spawnSync(process.execPath, [script, "Dirty.vue", "--json"], { cwd: dirty.cwd })
  assert.equal(json.status, 1)
  const payload = JSON.parse(json.stdout.toString())
  assert.equal(payload.findings[0].rule, "native-dialog")
  const missing = spawnSync(process.execPath, [script, "没有这个目录"], { cwd: clean.cwd })
  assert.equal(missing.status, 2, "空目标说明门禁没跑起来，必须报失败而不是静默通过")
  assert.match(missing.stderr.toString(), /没有可扫描的前端源码/)
  const fallback = fixture("default.vue", "")
  mkdirSync(join(fallback.cwd, "web", "src"), { recursive: true })
  writeFileSync(join(fallback.cwd, "web", "src", "E.vue"), "<script setup>alert(1)</script>")
  const defaulted = spawnSync(process.execPath, [script], { cwd: fallback.cwd })
  assert.equal(defaulted.status, 1)
  assert.match(defaulted.stdout.toString(), /E\.vue/)
})

test("底座自带的 Vue 模板自身必须过门禁", () => {
  const here = new URL("../web/vue/", import.meta.url).pathname
  const result = run([here], process.cwd())
  assert.deepEqual(result.findings.map((finding) => finding.file + ":" + finding.line), [])
  assert.ok(result.files.length >= 6, "应扫到 6 个模板文件")
})

test("命中：可选链、方括号与 document.defaultView 原生弹窗", () => {
  const source = [
    "<script setup>",
    "window?.alert(1)",
    "globalThis?.[\"confirm\"](2)",
    "window[\"prompt\"](3)",
    "document.defaultView.alert(4)",
    "obj?.[\"confirm\"](5)",
    "</script>",
  ].join("\n")
  const findings = hitsOf("DialogChain.vue", source)
  assert.equal(findings.length, 4)
  assert.deepEqual(findings.map((finding) => finding.line), [2, 3, 4, 5])
})

test("命中：前一个 submit 自带 v-if 不豁免后一个常驻 submit；v-if/v-else 相邻按钮互斥放过", () => {
  const buggy = [
    "<template>",
    "  <form @submit.prevent=\"onLogin\">",
    "    <input type=\"password\" />",
    "    <button v-if=\"a\" type=\"submit\">登录</button>",
    "    <button type=\"submit\">注册</button>",
    "  </form>",
    "</template>",
  ].join("\n")
  const findings = hitsOf("FormVifPrev.vue", buggy)
  assert.deepEqual(findings.map((finding) => finding.rule), ["multiple-submit"])
  assert.equal(findings[0].line, 5)

  const exclusive = [
    "<template>",
    "  <form @submit.prevent=\"onLogin\">",
    "    <input type=\"password\" />",
    "    <button v-if=\"a\" type=\"submit\">登录</button>",
    "    <button v-else type=\"submit\">注册</button>",
    "  </form>",
    "</template>",
  ].join("\n")
  assert.deepEqual(rulesOf("FormVifElse.vue", exclusive), [])
})

test("CLI --json 空目标同样退出码 2，不能静默全绿", () => {
  const script = new URL("./check-web-conventions.mjs", import.meta.url).pathname
  const empty = fixture("only.png", "")
  const missing = spawnSync(process.execPath, [script, "--json", "不存在"], { cwd: empty.cwd })
  assert.equal(missing.status, 2)
  assert.match(missing.stderr.toString(), /没有可扫描的前端源码/)
  assert.equal(missing.stdout.toString().includes('"findings":[]'), false)
})
