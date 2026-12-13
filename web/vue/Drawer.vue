<!--
  Fungo 前端模板 · Drawer.vue（侧边抽屉）

  这是什么：
  桌面从右侧滑出的详情/筛选抽屉，手机端自动改为底部 sheet。
  与 Modal 的分工：Modal 用于「必须先处理完」的表单与确认；Drawer 用于
  「边看列表边看详情」的辅助面板，不遮挡整页、不打断当前操作。

  复制到哪：
  <应用>/web/src/components/Drawer.vue。

  用法：
    <Drawer v-model="open" title="筛选" size="sm">
      <FilterForm />
      <template #footer>
        <button type="button" @click="reset">重置</button>
        <button type="button" class="primary" @click="apply">应用</button>
      </template>
    </Drawer>

  依赖：
  - 只依赖 vue；自带滚动锁，不依赖 utils/scroll-lock；
  - CSS 变量：--af-surface --af-text --af-muted --af-border --af-radius
    --af-shadow --af-overlay。

  验收点：
  1. 375x667：抽屉贴底、高度 <= 85dvh，内容只在 body 区滚动，无横向滚动；
  2. 1280 桌面：面板不透明、有 1px 边框、从右侧滑出，宽度按 size 生效；
  3. closable=false 时点遮罩与 Esc 都不能关闭；
  4. 多个浮层叠开时滚动锁只生效一次，全部关闭后页面恢复滚动。
-->
<template>
  <Teleport to="body">
    <Transition name="af-drawer">
      <div v-if="modelValue" class="af-drawer-shell">
        <div class="af-drawer-mask" @click.self="close"></div>
        <section
          class="af-drawer-panel"
          :class="['af-drawer-panel--' + size, 'af-drawer-panel--' + side]"
          role="dialog"
          aria-modal="true"
          :aria-label="title || '抽屉'"
        >
          <header v-if="title || closable" class="af-drawer-head">
            <div class="af-drawer-head-main">
              <h3 class="af-drawer-title">{{ title }}</h3>
              <p v-if="description" class="af-drawer-desc">{{ description }}</p>
            </div>
            <button
              v-if="closable"
              type="button"
              class="af-drawer-close"
              aria-label="关闭"
              @click="close"
            >
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
                <path stroke-linecap="round" d="M6 18 18 6M6 6l12 12" />
              </svg>
            </button>
          </header>
          <div class="af-drawer-body">
            <slot />
          </div>
          <footer v-if="$slots.footer" class="af-drawer-foot">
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
  size?: 'sm' | 'md' | 'lg'
  side?: 'right' | 'left'
  closable?: boolean
}>(), {
  title: '',
  description: '',
  size: 'md',
  side: 'right',
  closable: true,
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

/* 与 Modal/ConfirmDialog 同一套滚动锁计数，多个浮层只锁一次。 */
let holding = 0
function lock() {
  if (typeof document === 'undefined' || holding > 0) return
  holding = 1
  const count = Number((globalThis as any).__AF_OVERLAY_LOCK__ || 0) + 1
  ;(globalThis as any).__AF_OVERLAY_LOCK__ = count
  if (count > 1) return
  const body = document.body
  body.dataset.afScrollPrev = body.style.overflow || ''
  body.style.overflow = 'hidden'
}
function unlock() {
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
/* 基础规则给全部视觉（桌面与手机都有），媒体查询只放「仅手机」差异。 */
.af-drawer-shell {
  --af-surface: #fff;
  --af-text: #0f172a;
  --af-muted: #64748b;
  --af-border: #e2e8f0;
  --af-radius: 16px;
  --af-shadow: -24px 0 60px rgba(15, 23, 42, .22);
  --af-overlay: rgba(15, 23, 42, .45);
  position: fixed;
  inset: 0;
  z-index: 1250;
  display: flex;
  justify-content: flex-end;
}
.af-drawer-mask { position: absolute; inset: 0; background: var(--af-overlay); }
.af-drawer-panel {
  position: relative;
  display: flex;
  flex-direction: column;
  width: min(420px, 100%);
  height: 100%;
  max-height: 100dvh;
  background: var(--af-surface);
  color: var(--af-text);
  border-left: 1px solid var(--af-border);
  box-shadow: var(--af-shadow);
}
.af-drawer-panel--sm { width: min(320px, 100%); }
.af-drawer-panel--lg { width: min(560px, 100%); }
.af-drawer-panel--left {
  margin-right: auto;
  border-left: 0;
  border-right: 1px solid var(--af-border);
  --af-shadow: 24px 0 60px rgba(15, 23, 42, .22);
}
.af-drawer-head {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 14px 16px 10px;
  border-bottom: 1px solid var(--af-border);
}
.af-drawer-head-main { flex: 1; min-width: 0; }
.af-drawer-title { margin: 0; font-size: 16px; font-weight: 700; overflow-wrap: anywhere; }
.af-drawer-desc { margin: 4px 0 0; font-size: 12px; line-height: 1.5; color: var(--af-muted); overflow-wrap: anywhere; }
.af-drawer-body {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  -webkit-overflow-scrolling: touch;
  padding: 14px 16px;
  font-size: 13px;
  line-height: 1.6;
}
.af-drawer-foot {
  flex: 0 0 auto;
  display: flex;
  flex-wrap: wrap;
  justify-content: flex-end;
  gap: 8px;
  padding: 10px 16px calc(10px + env(safe-area-inset-bottom));
  border-top: 1px solid var(--af-border);
}
.af-drawer-close {
  flex: 0 0 auto;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 40px;
  height: 40px;
  margin: -8px -8px 0 0;
  border: 0;
  border-radius: 50%;
  background: transparent;
  color: var(--af-muted);
  cursor: pointer;
}
.af-drawer-close svg { width: 18px; height: 18px; }
@media (max-width: 639px) {
  .af-drawer-shell { align-items: flex-end; justify-content: center; }
  .af-drawer-panel,
  .af-drawer-panel--sm,
  .af-drawer-panel--md,
  .af-drawer-panel--lg {
    width: 100%;
    height: auto;
    max-height: 85dvh;
    border-left: 0;
    border-right: 0;
    border-top: 1px solid var(--af-border);
    border-radius: 20px 20px 0 0;
    --af-shadow: 0 -24px 60px rgba(15, 23, 42, .24);
  }
}
.af-drawer-enter-active, .af-drawer-leave-active { transition: opacity .2s ease; }
.af-drawer-enter-active .af-drawer-panel, .af-drawer-leave-active .af-drawer-panel { transition: transform .26s cubic-bezier(.32,.72,0,1); }
.af-drawer-enter-from, .af-drawer-leave-to { opacity: 0; }
.af-drawer-enter-from .af-drawer-panel--right, .af-drawer-leave-to .af-drawer-panel--right { transform: translateX(100%); }
.af-drawer-enter-from .af-drawer-panel--left, .af-drawer-leave-to .af-drawer-panel--left { transform: translateX(-100%); }
@media (max-width: 639px) {
  .af-drawer-enter-from .af-drawer-panel, .af-drawer-leave-to .af-drawer-panel { transform: translateY(100%); }
}
</style>
