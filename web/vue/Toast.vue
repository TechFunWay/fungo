<!--
  Fungo 前端模板 · Toast.vue（轻提示 + 队列）

  这是什么：
  全局一次性提示，替代 alert()。父仓库硬约束禁用原生弹窗
  （.agents/memory/no-native-dialogs.md）：结果提示一律走 Toast，不许弹窗打断用户。

  复制到哪：
  <应用>/web/src/components/Toast.vue，在 App.vue 里挂一次即可（它自己 Teleport 到 body）：
    <template><RouterView /><Toast /></template>
  任何模块（含 api 层、拦截器）都能提示：
    import { pushToast } from '../components/Toast.vue'
    pushToast.error(resolveApiResponse(...).message)

  合并了哪两家：
  - rental components/Toast.vue + utils/toast.ts：模块级总线（api 层也能 toast）+ 同名消息连发也能重触发；
  - medcare components/ToastHost.vue + stores/ui.ts：多类型（success/error/info/warn）、store 无关、自动消失；
  额外补上：真正的**队列**（两家都只有一条，连续报错会互相顶掉）、上限 3 条、重复消息 500ms 内合并。

  依赖：
  - 只依赖 vue；不依赖 pinia、不依赖 utils/scroll-lock；
  - CSS 变量：--af-surface --af-text --af-muted --af-border --af-shadow --af-radius
    加四种类型色 --af-success --af-error --af-warn --af-info（都有兜底色值）。

  验收点：
  1. 375x667：单条提示占宽不超出视口，长文本换行不撑出横向滚动（scrollWidth <= clientWidth）；
  2. 连续 push 三条只保留最后三条，旧的按时间自动消失，不留定时器；
  3. 手机端出现在底部安全区之上、不遮住底部导航（桌面右上）；
  4. 组件卸载时清空队列与定时器（路由整块替换后不许继续冒提示）。
-->
<script lang="ts">
/**
 * 模块级总线：放在普通 <script> 块里导出，api 层不必拿到组件实例就能提示。
 * 用普通对象 + 版本号自增强制订阅方刷新，避免把 vue 响应式实例泄漏到模块作用域之外。
 */
export type ToastType = 'success' | 'error' | 'info' | 'warn'

export interface ToastItem {
  id: number
  /** 入队时刻，去重窗口按它算（id 只是自增键，别拿来做时间比较） */
  at: number
  message: string
  type: ToastType
  duration: number
}

const state = {
  items: [] as ToastItem[],
  version: 0,
  listeners: new Set<() => void>(),
}

let seq = 0
const MAX_VISIBLE = 3
const DEDUPE_WINDOW_MS = 500
const DEFAULT_DURATION: Record<ToastType, number> = {
  success: 2500,
  error: 4500,
  info: 3000,
  warn: 3500,
}

function notify() {
  state.version += 1
  for (const listener of state.listeners) listener()
}

/** 同一句话在 500ms 内重复 push 只算一条（并发请求全失败时不至于刷屏）。 */
function isDuplicate(item: ToastItem) {
  const last = state.items[state.items.length - 1]
  return !!last && last.message === item.message && last.type === item.type
    && Date.now() - last.at < DEDUPE_WINDOW_MS
}

/** 入队；返回这一条的 id（duration 传 0 表示不自动消失，必须手动 dismiss）。 */
export function pushToast(message: string, type: ToastType = 'info', duration?: number): number {
  const text = String(message ?? '').trim()
  if (!text) return 0
  const item: ToastItem = {
    id: ++seq,
    at: Date.now(),
    message: text,
    type,
    duration: duration ?? DEFAULT_DURATION[type],
  }
  if (isDuplicate(item)) return item.id
  state.items = [...state.items, item].slice(-MAX_VISIBLE)
  notify()
  return item.id
}

export const toast = {
  success: (message: string, duration?: number) => pushToast(message, 'success', duration),
  error: (message: string, duration?: number) => pushToast(message, 'error', duration),
  info: (message: string, duration?: number) => pushToast(message, 'info', duration),
  warn: (message: string, duration?: number) => pushToast(message, 'warn', duration),
  dismiss: (id: number) => {
    if (!state.items.some((item) => item.id === id)) return
    state.items = state.items.filter((item) => item.id !== id)
    notify()
  },
  clear: () => {
    if (!state.items.length) return
    state.items = []
    notify()
  },
}

/** 图标用字符而不是引第三方图标库。 */
export function iconOf(type: ToastType) {
  return type === 'success' ? '✓' : type === 'error' ? '!' : type === 'warn' ? '▲' : 'i'
}
</script>

<script setup lang="ts">
import { onBeforeUnmount, ref, watch } from 'vue'

const props = withDefaults(defineProps<{ topOffsetPx?: number }>(), { topOffsetPx: 16 })

/** 组件通过订阅总线渲染，任何模块 pushToast 都能到这里。 */
const items = ref<ToastItem[]>([])
const refresh = () => { items.value = state.items.slice() }
refresh()
state.listeners.add(refresh)
watch(() => state.version, refresh)

const timers = new Map<number, ReturnType<typeof setTimeout>>()

function dismiss(id: number) {
  const timer = timers.get(id)
  if (timer) { clearTimeout(timer); timers.delete(id) }
  toast.dismiss(id)
}

function syncTimers() {
  const alive = new Set(items.value.map((item) => item.id))
  for (const [id, timer] of timers) {
    if (!alive.has(id)) { clearTimeout(timer); timers.delete(id) }
  }
  for (const item of items.value) {
    if (item.duration <= 0 || timers.has(item.id)) continue
    const timer = setTimeout(() => dismiss(item.id), item.duration)
    timers.set(item.id, timer)
  }
}

watch(items, syncTimers, { immediate: true })

onBeforeUnmount(() => {
  for (const timer of timers.values()) clearTimeout(timer)
  timers.clear()
  state.listeners.delete(refresh)
  toast.clear()
})
</script>

<template>
  <Teleport to="body">
    <div class="af-toast-stack" :style="{ top: props.topOffsetPx + 'px' }" role="region" aria-label="提示信息">
      <TransitionGroup name="af-toast">
        <div
          v-for="item in items"
          :key="item.id"
          class="af-toast"
          :class="'af-toast--' + item.type"
          role="status"
        >
          <span class="af-toast-icon" aria-hidden="true">{{ iconOf(item.type) }}</span>
          <span class="af-toast-text">{{ item.message }}</span>
          <button type="button" class="af-toast-close" aria-label="关闭提示" @click="dismiss(item.id)">×</button>
        </div>
      </TransitionGroup>
    </div>
  </Teleport>
</template>


<style scoped>
/* 基础规则给全部视觉（含桌面），媒体查询只放手机端差异。 */
.af-toast-stack {
  --af-surface: #fff;
  --af-text: #1f2937;
  --af-muted: #6b7280;
  --af-border: #e5e7eb;
  --af-shadow: 0 12px 32px rgba(15, 23, 42, .18);
  --af-radius: 12px;
  --af-success: #16a34a;
  --af-error: #dc2626;
  --af-warn: #d97706;
  --af-info: #2563eb;
  position: fixed;
  right: 16px;
  left: auto;
  z-index: 1400;
  display: flex;
  flex-direction: column;
  gap: 6px;
  width: max-content;
  max-width: min(360px, calc(100vw - 32px));
  pointer-events: none;
}
.af-toast {
  pointer-events: auto;
  display: flex;
  align-items: flex-start;
  gap: 8px;
  padding: 8px 10px;
  border: 1px solid var(--af-border);
  border-left-width: 3px;
  border-radius: var(--af-radius);
  background: var(--af-surface);
  color: var(--af-text);
  box-shadow: var(--af-shadow);
  font-size: 13px;
  line-height: 1.5;
}
.af-toast-icon { flex: 0 0 auto; width: 18px; font-weight: 800; text-align: center; }
.af-toast-text { flex: 1 1 auto; min-width: 0; overflow-wrap: anywhere; }
.af-toast-close {
  position: relative;
  flex: 0 0 auto;
  border: 0;
  background: none;
  color: var(--af-muted);
  font-size: 16px;
  line-height: 1;
  cursor: pointer;
  /* 关闭按钮热区外扩：视觉小、可点面积仍 >= 40px 等效 */
  padding: 4px;
  margin: -4px;
}
/* 16px 字形 + padding 4px 只有约 24px 视觉热区，伪元素外扩到 40px 等效。 */
.af-toast-close::after { content: ""; position: absolute; inset: -8px; }
.af-toast--success { border-left-color: var(--af-success); }
.af-toast--success .af-toast-icon { color: var(--af-success); }
.af-toast--error { border-left-color: var(--af-error); }
.af-toast--error .af-toast-icon { color: var(--af-error); }
.af-toast--warn { border-left-color: var(--af-warn); }
.af-toast--warn .af-toast-icon { color: var(--af-warn); }
.af-toast--info { border-left-color: var(--af-info); }
.af-toast--info .af-toast-icon { color: var(--af-info); }
@media (max-width: 639px) {
  /* 手机端贴底，避开底部导航与安全区；宽度铺满只留小边距 */
  .af-toast-stack {
    right: 10px;
    left: 10px;
    top: auto !important;
    bottom: calc(64px + env(safe-area-inset-bottom));
    width: auto;
    max-width: none;
  }
  .af-toast { font-size: 12.5px; }
}
.af-toast-enter-active, .af-toast-leave-active { transition: opacity .18s ease, transform .18s ease; }
.af-toast-enter-from, .af-toast-leave-to { opacity: 0; transform: translateY(6px); }
.af-toast-leave-active { position: absolute; width: 100%; }
</style>
