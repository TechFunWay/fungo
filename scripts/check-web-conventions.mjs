#!/usr/bin/env node
/**
 * Fungo 家族前端硬约束门禁（纯 Node、零依赖）。
 *
 * 干什么：把一个应用的前端源码扫一遍，命中父仓库定下来的界面硬约束就逐条报出
 * 「文件:行号 + 规则 id」，退出码非 0。规范来源：
 * - 禁原生弹窗        .agents/memory/no-native-dialogs.md（任何场景无豁免）
 * - 登录回车提交      父仓库 AGENTS.md 第九节 + .agents/skills/mobile-ui（form + type="submit"）
 * - 输入框字号 >=16px mobile-ui 技能「不许缩的三样」
 * - 触控热区 >=40px   mobile-ui 技能「视觉可以小、热区不能小」
 * 阈值统一从 web/control-sizes.js 取，避免规范与门禁各写一份数字。
 *
 * 用法：
 *   node scripts/check-web-conventions.mjs [目录或文件...] [--json] [--help]
 * 不给参数默认扫 web/src。
 *
 * 判定哲学：**宁可漏报，不可误伤**。门禁误报一次，应用侧就会加豁免，规则整体失去公信力。
 * 每条规则只在证据齐全时报；判不出来的（动态 class 的运行时值、CSS 级联、封装组件内部）
 * 一律放行，具体边界写在每个 check 函数头上。
 */

"use strict"

import { readdirSync, readFileSync, statSync } from 'node:fs'
import { extname, basename, join, relative, resolve } from 'node:path'
/**
 * 阈值来自 web/control-sizes.js（与模板共用一份数字）。
 * 这里用动态 import 兜底：应用侧常把本脚本单独复制成一份，那时相对路径找不到 control-sizes，
 * 就用同一组内置常量继续跑（值必须与 control-sizes.js 保持一致，改那边记得改这里）。
 */
const FALLBACK_LIMITS = { MIN_INPUT_FONT_PX: 16, MIN_ICON_TOUCH_PX: 40 }
let LIMITS = FALLBACK_LIMITS
let classToPxFromLibrary = null
try {
  const sizes = await import('../web/control-sizes.js')
  LIMITS = {
    MIN_INPUT_FONT_PX: sizes.MIN_INPUT_FONT_PX ?? FALLBACK_LIMITS.MIN_INPUT_FONT_PX,
    MIN_ICON_TOUCH_PX: sizes.MIN_ICON_TOUCH_PX ?? FALLBACK_LIMITS.MIN_ICON_TOUCH_PX,
  }
  classToPxFromLibrary = sizes.classToPx ?? null
} catch {
  // 独立复制运行：用内置阈值，不算错误
}
const { MIN_INPUT_FONT_PX, MIN_ICON_TOUCH_PX } = LIMITS

/** 扫这些后缀；图片、字体、json、md 直接跳过。 */
export const SCANNED_EXTENSIONS = new Set([
  ".vue", ".js", ".mjs", ".cjs", ".ts", ".mts", ".jsx", ".tsx", ".css", ".scss", ".less", ".html",
])

/** 目录黑名单：构建产物与依赖目录里的问题不是源码问题。 */
export const SKIPPED_DIRECTORIES = new Set([
  "node_modules", "dist", "build", "out", "coverage", ".vite", ".nuxt", "vendor",
  "static", "public", "tmp", "release", "data", "logs", "bin", "obj",
])

/** 文件黑名单：门禁自己的脚本与测试夹具里必然出现反例文案，不能自打。 */
export const SKIPPED_BASENAMES = /(^|\.)(test|spec)\.mjs$|^check-web-conventions\.mjs$/

/** 规则清单：id -> 中文说明。报告里每条都带 id，便于应用侧统计与逐条审批豁免。 */
export const RULES = Object.freeze({
  "native-dialog": "禁止浏览器原生弹窗 alert() / confirm() / prompt()，改用 ConfirmDialog.vue / Toast.vue / Modal.vue",
  "form-no-submit": "登录注册 form 里没有可提交的 type=submit 按钮，光标在输入框按回车提交不了",
  "submit-is-button": "提交按钮写成 type=button，回车提交失效",
  "multiple-submit": "同一个 form 里有多个 type=submit，回车会命中非预期按钮",
  "input-tiny-font": "输入框用了小于 16px 的字号，iOS/WebView 聚焦会放大整页",
  "icon-touch": "纯图标按钮的显式尺寸小于 40px 等效热区（视觉可以小，热区不能小）",
})

/* ------------------------------------------------------------ 文本预处理 */

const CHAR_NEWLINE = 10
const CHAR_BACKSLASH = 92
const CHAR_SQUOTE = 39
const CHAR_DQUOTE = 34
const CHAR_BQUOTE = 96

/** 预计算每行起点，供行号二分查找。 */
export function lineStarts(text) {
  const starts = [0]
  for (let i = 0; i < text.length; i += 1) {
    if (text.charCodeAt(i) === CHAR_NEWLINE) starts.push(i + 1)
  }
  return starts
}

/** 偏移量 -> 1 起始行号。 */
export function indexToLine(starts, index) {
  let low = 0
  let high = starts.length - 1
  while (low < high) {
    const mid = (low + high + 1) >> 1
    if (starts[mid] <= index) low = mid
    else high = mid - 1
  }
  return low + 1
}

/** 把 [from,to) 变成等长空格（换行保留），保证屏蔽后行号与列位不漂。 */
function blank(text, from, to) {
  let out = ""
  for (let i = from; i < to && i < text.length; i += 1) {
    out += text.charCodeAt(i) === CHAR_NEWLINE ? "\n" : " "
  }
  return out
}

function blankOf(text) {
  return blank(text, 0, text.length)
}

function replaceRange(text, from, to, value) {
  return text.slice(0, from) + value + text.slice(to)
}

/**
 * 抹掉 JS/TS 区域内的行注释、块注释与字符串内容（长度不变）。
 * 目的：注释与字符串里的「alert( 不许用」这类反例文案不算命中。
 * 已知漏报（接受）：模板字符串 ${...} 里包着的真实调用会被一起屏蔽；
 * 正则字面量没专门识别，最坏是把一段代码当字符串屏蔽掉 —— 是漏报，不是误报。
 */
export function maskScript(text) {
  let out = ""
  let i = 0
  const n = text.length
  while (i < n) {
    const code = text.charCodeAt(i)
    const next = text[i + 1]
    if (text[i] === "/" && next === "/") {
      let end = text.indexOf("\n", i)
      if (end < 0) end = n
      out += blank(text, i, end)
      i = end
      continue
    }
    if (text[i] === "/" && next === "*") {
      const found = text.indexOf("*/", i + 2)
      const stop = found < 0 ? n : found + 2
      out += blank(text, i, stop)
      i = stop
      continue
    }
    if (code === CHAR_SQUOTE || code === CHAR_DQUOTE || code === CHAR_BQUOTE) {
      let end = i + 1
      while (end < n) {
        if (text.charCodeAt(end) === CHAR_BACKSLASH) { end += 2; continue }
        if (text.charCodeAt(end) === code) { end += 1; break }
        if (code !== CHAR_BQUOTE && text.charCodeAt(end) === CHAR_NEWLINE) break
        end += 1
      }
      const stop = Math.min(end, n)
      const raw = text.slice(i, stop)
      const closed = raw.length >= 2 && raw[raw.length - 1] === text[i]
      const inner = closed ? raw.slice(1, -1) : raw.slice(1)
      // 只保留 ["alert"] / ['confirm'] 这类属性名短字面量，供方括号原生弹窗检查识别；
      // 其余字符串（含 alert(1) 文案）照旧抹掉，避免字符串里的反例文案误报。
      if (inner === "alert" || inner === "confirm" || inner === "prompt") out += raw
      else out += blank(text, i, stop)
      i = stop
      continue
    }
    out += text[i]
    i += 1
  }
  return out
}

/** 抹掉 HTML 注释（模板区用；属性值保留，好扫到内联 @click="alert(1)"）。 */
export function maskHtmlComments(text) {
  let out = ""
  let i = 0
  const n = text.length
  while (i < n) {
    if (text.startsWith("<!--", i)) {
      const found = text.indexOf("-->", i + 4)
      const stop = found < 0 ? n : found + 3
      out += blank(text, i, stop)
      i = stop
      continue
    }
    out += text[i]
    i += 1
  }
  return out
}

/**
 * 按文件类型切出两份**与原文等长**的视图，行列可直接对回源文件：
 * - template：标记视图（HTML 注释已屏蔽），class / form / 按钮相关检查用它；
 * - script：脚本视图（注释与字符串已屏蔽），原生弹窗检查用它。
 * .vue 里两段各管各的：模板里的 // 不是注释（可能是 https://），脚本里才是。
 */
export function prepare(source, extension) {
  if (extension === ".vue" || extension === ".html") {
    let scriptView = blankOf(source)
    let templateView = maskHtmlComments(source)
    const scriptRe = /(<script\b[^>]*>)([\s\S]*?)(<\/script>)/gi
    let match = null
    while ((match = scriptRe.exec(source)) !== null) {
      const innerFrom = match.index + match[1].length
      const innerTo = innerFrom + match[2].length
      scriptView = replaceRange(scriptView, innerFrom, innerTo, maskScript(match[2]))
      // 标记视图里把脚本正文挖空：模板规则不该看到 script 里的字符串常量
      templateView = replaceRange(templateView, innerFrom, innerTo, blankOf(match[2]))
    }
    // 样式区两边都挖空：本门禁不判 CSS（级联判不准），但样式注释里出现 alert( 不算命中
    const styleRe = /(<style\b[^>]*>)([\s\S]*?)(<\/style>)/gi
    while ((match = styleRe.exec(source)) !== null) {
      const innerFrom = match.index + match[1].length
      const innerTo = innerFrom + match[2].length
      scriptView = replaceRange(scriptView, innerFrom, innerTo, blankOf(match[2]))
      templateView = replaceRange(templateView, innerFrom, innerTo, blankOf(match[2]))
    }
    return { template: templateView, script: scriptView }
  }
  if (extension === ".css" || extension === ".scss" || extension === ".less") {
    return { template: maskScript(source), script: blankOf(source) }
  }
  return { template: blankOf(source), script: maskScript(source) }
}

/* ------------------------------------------------------------ 标记与属性 */

/**
 * 取标记文本里某个属性的值，支持：
 *   class="a b"   class='a b'   class=a   :class="..."   @click="..."
 * 手写扫描而不用一条正则糊上去：属性值里会同时出现单双引号、转义与 JS 表达式，
 * 正则版本已经在 rental 的真实代码上翻过车。
 */
export function attrValues(tagText, name) {
  const values = []
  const text = String(tagText ?? "")
  const lower = text.toLowerCase()
  const needle = String(name).toLowerCase()
  let cursor = 0
  while (cursor < lower.length) {
    const at = lower.indexOf(needle, cursor)
    if (at < 0) break
    const before = at === 0 ? "" : text[at - 1]
    const equals = at + needle.length
    const boundary = before === "" || before === " " || before === "\t" || before === "\n" || before === "\r" || before === ":" || before === "@"
    if (!boundary || text[equals] !== "=") {
      cursor = equals
      continue
    }
    const quote = text[equals + 1]
    if (quote === "\"" || quote === "'") {
      let index = equals + 2
      let value = ""
      while (index < text.length) {
        const char = text[index]
        if (char === "\\" && index + 1 < text.length) {
          value += text[index + 1]
          index += 2
          continue
        }
        if (char === quote) break
        value += char
        index += 1
      }
      values.push(value)
      cursor = index + 1
      continue
    }
    let stop = text.indexOf(" ", equals + 1)
    const gt = text.indexOf(">", equals + 1)
    if (stop < 0) stop = gt
    else if (gt >= 0 && gt < stop) stop = gt
    if (stop < 0) stop = text.length
    values.push(text.slice(equals + 1, stop))
    cursor = stop
  }
  return values
}

/**
 * 从 class / :class 属性文本里抠原子类名。
 * 不按空白切词：Tailwind 类常写在 JS 表达式里（:class="{ 'text-xs': ok }"），
 * 切词会得到带引号与冒号的碎片而漏判。这里连变体前缀与 [任意值] 一起抠出来，
 * 所以**动态绑定不是豁免理由**，字面量写在里面照样算。
 */
export function classTokens(values) {
  const list = Array.isArray(values) ? values : [values]
  const tokens = []
  for (const value of list) {
    const text = String(value ?? "")
    for (const match of text.matchAll(/(?:[A-Za-z0-9_-]+:)*[A-Za-z0-9_-]+(?:\[[^\]]*\])?/g)) {
      tokens.push(match[0])
    }
  }
  return tokens
}

/** 遍历标记里的开标签，回调给出名字、属性文本、偏移量与内容起点。 */
export function walkTags(template, onTag) {
  const re = /<([a-zA-Z][\w.-]*)((?:"[^"]*"|'[^']*'|[^>"'])*)>/g
  let match = null
  while ((match = re.exec(template)) !== null) {
    onTag({
      name: match[1],
      attributes: match[2],
      raw: match[0],
      index: match.index,
      contentStart: match.index + match[0].length,
      selfClosing: /\/$/.test(match[2]),
    })
  }
}

/** 从 contentStart 起找配对的 </button>；中途又开一个 button 就判不出（返回 -1，不报）。 */
function findButtonClose(template, from) {
  const lower = template.toLowerCase()
  const close = lower.indexOf("</button>", from)
  if (close < 0) return -1
  const nextOpen = lower.indexOf("<button", from)
  return nextOpen >= 0 && nextOpen < close ? -1 : close
}

const snippetOf = (lines, index) => String(lines[index] ?? "").trim().slice(0, 160)

/** 命中记录组装：行列一次算好，避免各处重复。 */
function makePusher({ file, starts, lines }) {
  return function push(index, rule, extra = "") {
    const line = indexToLine(starts, index)
    return {
      file,
      line,
      column: index - (starts[line - 1] ?? 0) + 1,
      rule,
      message: RULES[rule] + extra,
      snippet: snippetOf(lines, line - 1),
    }
  }
}

/* ------------------------------------------------------------ 规则 1：原生弹窗 */

const GLOBAL_OBJECTS = new Set(["window", "globalThis", "self", "top", "parent", "document.defaultView"])
// 点号/可选链形式：alert( / window.alert( / window?.alert( / globalThis.confirm( / document.defaultView.alert(
const DIALOG_CALL = /(^|[^A-Za-z0-9_$.?])((?:[A-Za-z_$][\w$]*\s*(?:\?\.|\.)\s*)*)(alert|confirm|prompt)\s*\(/g
// 方括号形式：window["alert"]( / globalThis['confirm']( / document.defaultView["prompt"](
const BRACKET_DIALOG_CALL = /(^|[^A-Za-z0-9_$.?])((?:[A-Za-z_$][\w$]*\s*(?:\?\.|\.)\s*)*)([A-Za-z_$][\w$]*)?\s*(?:\?\.\s*)?\[\s*(['"])(alert|confirm|prompt)\4\s*\]\s*\(/g

/**
 * 是不是「一次真正的全局调用」。
 * 放行两类同名写法（都是起名问题，不是原生弹窗）：
 * - function confirm() {} / export function alert() {} —— 函数声明；
 * - 类型或对象方法签名 confirm(message: string): Promise<boolean> —— 只有声明没有调用。
 * 成员调用（ui.confirm( / store.confirm(）在调用处已按 . 前缀排除，不经过这里。
 */
const DECLARATION_HEAD = /^\s*(?:export\s+|default\s+|async\s+|static\s+|public\s+|private\s+|readonly\s+)*(alert|confirm|prompt)\s*\([\s\S]*?\)\s*[:{]/
function isCallSite(text, index, starts) {
  const before = text.slice(Math.max(0, index - 40), index)
  if (/\bfunction\s+$/i.test(before)) return false
  // 注意：const x = confirm(1) 里 before 以 = 结尾，属于真调用，不豁免；
  // const confirm = (m) => ... 的等号在括号之前，压根不会被 DIALOG_CALL 匹配到。
  const line = indexToLine(starts, index)
  const lineText = text.slice(starts[line - 1] ?? 0, starts[line] ?? text.length)
  if (DECLARATION_HEAD.test(lineText)) return false
  // 同一行写完的 interface / type 成员声明（罕见写法，但确实是声明不是调用）
  if (/^\s*(export\s+)?(interface|type)\b/.test(lineText)) return false
  return true
}

/**
 * 判定边界：
 * - 报：裸调用 alert( / confirm( / prompt(，以及挂在 window / globalThis 等全局对象上的；
 * - 不报：ui.confirm( / store.confirm( —— 各应用美化组件的方法就叫这个名（用药管理的
 *   Promise 式确认就是 ui.confirm({ title })），成员调用一律放过；
 * - 不报：自己声明的 function confirm() / const alert = ...（起名问题不是原生弹窗），
 *   以及对象字面量里的 confirm: 键；
 * - 注释与字符串已在 prepare 里屏蔽，文档里写的「不许用 alert(」不会自打；
 * - .vue 的脚本区与模板区各扫一遍（脚本视图看不到模板正文、模板视图看不到脚本正文），
 *   模板里的 @click="alert(1)" 就是这样被抓到的；同一行同列去重。
 */
function checkNativeDialogs({ file, script, template, starts, lines }) {
  const push = makePusher({ file, starts, lines })
  const findings = []
  const scan = (view, regex, bracket) => {
    regex.lastIndex = 0
    let match = null
    while ((match = regex.exec(view)) !== null) {
      if (match[0].length === 0) { regex.lastIndex += 1; continue }
      const rawObject = bracket ? ((match[2] || "") + (match[3] || "")) : (match[2] || "")
      const object = rawObject.replace(/\s+/g, "").replace(/\?\./g, ".").replace(/\.$/, "")
      if (bracket) {
        if (!object || !GLOBAL_OBJECTS.has(object)) continue
      } else if (object && !GLOBAL_OBJECTS.has(object)) continue
      const name = bracket ? match[5] : match[3]
      const openParen = match[0].lastIndexOf("(")
      const nameAt = match[0].lastIndexOf(name, openParen)
      const index = match.index + nameAt
      if (!isCallSite(view, index, starts)) continue
      findings.push(push(index, "native-dialog"))
    }
  }
  for (const view of [script, template]) {
    scan(view, DIALOG_CALL, false)
    scan(view, BRACKET_DIALOG_CALL, true)
  }
  const seen = new Set()
  return findings.filter((finding) => {
    const key = finding.line + ":" + finding.column
    if (seen.has(key)) return false
    seen.add(key)
    return true
  })
}

/* ------------------------------------------------------------ 规则 2/3：form 与提交按钮 */

/** 按钮文字像「就是那个提交按钮」的窄词表（只在确认没有任何可提交按钮时才用）。 */
const SUBMIT_WORDING = /^\s*(登\s*录|注\s*册|登\s*入|提\s*交|确\s*认|确\s*定|下\s*一\s*步|重\s*置\s*密\s*码)/
const AUTH_FORM_RE = /(login|register|signin|signup|logon|auth|password|passwd|forgot|reset|2fa|two-factor)/i
const BRANCH_RE = /v-if=|v-else/

/**
 * 判定边界：
 * - 适用范围刻意收窄到「登录 / 注册 / 找回密码 / 改密码」这类认证表单：判据是 form 里有
 *   password 输入框，或 form 标签上的处理函数名/文案命中认证词。理由：这条硬约束针对的
 *   就是登录页回车提交；业务表单（行内编辑、筛选区、配置表）不放提交按钮常常是有意为之，
 *   全量报会在 10 个仓库刷出上百条噪音，反而逼人加豁免。要扩到全部表单请先想清影响面。
 * - form-no-submit：认证 form 里一个「能提交的按钮」都没有。
 *   HTML 规范里 <button> 在 form 内不写 type 默认就是 submit，回车照样提交，所以放过；
 *   <input> 不写 type 默认是 text，不算提交；type 动态绑定也放过（判不出就不报）。
 * - submit-is-button：form 里只有一个 <button>、它是 type=button、文字还命中提交词，
 *   三条证据齐了才报。「使用飞牛 NAS 登录」本来就必须是 type=button（父仓库硬要求），
 *   所以只要 form 里存在可提交按钮，就绝不报这一条。
 * - multiple-submit：两个及以上显式 type=submit，不限认证表单 —— 业务表单里回车命中哪个
 *   同样是歧义。放过：两个 submit 之间出现 v-if / v-else（分步表单每步各一个 submit 是
 *   正确写法，运行时只可能存在一个；medcare 找回密码页就是这个形态）。
 */
function checkForms({ file, template, starts, lines }) {
  const push = makePusher({ file, starts, lines })
  const findings = []
  const formRe = /<form\b(?:[^>"]|"[^"]*")*>/gi
  let formMatch = null
  while ((formMatch = formRe.exec(template)) !== null) {
    const from = formMatch.index
    const closeIndex = template.toLowerCase().indexOf("</form>", from)
    if (closeIndex < 0) continue
    const block = template.slice(from, closeIndex)
    const isAuthForm = /type=["']password["']/i.test(block) || AUTH_FORM_RE.test(formMatch[0])

    const buttons = []
    walkTags(block, (tag) => {
      const lower = tag.name.toLowerCase()
      if (lower !== "button" && lower !== "input") return
      const raw = attrValues(tag.attributes, "type")[0]
      const type = raw === undefined ? null : String(raw).trim().toLowerCase()
      let ownText = ""
      if (lower === "input") ownText = String(attrValues(tag.attributes, "value")[0] ?? "")
      else {
        const close = findButtonClose(block, tag.contentStart)
        const inner = close < 0 ? "" : block.slice(tag.contentStart, close)
        ownText = inner.replace(/\{\{[\s\S]*?\}\}/g, " ").replace(/<[^>]*>/g, " ").trim()
      }
      buttons.push({
        name: lower,
        type,
        explicitNonSubmit: type === "button" || type === "reset",
        dynamic: /[:@]type=/.test(tag.attributes),
        index: from + tag.index,
        openEnd: from + tag.contentStart,
        attributes: tag.attributes,
        ownText,
      })
    })
    if (!buttons.length) continue

    const canSubmit = buttons.filter((button) => {
      if (button.explicitNonSubmit) return false
      if (button.dynamic) return true
      if (button.type === "submit") return true
      return button.name === "button" && (button.type === null || button.type === "")
    })
    const explicitSubmits = buttons.filter((button) => button.type === "submit")
    const buttonOnly = buttons.filter((button) => button.name === "button")
    const onlyButton = buttonOnly.length === 1 ? buttonOnly[0] : null

    const parallel = []
    for (const button of explicitSubmits) {
      const previous = parallel[parallel.length - 1]
      if (previous) {
        // v-if/v-else 包在 template 或两个按钮之间时互斥；v-if/v-else 直接写在相邻按钮上时，
        // 只看两个按钮之间的片段会漏掉当前按钮自身的 v-else，所以再看两者自己的条件属性。
        // 注意不能把上一个按钮自身的属性算进「之间」，否则 <button v-if> 后跟普通 submit
        // 会被误当成分支而漏报。
        const between = template.slice(previous.openEnd, button.index)
        const previousConditional = /(^|\s)v-(?:if|else-if)=/.test(previous.attributes)
        const currentElse = /(^|\s)(?:v-else(?:\s|=|$)|v-else-if=)/.test(button.attributes)
        if (BRANCH_RE.test(between) || (previousConditional && currentElse)) continue
      }
      parallel.push(button)
    }
    if (parallel.length > 1) {
      for (const button of parallel.slice(1)) findings.push(push(button.index, "multiple-submit"))
    }

    if (isAuthForm && canSubmit.length === 0) {
      findings.push(push(from, "form-no-submit"))
      if (onlyButton && onlyButton.explicitNonSubmit && SUBMIT_WORDING.test(onlyButton.ownText)) {
        findings.push(push(onlyButton.index, "submit-is-button"))
      }
    }
  }
  return findings
}

/* ------------------------------------------------------------ 规则 4：输入框小字号 */

/** Tailwind 命名字号 -> px（>=16 的档也要认，用来判「同元素混写两档字号」的豁免）。 */
const NAMED_FONT_PX = new Map([
  ["text-2xs", 10],
  ["text-xs", 12],
  ["text-sm", 14],
  ["text-base", 16],
  ["text-lg", 18],
  ["text-xl", 20],
  ["text-2xl", 24],
  ["text-3xl", 30],
])

/** 把单个字号类折算成 px；带变体前缀或不是字号类返回 null。 */
export function fontPxOfToken(token) {
  const value = String(token ?? "").trim().replace(/^!/, "")
  if (!value) return null
  // 带变体前缀（sm: / md: / hover: / focus: / placeholder: / dark:）一律不算：
  // 手机端命中的是无前缀基类，前缀类要么只作用于桌面要么只作用于交互态，报了就是误伤。
  if (value.includes(":")) return null
  if (NAMED_FONT_PX.has(value)) return NAMED_FONT_PX.get(value)
  const arbitrary = /^text-\[([0-9.]+)(px|rem|em)\]$/.exec(value)
  if (arbitrary) {
    const number = Number(arbitrary[1])
    if (!Number.isFinite(number)) return null
    return arbitrary[2] === "px" ? number : number * 16
  }
  return null
}

/**
 * 判定边界：
 * - 只看真的会打字的基础控件：<input>、<textarea>、<select>、[contenteditable]。
 *   自定义组件（<AuthField>、<el-input>）不看 —— 字号在组件内部或全局 CSS 里，误伤率太高；
 * - 只算写在**该元素自身** class/style 上的字号；祖先的小字号会继承，但那要建完整级联
 *   模型，超出静态单文件扫描的能力，明确按漏报处理；
 * - 带变体前缀（sm:text-xs）不算，手机端不命中；
 * - 内联 style 里 font-size 小于 16px 同样算；
 * - 同一元素上还挂着 >=16px 的字号类就不报（谁覆盖谁静态判不清，宁漏不误伤）；
 * - type=hidden 与 class 里的 hidden / sr-only / invisible 不报（不可聚焦，不会触发放大）。
 */
function checkInputFontSize({ file, template, starts, lines }) {
  const push = makePusher({ file, starts, lines })
  const findings = []
  const INPUT_TAGS = new Set(["input", "textarea", "select"])
  walkTags(template, (tag) => {
    const lower = tag.name.toLowerCase()
    if (!INPUT_TAGS.has(lower) && !/contenteditable/i.test(tag.attributes)) return
    const inputType = String(attrValues(tag.attributes, "type")[0] ?? "").toLowerCase()
    if (inputType === "hidden") return
    const tokens = classTokens(attrValues(tag.attributes, "class"))
    if (tokens.some((token) => /^(hidden|sr-only|invisible)$/.test(token))) return
    const sizes = []
    for (const token of tokens) {
      const px = fontPxOfToken(token)
      if (px !== null) sizes.push(px)
    }
    const styleText = attrValues(tag.attributes, "style").join(";")
    const styleMatch = /font-size\s*:\s*([0-9.]+)(px|rem)/i.exec(styleText)
    if (styleMatch) sizes.push(Number(styleMatch[1]) * (styleMatch[2].toLowerCase() === "rem" ? 16 : 1))
    if (!sizes.length) return
    const small = sizes.filter((px) => px > 0 && px < MIN_INPUT_FONT_PX)
    if (!small.length) return
    if (sizes.some((px) => px >= MIN_INPUT_FONT_PX)) return
    findings.push(push(tag.index, "input-tiny-font", "（当前 " + small.join("/") + "px，下限 " + MIN_INPUT_FONT_PX + "px）"))
  })
  return findings
}

/* ------------------------------------------------------------ 规则 5：纯图标按钮热区 */

/**
 * 把尺寸类 token 折算成 px；判不出返回 null（不报）。
 * 折算规则本身住在 web/control-sizes.js（模板与门禁共用一份数字），
 * 这里只加门禁特有的两条边界：带变体前缀不算、! 前缀剥掉。
 */
export function sizePxOfToken(token) {
  const value = String(token ?? "").trim().replace(/^!/, "")
  if (!value) return null
  // 带变体前缀（sm:size-9）只作用于桌面，手机端不命中，不报
  if (value.includes(":")) return null
  if (classToPxFromLibrary) return classToPxFromLibrary(value)
  const arbitrary = /^(?:size|min-h|min-w|h|w)-\[([0-9.]+)(px|rem)\]$/.exec(value)
  if (arbitrary) {
    const number = Number(arbitrary[1])
    return Number.isFinite(number) ? (arbitrary[2] === "px" ? number : number * 16) : null
  }
  const scale = /^(?:size|min-h|min-w|h|w)-([0-9]+(?:\.[0-9]+)?)$/.exec(value)
  if (scale) return Number(scale[1]) * 4
  if (/^(?:size|min-h|min-w|h|w)-full$/.test(value)) return Number.POSITIVE_INFINITY
  return null
}

const ICON_ONLY_CHILDREN = /^(svg|path|circle|rect|line|polyline|polygon|i|img|use|defs|g|appicon|icon)$/i

/** 内容里是否只剩图标（没有可见文字、没有插值、没有插槽）。 */
function isIconOnly(inner) {
  const text = inner.replace(/<!--[\s\S]*?-->/g, " ")
  if (/\{\{|\bslot\b/i.test(text)) return false
  const stripped = text.replace(/<\/?[a-zA-Z][^>]*>/g, "@@")
  const visible = stripped.split("@@").map((part) => part.trim()).filter(Boolean).join("")
  if (visible) return false
  const tags = [...text.matchAll(/<([a-zA-Z][\w.-]*)/g)].map((item) => item[1])
  if (!tags.length) return false
  return tags.every((tag) => ICON_ONLY_CHILDREN.test(tag))
}

/**
 * 判定边界：
 * - 「纯图标按钮」= button 里除 svg / i / img / 图标组件外没有任何可见文字；
 *   有文字（含插值、插槽）一律放行，文字本身就把高度撑开了；
 * - 只看元素自身的尺寸类（size- / h- / w- / min-h- / min-w- 及任意值）；
 *   一个都没有就跳过 —— 很多项目用全局 .icon-btn 定义热区，跨文件级联静态判不出，
 *   报了就是误伤（明确漏报）；
 * - 这些类里的最大值 >= 40px 就算达标（size-10、min-h-11、min-h-[44px] 都行）；
 * - padding 不参与折算：py-2 加 16px 图标是否凑满 40px 静态算不准，宁可漏。
 */
function checkIconButtonTouch({ file, template, starts, lines }) {
  const push = makePusher({ file, starts, lines })
  const findings = []
  const buttonRe = /<button\b(?:[^>"]|"[^"]*")*>/gi
  let match = null
  while ((match = buttonRe.exec(template)) !== null) {
    const contentStart = match.index + match[0].length
    const closeIndex = findButtonClose(template, contentStart)
    if (closeIndex < 0) continue
    if (!isIconOnly(template.slice(contentStart, closeIndex))) continue
    const sizes = classTokens(attrValues(match[0], "class")).map(sizePxOfToken).filter((px) => px !== null)
    if (!sizes.length) continue
    const biggest = Math.max(...sizes)
    if (biggest >= MIN_ICON_TOUCH_PX) continue
    findings.push(push(match.index, "icon-touch", "（当前最大 " + biggest + "px，下限 " + MIN_ICON_TOUCH_PX + "px）"))
  }
  return findings
}

/* ------------------------------------------------------------ 扫描驱动 */

/** 递归收集要扫的文件（跳过依赖、产物与点开头目录）。 */
export function collectFiles(target, collected = []) {
  const stat = statSync(target, { throwIfNoEntry: false })
  if (!stat) return collected
  if (stat.isFile()) {
    if (SCANNED_EXTENSIONS.has(extname(target).toLowerCase())) collected.push(target)
    return collected
  }
  if (!stat.isDirectory()) return collected
  for (const entry of readdirSync(target, { withFileTypes: true })) {
    if (entry.isDirectory()) {
      if (entry.name.startsWith(".") || SKIPPED_DIRECTORIES.has(entry.name)) continue
      collectFiles(join(target, entry.name), collected)
      continue
    }
    if (!entry.isFile()) continue
    if (!SCANNED_EXTENSIONS.has(extname(entry.name).toLowerCase())) continue
    collected.push(join(target, entry.name))
  }
  return collected
}

/** 扫一个文件；file 用相对 cwd 的路径，CI 里可直接点。 */
export function checkFile(absolutePath, cwd = process.cwd()) {
  const source = readFileSync(absolutePath, "utf8")
  const extension = extname(absolutePath).toLowerCase()
  const file = relative(cwd, absolutePath) || absolutePath
  const starts = lineStarts(source)
  const lines = source.split("\n")
  const views = prepare(source, extension)
  const context = { file, template: views.template, script: views.script, starts, lines }
  return [
    ...checkNativeDialogs(context),
    ...checkForms(context),
    ...checkInputFontSize(context),
    ...checkIconButtonTouch(context),
  ].sort((left, right) => left.line - right.line || left.column - right.column)
}

/** 扫若干目标（目录或文件混合）。 */
export function run(targets, cwd = process.cwd()) {
  const files = []
  for (const target of targets) {
    for (const file of collectFiles(resolve(cwd, target))) files.push(file)
  }
  const findings = []
  for (const file of files) {
    if (SKIPPED_BASENAMES.test(basename(file))) continue
    findings.push(...checkFile(file, cwd))
  }
  return { files, findings }
}

const USAGE = [
  "Fungo 家族前端硬约束门禁",
  "",
  "用法：node scripts/check-web-conventions.mjs [目录或文件...] [选项]",
  "不给参数时默认扫 web/src。",
  "",
  "检查项（命中即退出码 1，逐条输出 文件:行号）：",
  "  native-dialog    原生弹窗 alert() / confirm() / prompt()（美化组件的 ui.confirm(...) 不算）",
  "  form-no-submit   登录注册 form 里没有 type=submit 按钮，回车提交失效",
  "  submit-is-button 提交按钮写成 type=button",
  "  multiple-submit  同一 form 内多个 type=submit",
  "  input-tiny-font  input/textarea 上用 text-xs / text-sm / text-[12px..15px]（iOS 聚焦放大整页）",
  "  icon-touch       纯图标按钮显式尺寸小于 40px 等效热区",
  "",
  "选项：",
  "  --json      以 JSON 输出（给 CI 汇总用）",
  "  --help, -h  显示本帮助",
  "",
  "退出码：0 没命中；1 有命中；2 参数或读取错误。",
  "",
  "示例：",
  "  node scripts/check-web-conventions.mjs                       # 扫本仓库 web/src",
  "  node scripts/check-web-conventions.mjs ../rental/web/src      # 扫某个应用",
  "  node scripts/check-web-conventions.mjs src/views/LoginView.vue",
  "",
  "判定哲学：宁可漏报，不可误伤。要放宽或收紧某条，改对应 check 函数头上的边界注释并同步报告。",
].join("\n")

/** CLI 入口，返回退出码。 */
export function main(argv, cwd = process.cwd()) {
  const args = []
  let json = false
  for (const argument of argv) {
    if (argument === "--help" || argument === "-h") {
      process.stdout.write(USAGE + "\n")
      return 0
    }
    if (argument === "--json") { json = true; continue }
    if (argument.startsWith("-")) {
      process.stderr.write("未知选项 " + argument + "\n\n" + USAGE + "\n")
      return 2
    }
    args.push(argument)
  }
  const targets = args.length ? args : ["web/src"]
  let result
  try {
    result = run(targets, cwd)
  } catch (error) {
    process.stderr.write("扫描失败：" + (error && error.message) + "\n")
    return 2
  }
  if (!result.files.length) {
    // 路径写错、目录不存在、目标里没有可扫描的源码：都是「门禁没跑起来」，
    // 不能报成功——应用 CI 会把一次空跑当成通过，规则等于没有。--json 也必须同样失败。
    process.stderr.write("扫描失败：目标里没有可扫描的前端源码（当前：" + targets.join(" ") + "），请检查路径\n")
    return 2
  }
  if (json) {
    process.stdout.write(JSON.stringify({ scanned: result.files.length, findings: result.findings }) + "\n")
    return result.findings.length ? 1 : 0
  }
  if (!result.findings.length) {
    process.stdout.write("前端规范检查通过：扫描 " + result.files.length + " 个文件，无命中\n")
    return 0
  }
  const byRule = new Map()
  for (const finding of result.findings) {
    byRule.set(finding.rule, (byRule.get(finding.rule) ?? 0) + 1)
    process.stdout.write(finding.file + ":" + finding.line + "  [" + finding.rule + "] " + finding.message + "\n")
    if (finding.snippet) process.stdout.write("    > " + finding.snippet + "\n")
  }
  const summary = [...byRule.entries()].map((entry) => entry[0] + " " + entry[1] + " 条").join("，")
  process.stdout.write("\n共 " + result.findings.length + " 条命中（" + summary + "），扫描 " + result.files.length + " 个文件\n")
  process.stdout.write("规范出处见脚本顶部注释；要豁免请改这里的判定边界并写清理由，不要在应用代码里糊弄。\n")
  return 1
}

// 只有被当成脚本直接执行时才跑 CLI；被测试 import 时不产生副作用。
const invokedDirectly = Boolean(process.argv[1]) && resolve(process.argv[1]).endsWith("check-web-conventions.mjs")
if (invokedDirectly) process.exitCode = main(process.argv.slice(2))
