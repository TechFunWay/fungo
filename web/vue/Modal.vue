<!--
  AppForge 前端模板 · Modal.vue（通用弹窗外壳）

  这是什么：
  表单/详情类弹窗的通用外壳，替代原生 prompt() 与「自己每页写一个 fixed div」。
  父仓库硬约束：需要输入的交互一律用 Modal 表单，不许用 prompt() 顶替
  （.agents/memory/no-native-dialogs.md）。

  复制到哪：
  <应用>/web/src/components/Modal.vue。

  合并了哪两家：
  - rental components/Modal.vue：v-model、closable（强制引导时不给叉叉）、wide 宽版、
    footer 插槽、底部滑入 / 桌面缩放动画、遮罩 @click.self 挂法（拖选误关坑）、滚动锁；
  - medcare 的 sheet 风格（sheet-head / sheet-foot）：本模板把「顶部标题 + 底部按钮条」的
    结构统一进 default/footer 插槽，桌面居中卡片、手机贴底 sheet 两种形态一套代码；
  这里额外补：详情列有边框与左右内边距、长文本 break-words、弹窗面板背景强制不透明、
  媒体查询里只写「桌面才需要」的差异（吸取 2026-12-02 桌面弹窗透明事故）。

  依赖：
  - 只依赖 vue；自带滚动锁，不依赖 utils/scroll-lock；
  - CSS 变量：--af-surface --af-text --af-muted --af-border --af-radius --af-shadow --af-overlay。
  - 用法建议与 web/control-sizes.js 的 CONTROL_SIZES.dialog 对齐（max-w-[320px] 那一档给赞赏弹窗用，
    普通表单弹窗用 size="md"）。

  验收点：
  1. 375x667：弹窗高度 <= 92dvh（理想 <= 80dvh），内容超出只允许 body 区滚动，
     footer 与右上角关闭始终可见；无横向滚动（scrollWidth <= clientWidth）；
  2. 1280 桌面：面板必须不透明（计算背景 alpha = 1）、有 1px 边框；把样式只写在媒体查询里 = 回归；
  3. 详情表格里长文本要换行（overflow-wrap: anywhere），列间有边框与左右内边距，不许贴在一起；
  4. closable=false 时点遮罩与按 Esc 都不能关闭。
-->
<template>
  <Teleport to="body">
    <Transition name="af-modal">
      <!-- 关闭只挂在遮罩上：挂在面板或外层 shell 时，输入框里按下鼠标拖选、松手落在遮罩上，
           浏览器会把 click 派发到公共祖先，@click.self 命中就误关弹窗（rental issue #6 实录） -->
      <div v-if="modelValue" class="af-shell">
        <div class="af-mask" @click.self="close"></div>
        <section
          class="af-panel"
          :class="['af-panel--' + size, sheetOnMobile ? 'af-panel--sheet' : '']"
          role="dialog"
          aria-modal="true"
          :aria-label="title || '对话框'"
        >
          <header v-if="title || closable" class="af-head">
            <div class="af-head-main">
              <h3 class="af-title">{{ title }}</h3>
              <p v-if="description" class="af-desc">{{ description }}</p>
            </div>
            <button
              v-if="closable"
              type="button"
              class="af-icon-btn"
              aria-label="关闭"
              @click="close"
            >
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
                <path stroke-linecap="round" d="M6 18 18 6M6 6l12 12" />
              </svg>
            </button>
          </header>

          <div class="af-body">
            <slot />
          </div>

          <footer v-if="$slots.footer" class="af-foot">
            <slot name="footer" />
          </footer>
        </section>
      </div>
    </Transition>
  </Teleport>
</template>

<script setup lang="ts">
import { onBeforeUnmount, watch } from 'vue'

const props = withDefaults(defineProps<{
  modelValue: boolean
  title?: string
  description?: string
  /**
   * small 给「支持作者」这类必须一屏装下的窄弹窗；
   * md 是默认表单弹窗；lg 给明细表这类本身就宽的内容。
   */
  size?: 'small' | 'md' | 'lg'
  /** 关掉一切被动关闭（遮罩 / Esc），用于强制引导。注意必须给默认值 true，否则 Boolean casting 会把未传当 false。 */
  closable?: boolean
  /** 手机端是否贴底滑出（bottom sheet）；关掉则一律居中卡片。 */
  sheetOnMobile?: boolean
}>(), {
  title: '',
  description: '',
  size: 'md',
  closable: true,
  sheetOnMobile: true,
})

const emit = defineEmits<{
  (e: 'update:modelValue', value: boolean): void
  (e: 'close'): void
}>()

function close() {
  if (!props.closable) return
  emit('update:modelValue', false)
  emit('close')
}

/* 滚动锁：与 ConfirmDialog 同一套计数口径，多个浮层叠开只解锁一次。 */
let holding = 0
const lock = () => {
  if (typeof document === 'undefined' || holding > 0) return
  holding = 1
  const count = Number((globalThis as any).__AF_OVERLAY_LOCK__ || 0) + 1
  ;(globalThis as any).__AF_OVERLAY_LOCK__ = count
  if (count > 1) return
  const body = document.body
  body.dataset.afScrollPrev = body.style.overflow || ''
  body.style.overflow = 'hidden'
}
const unlock = () => {
  if (typeof document === 'undefined' || holding === 0) return
  holding = 0
  const count = Math.max(0, Number((globalThis as any).__AF_OVERLAY_LOCK__ || 0) - 1)
  ;(globalThis as any).__AF_OVERLAY_LOCK__ = count
  if (count > 0) return
  const body = document.body
  body.style.overflow = body.dataset.afScrollPrev || ''
  delete body.dataset.afScrollPrev
}

watch(() => props.modelValue, (open) => (open ? lock() : unlock()))
onBeforeUnmount(() => unlock())

if (typeof document !== 'undefined') {
  const onKey = (event: KeyboardEvent) => {
    if (event.key === 'Escape' && props.modelValue) close()
  }
  document.addEventListener('keydown', onKey)
  onBeforeUnmount(() => document.removeEventListener('keydown', onKey))
}
</script>

<style scoped>
/*
 * 基础规则负责全部视觉（桌面 + 手机都要有），媒体查询只放大桌面尺寸。
 * 反面教训：rental 把面板背景写进 @media (max-width: 767px)，桌面端弹窗完全透明（2026-12-02）。
 */
.af-shell {
  --af-surface: #fff;
  --af-text: #1f2937;
  --af-muted: #6b7280;
  --af-border: #e5e7eb;
  --af-radius: 18px;
  --af-shadow: 0 24px 60px rgba(15, 23, 42, .24);
  --af-overlay: rgba(15, 23, 42, .5);
  position: fixed;
  inset: 0;
  z-index: 1200;
  display: flex;
  align-items: flex-end;
  justify-content: center;
}
.af-mask { position: absolute; inset: 0; background: var(--af-overlay); }
.af-panel {
  position: relative;
  display: flex;
  flex-direction: column;
  width: 100%;
  max-height: 92dvh;
  /* 不透明 + 边框：浮层必须完全遮挡背后内容，玻璃拟态不许用在这里 */
  background: var(--af-surface);
  color: var(--af-text);
  border: 1px solid var(--af-border);
  border-bottom: 0;
  border-radius: 20px 20px 0 0;
  box-shadow: var(--af-shadow);
}
.af-head {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 12px 12px 0;
  flex: 0 0 auto;
}
.af-head-main { flex: 1 1 auto; min-width: 0; }
.af-title { margin: 0; font-size: 15px; font-weight: 700; overflow-wrap: anywhere; }
.af-desc { margin: 4px 0 0; font-size: 12px; line-height: 1.5; color: var(--af-muted); overflow-wrap: anywhere; }
.af-body {
  flex: 1 1 auto;
  min-height: 0;
  overflow-y: auto;
  -webkit-overflow-scrolling: touch;
  padding: 10px 12px 12px;
  font-size: 13px;
  line-height: 1.6;
}
/* 详情类内容常见坑：项目名与说明贴在一起。这里给表格统一加边框与左右内边距 + 长文本换行。 */
.af-body :deep(table) { width: 100%; border-collapse: collapse; }
.af-body :deep(th),
.af-body :deep(td) {
  border: 1px solid var(--af-border);
  padding: 6px 8px;
  text-align: left;
  vertical-align: top;
  overflow-wrap: anywhere;
}
.af-body :deep(th) { color: var(--af-muted); font-weight: 600; }
.af-foot {
  flex: 0 0 auto;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: flex-end;
  gap: 8px;
  padding: 10px 12px calc(10px + env(safe-area-inset-bottom));
  border-top: 1px solid var(--af-border);
}
.af-icon-btn {
  flex: 0 0 auto;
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
.af-panel--small { max-width: 320px; }
@media (min-width: 640px) {
  .af-shell { align-items: center; padding: 16px; }
  .af-panel {
    border-bottom: 1px solid var(--af-border);
    border-radius: var(--af-radius);
    max-height: 90vh;
  }
  .af-panel--md { max-width: 560px; }
  .af-panel--lg { max-width: 960px; }
  .af-panel--small { max-width: 320px; }
  .af-head, .af-body, .af-foot { padding-left: 16px; padding-right: 16px; }
  .af-title { font-size: 16px; }
}
@media (max-width: 639px) {
  /* 非 sheet 形态（如全屏表单）改成上贴边卡片，仍不引入横向溢出 */
  .af-panel--sheet.af-panel { border-radius: 20px 20px 0 0; }
  .af-panel:not(.af-panel--sheet) { border-radius: 0; max-height: 100dvh; }
}
.af-modal-enter-active, .af-modal-leave-active { transition: opacity .2s ease; }
.af-modal-enter-active .af-panel, .af-modal-leave-active .af-panel { transition: transform .26s cubic-bezier(.32,.72,0,1); }
.af-modal-enter-from, .af-modal-leave-to { opacity: 0; }
.af-modal-enter-from .af-panel, .af-modal-leave-to .af-panel { transform: translateY(100%); }
@media (min-width: 640px) {
  .af-modal-enter-from .af-panel, .af-modal-leave-to .af-panel { transform: scale(.96); }
}
</style>
