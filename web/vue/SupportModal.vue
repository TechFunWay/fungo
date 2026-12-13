<!--
  Fungo 前端模板 · SupportModal.vue（「支持作者」赞赏弹窗）

  这是什么：
  全应用统一的「支持作者」弹窗，按 2026-12-09 用户定稿的文案与一屏要求做，
  并消费底座 web/support-policy.js 的频次策略（哪个版本弹过、是否永久已支持）。
  规范出处：父仓库 .agents/memory/support-modal-one-screen.md 与技能 mobile-ui
  的「弹窗（含「支持作者」赞赏弹窗）一屏展示规范」。

  复制到哪：
  1. <应用>/web/src/components/SupportModal.vue
  2. 底座 web/support-policy.js 复制成 <应用>/web/src/utils/support-policy.js
     （下面 import 路径按这个约定写；如果放别处，改这一行）

  与两家的差异：
  - 文案与尺寸取 rental 最终版（用户 2026-12-09 确认「现在可以了」的模板）：
    标题「你觉得它值多少？」、说明「按你认可的价值支持，不支持也不影响使用，全凭自愿。」、
    二维码 200px、容器 max-w-[320px]、说明与匿名计数各压成单行小字；
  - 频次策略取底座 support-policy.js：永久「已支持」与「当前版本已提示」分离，
    暂不支持/关闭只记当前版本，升级后可再自动提示一次（rental 自己散在 store 里，这里统一）；
  - medcare 版的「金额弹窗」在这里压成同一面板内的第二步，不再叠第二层弹窗，
    保证 375x667 一屏装下（medcare 原来两层弹层会顶掉一屏要求）。

  依赖：
  - vue（Teleport/Transition 内置）+ web/support-policy.js 的 createSupportPromptPolicy；
  - 上报接口由调用方实现：监听 @support 事件，内部去 POST /api/donate/support；
    失败时把 errorText 写回来（本组件不猜业务码，也不许用原生弹窗报错）。
  - CSS 变量：--af-surface --af-text --af-muted --af-border --af-primary --af-on-primary --af-brand-soft。

  验收点：
  1. 375x667：整弹窗 <= 92dvh（实测约 405px），「暂不支持 / 已支持」第一屏可见，弹窗内不许滚动；
  2. 说明与匿名计数各占一行（whitespace-nowrap 等效：white-space: nowrap + 溢出省略），不换行不撑高；
  3. 二维码 200x200，带 width/height 属性防加载跳动；
  4. 横幅按钮文案只写「支持作者」，弹窗里不许出现「随心支持」这类淡化价值的措辞；
  5. 同一版本自动提示只弹一次；点过「已支持」后升级不再自动弹；
  6. 对外更新日志不写本功能（父仓库口径：changelog-exclude-support-author.md）。
-->
<template>
  <Teleport to="body">
    <Transition name="af-support">
      <div v-if="modelValue" class="af-mask" @click.self="dismiss">
        <section class="af-card" role="dialog" aria-modal="true" aria-label="支持作者">
          <button type="button" class="af-icon-btn af-close" aria-label="关闭" @click="dismiss">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
              <path stroke-linecap="round" d="M6 18 18 6M6 6l12 12" />
            </svg>
          </button>

          <div v-if="!amountStep">
            <div class="af-heart" aria-hidden="true">
              <svg viewBox="0 0 24 24" fill="currentColor"><path d="M12 21.35l-1.45-1.32C5.4 15.36 2 12.28 2 8.5 2 5.42 4.42 3 7.5 3c1.74 0 3.41.81 4.5 2.09C13.09 3.81 14.76 3 16.5 3 19.58 3 22 5.42 22 8.5c0 3.78-3.4 6.86-8.55 11.54L12 21.35z"/></svg>
            </div>
            <h3 class="af-title">你觉得它值多少？</h3>
            <p class="af-desc">按你认可的价值支持，<b>不支持也不影响使用，全凭自愿</b>。</p>

            <img
              class="af-qr"
              :src="qrSrc"
              alt="微信赞赏码"
              width="200"
              height="200"
              loading="lazy"
              @click="zoom = true"
            />
            <p class="af-qr-tip">微信扫码赞赏 · 点按放大</p>
            <p class="af-note">已支付可点「已支持」发送一次匿名计数（与支付记录无关）</p>
            <p v-if="errorText" class="af-error">{{ errorText }}</p>

            <div class="af-actions">
              <button type="button" class="af-btn" :disabled="sending" @click="dismiss">暂不支持</button>
              <button type="button" class="af-btn af-btn-primary" :disabled="sending" @click="amountStep = true">已支持</button>
            </div>
          </div>

          <!-- 第二步：金额只是自愿统计，不做支付核验；同一面板内切换，不再叠一层弹窗 -->
          <div v-else>
            <h3 class="af-title">填写赞赏金额</h3>
            <p class="af-desc">金额仅用于自愿统计，不做支付核验。</p>
            <div class="af-chips">
              <button
                v-for="preset in presets"
                :key="preset"
                type="button"
                class="af-chip"
                :class="{ active: amount === preset }"
                @click="pick(preset)"
              >{{ preset }} 元</button>
            </div>
            <label class="af-field">
              <span class="af-field-label">其他金额</span>
              <input v-model.number="custom" class="af-input" type="number" min="0" step="1" placeholder="元" @input="amount = 0" />
            </label>
            <p v-if="errorText" class="af-error">{{ errorText }}</p>
            <div class="af-actions">
              <button type="button" class="af-btn" :disabled="sending" @click="back">返回</button>
              <button type="button" class="af-btn af-btn-primary" :disabled="sending" @click="confirm">确定</button>
            </div>
          </div>
        </section>
      </div>
    </Transition>

    <!-- 收款码放大：手机可长按保存或转发，避免在 200px 小图上扫码 -->
    <div v-if="zoom" class="af-zoom" @click.self="zoom = false">
      <img class="af-zoom-img" :src="qrSrc" alt="微信赞赏码放大图" />
      <p class="af-zoom-tip">长按图片可保存或转发，再用微信扫一扫</p>
    </div>
  </Teleport>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { createSupportPromptPolicy } from '../utils/support-policy'

const props = withDefaults(defineProps<{
  modelValue: boolean
  /** 赞赏码图片（各应用自带静态资源，本模板不内置图片） */
  qrSrc: string
  /** 命名空间用的应用 ID，与后端 app_id / 包名一致，如 techfunway-rental */
  appID: string
  /** 当前应用版本，用于「同一版本只自动提示一次」 */
  version?: string
  /** 旧版 localStorage 里的 supported_version，存在时迁移成永久已支持 */
  legacySupportedVersion?: string | null
}>(), {
  version: '',
  legacySupportedVersion: null,
})

const emit = defineEmits<{
  (e: 'update:modelValue', value: boolean): void
  /** 用户点了「已支持」并填了金额：调用方去 POST /api/donate/support */
  (e: 'support', amount: number): void
  (e: 'shown', source: 'auto' | 'manual'): void
}>()

const policy = createSupportPromptPolicy({
  appID: props.appID,
  legacy: { supportedVersion: props.legacySupportedVersion },
})

const amountStep = ref(false)
const custom = ref<number | ''>('')
const amount = ref(0)
const zoom = ref(false)
const sending = ref(false)
const errorText = ref('')
const presets = [6, 12, 30, 68, 88, 128] as const
// 上报结果由调用方回调；万一调用方漏了，超时后恢复按钮，避免永久卡在「发送中」。
let sendingTimer: ReturnType<typeof setTimeout> | null = null

const show = computed(() => props.modelValue)

function dismiss() {
  // 关闭与「暂不支持」同义：只记当前版本已提示，升级后仍可再自动弹一次。
  policy.dismiss(props.version)
  errorText.value = ''
  amountStep.value = false
  zoom.value = false
  emit('update:modelValue', false)
}

function pick(preset: number) {
  amount.value = preset
  custom.value = ''
}

function back() {
  if (sending.value) return
  amountStep.value = false
}

function confirm() {
  if (sending.value) return
  // 「其他金额」必须优先于预设：只认 amount 会让手填金额永远提交 0。
  const typed = Number(custom.value)
  const value = Number.isFinite(typed) && typed > 0 ? typed : Number(amount.value) || 0
  sending.value = true
  errorText.value = ''
  if (sendingTimer) clearTimeout(sendingTimer)
  sendingTimer = setTimeout(() => {
    sending.value = false
    errorText.value = '发送超时，请稍后重试'
  }, 8000)
  emit('support', value)
}

function stopSendingTimer() {
  if (sendingTimer) {
    clearTimeout(sendingTimer)
    sendingTimer = null
  }
}

/** 调用方上报失败时把中文文案写回来（不许在这里 throw，也不许用原生弹窗）。 */
function reportFailure(message: string) {
  stopSendingTimer()
  errorText.value = String(message || '').trim() || '发送失败，请稍后重试'
  sending.value = false
}

/** 上报成功后调用：打永久「已支持」标记并收起。 */
function reportSuccess() {
  stopSendingTimer()
  policy.markSupported()
  sending.value = false
  errorText.value = ''
  amountStep.value = false
  emit('update:modelValue', false)
}

defineExpose({ reportFailure, reportSuccess, markSending: () => { sending.value = true } })

// 自动提示也会把 modelValue 置真，不能把它再记成一次「手动打开」。
let autoOpening = false
watch(show, (open) => {
  if (open && !autoOpening) emit('shown', 'manual')
  autoOpening = false
})

/**
 * 自动提示：仅在「当前版本没提示过、且没永久已支持」时打开，
 * 打开时立刻记一次已提示，避免用户不关就反复弹。
 */
onMounted(() => {
  if (!props.version) return
  if (!policy.shouldAutoPrompt(props.version)) return
  policy.markAutoShown(props.version)
  autoOpening = true
  emit('shown', 'auto')
  emit('update:modelValue', true)
})
</script>

<style scoped>
/* 基础规则给全部视觉；媒体查询只放手机端差异（桌面弹窗透明事故的教训）。 */
.af-mask {
  --af-surface: #fff;
  --af-text: #1f2937;
  --af-muted: #6b7280;
  --af-border: #e5e7eb;
  --af-primary: #e11d48;
  --af-on-primary: #fff;
  --af-brand-soft: rgba(225, 29, 72, .1);
  position: fixed;
  inset: 0;
  z-index: 1300;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 16px;
  background: rgba(15, 23, 42, .5);
}
.af-card {
  position: relative;
  width: 100%;
  max-width: 320px;
  padding: 16px 16px 12px;
  border-radius: 18px;
  background: var(--af-surface);
  color: var(--af-text);
  text-align: center;
  box-shadow: 0 24px 60px rgba(15, 23, 42, .26);
}
.af-close { position: absolute; top: 6px; right: 6px; }
.af-heart { width: 40px; height: 40px; margin: 0 auto 6px; border-radius: 12px; display: grid; place-items: center; background: var(--af-brand-soft); color: var(--af-primary); }
.af-heart svg { width: 22px; height: 22px; }
.af-title { margin: 0 0 4px; font-size: 15px; font-weight: 700; }
.af-desc {
  margin: 0 0 8px;
  font-size: 10px;
  line-height: 1rem;
  color: var(--af-muted);
  /* 定稿要求：手机端说明压成单行小字，不换行不撑高 */
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.af-qr { display: block; width: 200px; height: 200px; max-width: 100%; margin: 6px auto 2px; padding: 6px; border: 1px solid var(--af-border); border-radius: 10px; background: #fff; }
.af-qr-tip { margin: 0; font-size: 10px; color: var(--af-muted); }
.af-note {
  margin: 6px 0 0;
  font-size: 9px;
  line-height: .75rem;
  color: var(--af-muted);
  opacity: .85;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}
.af-error { margin: 6px 0 0; font-size: 11px; color: #b91c1c; overflow-wrap: anywhere; }
.af-actions { display: flex; gap: 10px; margin-top: 12px; }
.af-btn {
  flex: 1 1 0;
  min-width: 0;
  min-height: 36px;
  padding: 6px 12px;
  border: 1px solid var(--af-border);
  border-radius: 10px;
  background: var(--af-surface);
  color: var(--af-muted);
  font-size: 13px;
  font-weight: 600;
  cursor: pointer;
}
.af-btn-primary { border-color: var(--af-primary); background: var(--af-primary); color: var(--af-on-primary); }
.af-btn:disabled { opacity: .55; cursor: progress; }
.af-icon-btn {
  min-height: 40px;
  min-width: 40px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border: 0;
  border-radius: 50%;
  background: transparent;
  color: var(--af-muted);
  cursor: pointer;
}
.af-icon-btn svg { width: 16px; height: 16px; }
.af-chips { display: flex; flex-wrap: wrap; gap: 6px; justify-content: center; margin: 8px 0 10px; }
.af-chip {
  min-height: 34px;
  padding: 6px 12px;
  border: 1px solid var(--af-border);
  border-radius: 999px;
  background: transparent;
  color: var(--af-text);
  font-size: 13px;
  cursor: pointer;
}
.af-chip.active { border-color: var(--af-primary); background: var(--af-brand-soft); color: var(--af-primary); font-weight: 700; }
.af-field { display: flex; align-items: center; gap: 8px; justify-content: center; }
.af-field-label { font-size: 12px; color: var(--af-muted); }
.af-input {
  width: 96px;
  min-height: 40px;
  padding: 8px 10px;
  border: 1px solid var(--af-border);
  border-radius: 10px;
  background: var(--af-surface);
  color: var(--af-text);
  /* 输入框字号 >= 16px：iOS 聚焦不放大整页 */
  font-size: 16px;
  text-align: center;
}
.af-zoom {
  position: fixed;
  inset: 0;
  z-index: 1500;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 12px;
  padding: 16px;
  background: rgba(0, 0, 0, .82);
}
.af-zoom-img { width: 100%; max-width: 420px; border-radius: 12px; background: #fff; padding: 12px; }
.af-zoom-tip { margin: 0; font-size: 12px; color: rgba(255, 255, 255, .85); }
@media (min-width: 640px) {
  .af-card { padding: 20px 20px 16px; }
  .af-desc { font-size: 12px; line-height: 1.25rem; white-space: normal; }
  .af-note { font-size: 11px; line-height: 1rem; white-space: normal; }
  .af-btn { min-height: 40px; }
}
.af-support-enter-active, .af-support-leave-active { transition: opacity .18s ease; }
.af-support-enter-from, .af-support-leave-to { opacity: 0; }
</style>
