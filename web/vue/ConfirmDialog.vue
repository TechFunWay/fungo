<!--
  AppForge 前端模板 · ConfirmDialog.vue（确认弹窗）

  这是什么：
  家族统一的「确认 / 取消」弹窗，替代浏览器原生 confirm()。
  父仓库硬约束：任何前端一律不许用 alert / confirm / prompt
  （.agents/memory/no-native-dialogs.md），本组件就是 confirm 的替代品。

  复制到哪：
  起仓后把本文件复制成 <应用>/web/src/components/ConfirmDialog.vue，
  再在 App.vue 里挂一个单例（推荐），或在需要用到的页面各自挂 ref。

  合并了哪两家：
  - rental web/src/components/ConfirmDialog.vue：v-model + confirm/cancel 事件 + 贴底滑出动画；
  - medcare stores/ui.ts + ConfirmHost.vue：Promise 式 await confirm({...})、hideCancel、danger 分色；
  这里两种用法同时提供，不再逼应用二选一（两家原本各只有其中一种）。

  依赖：
  - 只依赖 vue（Transition / Teleport 是 Vue 内置），不引第三方 UI 库；
  - CSS 变量（缺省值见 <style> 顶部）：--af-surface --af-text --af-muted --af-border
    --af-primary --af-on-primary --af-danger --af-overlay --af-radius --af-shadow；
  - 不依赖 utils/scroll-lock：组件自带引用计数式滚动锁（rental 版是外部模块，复制进来容易缺文件）。

  验收点：
  1. 375x667 视口：弹窗完整在一屏内，「取消 / 确认」两颗按钮第一屏可见，不许出现弹窗内滚动；
  2. document.scrollWidth <= clientWidth（无横向滚动）；
  3. 1280 桌面：居中卡片，面板不透明（背景色不透明度 100%，不许 rgba 半透明叠字）；
  4. 点遮罩、按 Esc 都算取消；await confirm(...) 在两条路径上都要 resolve(false)，不许留下挂死的 Promise；
  5. 组件卸载时滚动锁必须复原（连开两次弹窗再关，body 不该仍被锁住）。
-->
<template>
  <Teleport to="body">
    <Transition name="af-confirm">
      <div v-if="visible" class="af-overlay" @click.self="close(false)">
        <section
          class="af-panel"
          role="dialog"
          aria-modal="true"
          :aria-labelledby="titleId"
        >
          <header class="af-head">
            <h3 :id="titleId" class="af-title">{{ view.title }}</h3>
            <!-- 关闭等价于取消；closable=false 用于强制二选一的引导弹窗 -->
            <button
              v-if="view.closable"
              type="button"
              class="af-icon-btn"
              aria-label="关闭"
              @click="close(false)"
            >
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
                <path stroke-linecap="round" d="M6 18 18 6M6 6l12 12" />
              </svg>
            </button>
          </header>

          <!-- pre-line 保留后端/业务文案里的换行：删除前的影响清单常是多行（medcare 实测） -->
          <p class="af-message">{{ view.message }}</p>
          <slot />

          <footer class="af-actions">
            <button v-if="!view.hideCancel" type="button" class="af-btn" @click="close(false)">
              {{ view.cancelText }}
            </button>
            <button
              type="button"
              :class="['af-btn', view.confirmType === 'danger' ? 'af-btn-danger' : 'af-btn-primary']"
              @click="close(true)"
            >
              {{ view.confirmText }}
            </button>
          </footer>
        </section>
      </div>
    </Transition>
  </Teleport>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch, useId } from 'vue'

type ConfirmType = 'primary' | 'danger'

interface Options {
  title?: string
  message?: string
  confirmText?: string
  cancelText?: string
  confirmType?: ConfirmType
  /** 只告知、不给取消（「不能删除」这类纯提示弹窗）。 */
  hideCancel?: boolean
  /** 是否允许点遮罩 / 按 Esc 关闭；强制引导场景传 false。 */
  closable?: boolean
}

const props = withDefaults(defineProps<Options & { modelValue?: boolean }>(), {
  modelValue: false,
  title: '确认',
  message: '确定要执行此操作吗？',
  confirmText: '确认',
  cancelText: '取消',
  confirmType: 'primary',
  hideCancel: false,
  closable: true,
})

const emit = defineEmits<{
  (e: 'update:modelValue', value: boolean): void
  (e: 'confirm'): void
  (e: 'cancel'): void
}>()

const titleId = useId()

/** Promise 用法时的临时状态；为 null 表示组件由 v-model 控制。 */
const inline = ref<(Options & { resolve: (ok: boolean) => void }) | null>(null)

const view = computed<Required<Options>>(() => {
  const source = inline.value || props
  return {
    title: source.title || '确认',
    message: source.message || '确定要执行此操作吗？',
    confirmText: source.confirmText || '确认',
    cancelText: source.cancelText || '取消',
    confirmType: source.confirmType || 'primary',
    hideCancel: source.hideCancel === true,
    closable: source.closable !== false,
  }
})

const visible = computed(() => props.modelValue === true || inline.value !== null)

/* —— 背景滚动锁：全局计数，多个浮层叠开时也要等最后一个关掉才复原 —— */
let holding = 0
const lockBody = () => {
  if (typeof document === 'undefined' || holding > 0) return
  holding = 1
  const count = Number((globalThis as any).__AF_OVERLAY_LOCK__ || 0) + 1
  ;(globalThis as any).__AF_OVERLAY_LOCK__ = count
  if (count > 1) return
  const body = document.body
  body.dataset.afScrollPrev = body.style.overflow || ''
  body.style.overflow = 'hidden'
}
const unlockBody = () => {
  if (typeof document === 'undefined' || holding === 0) return
  holding = 0
  const count = Math.max(0, Number((globalThis as any).__AF_OVERLAY_LOCK__ || 0) - 1)
  ;(globalThis as any).__AF_OVERLAY_LOCK__ = count
  if (count > 0) return
  const body = document.body
  body.style.overflow = body.dataset.afScrollPrev || ''
  delete body.dataset.afScrollPrev
}
watch(visible, (open) => {
  if (open) lockBody()
  else unlockBody()
})

onBeforeUnmount(() => unlockBody())

function close(ok: boolean) {
  // closable=false 时只允许按钮决定结果，点遮罩与 Esc 一律无效。
  if (!ok && view.value.closable === false) return
  if (inline.value) {
    const current = inline.value
    inline.value = null
    current.resolve(ok)
    return
  }
  emit('update:modelValue', false)
  emit(ok ? 'confirm' : 'cancel')
}

/**
 * Promise 式确认：`const ok = await ref.open({ title: '删除房源', message: '…' })`。
 * 上一发还没结束就再次调用时，旧的按「取消」结算，绝不留下挂死的 Promise。
 */
function open(options: Options = {}): Promise<boolean> {
  return new Promise((resolve) => {
    if (inline.value) {
      const pending = inline.value
      inline.value = null
      pending.resolve(false)
    }
    inline.value = { ...options, resolve }
  })
}

/** 主动关闭（例如路由切换时统一收起）。 */
function closeAll() {
  if (inline.value) close(false)
  else if (props.modelValue) close(false)
}

defineExpose({ open, closeAll })

if (typeof document !== 'undefined') {
  const onKey = (event: KeyboardEvent) => {
    if (event.key === 'Escape' && visible.value) close(false)
  }
  document.addEventListener('keydown', onKey)
  onBeforeUnmount(() => document.removeEventListener('keydown', onKey))
}
</script>

<style scoped>
/*
 * 颜色一律走 CSS 变量（父仓库口径：不写死色值）。
 * 关键：面板的**视觉样式必须写在基础规则里**，不许只写在 @media 里 ——
 * rental 2026-12-02 把 .dialog-panel 塞进 @media (max-width: 767px)，
 * 结果桌面端弹窗完全透明、背后卡片直接透出（.agents/memory/modal-style-not-in-media-query.md）。
 * 媒体查询里只允许出现「仅桌面才需要」的差异（宽度、居中、间距放大）。
 */
.af-overlay {
  --af-surface: #fff;
  --af-text: #1f2937;
  --af-muted: #6b7280;
  --af-border: #e5e7eb;
  --af-primary: #2563eb;
  --af-on-primary: #fff;
  --af-danger: #dc2626;
  --af-overlay: rgba(15, 23, 42, .5);
  --af-radius: 16px;
  --af-shadow: 0 24px 60px rgba(15, 23, 42, .24);
  position: fixed;
  inset: 0;
  z-index: 1200;
  display: flex;
  align-items: flex-end;
  justify-content: center;
  padding: 0;
  background: var(--af-overlay);
}
.af-panel {
  position: relative;
  width: 100%;
  /* 不透明：弹窗必须完全遮住背后内容 */
  background: var(--af-surface);
  color: var(--af-text);
  border-radius: 20px 20px 0 0;
  padding: 14px 14px calc(12px + env(safe-area-inset-bottom));
  box-shadow: var(--af-shadow);
  /* 一屏装下：超出直接不允许多行滚动条出现 */
  max-height: 88dvh;
}
.af-head { display: flex; align-items: flex-start; gap: 10px; }
.af-title { flex: 1 1 auto; min-width: 0; margin: 0; font-size: 15px; font-weight: 700; overflow-wrap: anywhere; }
.af-message {
  margin: 8px 0 0;
  font-size: 13px;
  line-height: 1.6;
  color: var(--af-muted);
  white-space: pre-line;
  /* 长文本可换行：错误原文常带长串英文与路径，不许撑破弹窗 */
  overflow-wrap: anywhere;
}
.af-actions { display: flex; gap: 8px; margin-top: 14px; }
.af-btn {
  flex: 1 1 0;
  min-width: 0;
  min-height: 36px;
  padding: 8px 12px;
  border: 1px solid var(--af-border);
  border-radius: 10px;
  background: var(--af-surface);
  color: var(--af-text);
  font-size: 13px;
  font-weight: 600;
  line-height: 1.3;
  cursor: pointer;
}
.af-btn-primary { border-color: var(--af-primary); background: var(--af-primary); color: var(--af-on-primary); }
.af-btn-danger { border-color: var(--af-danger); background: var(--af-danger); color: var(--af-on-primary); }
.af-icon-btn {
  flex: 0 0 auto;
  /* 纯图标按钮热区 >= 40px（手机端硬下限，视觉可以小、热区不能小） */
  min-height: 40px;
  min-width: 40px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  margin: -8px -8px 0 0;
  border: 0;
  border-radius: 50%;
  background: transparent;
  color: var(--af-muted);
  cursor: pointer;
}
.af-icon-btn svg { width: 18px; height: 18px; }
@media (min-width: 640px) {
  .af-overlay { align-items: center; padding: 16px; }
  .af-panel { max-width: 380px; border-radius: var(--af-radius); padding: 16px; }
  .af-title { font-size: 16px; }
  .af-btn { min-height: 40px; }
}
.af-confirm-enter-active, .af-confirm-leave-active { transition: opacity .18s ease; }
.af-confirm-enter-active .af-panel, .af-confirm-leave-active .af-panel { transition: transform .24s cubic-bezier(.32,.72,0,1); }
.af-confirm-enter-from, .af-confirm-leave-to { opacity: 0; }
.af-confirm-enter-from .af-panel, .af-confirm-leave-to .af-panel { transform: translateY(100%); }
@media (min-width: 640px) {
  .af-confirm-enter-from .af-panel, .af-confirm-leave-to .af-panel { transform: scale(.96) translateY(6px); }
}
</style>
