<!--
  Fungo 前端模板 · OtpField.vue（邮箱/短信验证码）

  这是什么：
  验证码输入 + 「获取验证码」按钮 + 倒计时。配套 core/captcha 的
  POST /api/captcha/otp 与业务提交时的 VerifyOTP。

  复制到哪：
  <应用>/web/src/components/OtpField.vue。

  用法：
    <FormField label="邮箱验证码" required>
      <OtpField v-model="form.code" scene="reset" :target="form.email" />
    </FormField>

  依赖：
  - 只依赖 vue；
  - 默认同源 fetch + Cookie；JWT 应用传 request 覆盖鉴权头；
  - 默认 apiBase 由 ../utils/api-base.js 按 import.meta.env.BASE_URL 推导（复制本组件时一并复制
    web/api-base.js 到 web/src/utils/api-base.js）；
  - CSS 变量：--af-surface --af-text --af-muted --af-border --af-primary
    --af-error --af-radius。

  验收点：
  1. 375 宽输入框与按钮同一行，不横向溢出；输入框字号 16px；
  2. 点击后进入 60 秒倒计时，倒计时期间按钮禁用；target 变化时重置；
  3. 发送失败显示后端文案，不把验证码写进控制台或页面。
-->
<template>
  <div class="af-otp">
    <input
      class="af-otp-input"
      :value="modelValue"
      type="text"
      inputmode="numeric"
      autocomplete="one-time-code"
      :maxlength="length"
      placeholder="输入验证码"
      :aria-invalid="!!error"
      @input="onInput"
    />
    <button
      type="button"
      class="af-otp-send"
      :disabled="sending || countdown > 0 || !target"
      @click="send"
    >
      {{ buttonText }}
    </button>
  </div>
  <p v-if="error" class="af-otp-error">{{ error }}</p>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { resolveApiBase } from '../utils/api-base.js'

const props = withDefaults(defineProps<{
  modelValue?: string
  scene: string
  target: string
  length?: number
  cooldown?: number
  apiBase?: string
  request?: (path: string, init?: RequestInit) => Promise<unknown>
}>(), {
  modelValue: '',
  length: 6,
  cooldown: 60,
  apiBase: resolveApiBase({ baseUrl: import.meta.env.BASE_URL }),
  request: undefined,
})

const emit = defineEmits<{
  'update:modelValue': [value: string]
}>()

const sending = ref(false)
const countdown = ref(0)
const error = ref('')
let timer: ReturnType<typeof setInterval> | undefined

const buttonText = computed(() => {
  if (sending.value) return '发送中…'
  if (countdown.value > 0) return `${countdown.value} 秒后重发`
  return '获取验证码'
})

async function api<T = unknown>(path: string, init: RequestInit = {}): Promise<T> {
  if (props.request) return props.request(path, init) as Promise<T>
  const headers: Record<string, string> = { 'Content-Type': 'application/json' }
  Object.assign(headers, (init.headers as Record<string, string> | undefined) || {})
  const response = await fetch(props.apiBase + path, {
    credentials: 'same-origin',
    ...init,
    headers,
  })
  const body = await response.json().catch(() => null) as { code?: number; message?: string; data?: unknown } | null
  if (!response.ok || !body || (body.code !== undefined && body.code !== 0)) {
    throw new Error(body?.message || `请求失败（${response.status}）`)
  }
  return body.data as T
}

async function send() {
  if (sending.value || countdown.value > 0 || !props.target) return
  sending.value = true
  error.value = ''
  try {
    await api('/captcha/otp', {
      method: 'POST',
      body: JSON.stringify({ scene: props.scene, target: props.target }),
    })
    startCountdown()
  } catch (err) {
    error.value = err instanceof Error ? err.message : '验证码发送失败'
  } finally {
    sending.value = false
  }
}

function startCountdown() {
  stopTimer()
  countdown.value = Math.max(1, props.cooldown)
  timer = setInterval(() => {
    countdown.value -= 1
    if (countdown.value <= 0) stopTimer()
  }, 1000)
}

function stopTimer() {
  if (timer) {
    clearInterval(timer)
    timer = undefined
  }
}

function onInput(event: Event) {
  const value = (event.target as HTMLInputElement).value.replace(/\D/g, '').slice(0, props.length)
  emit('update:modelValue', value)
}

watch(() => props.target, () => {
  stopTimer()
  countdown.value = 0
  error.value = ''
})

onBeforeUnmount(stopTimer)
</script>

<style scoped>
.af-otp {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}
.af-otp-input {
  flex: 1 1 auto;
  min-width: 0;
  height: 40px;
  padding: 0 10px;
  border: 1px solid var(--af-border, #cbd5e1);
  border-radius: var(--af-radius, 10px);
  background: var(--af-surface, #fff);
  color: var(--af-text, #0f172a);
  font-size: 16px;
  letter-spacing: 0.18em;
  outline: 0;
}
.af-otp-input:focus {
  border-color: var(--af-primary, #4f46e5);
  box-shadow: 0 0 0 3px color-mix(in srgb, var(--af-primary, #4f46e5) 16%, transparent);
}
.af-otp-send {
  flex: 0 0 auto;
  min-height: 40px;
  padding: 0 12px;
  border: 1px solid var(--af-border, #cbd5e1);
  border-radius: var(--af-radius, 10px);
  background: var(--af-surface, #fff);
  color: var(--af-primary, #4f46e5);
  font-size: 12.5px;
  font-weight: 600;
  white-space: nowrap;
  cursor: pointer;
}
.af-otp-send:disabled { color: var(--af-muted, #94a3b8); cursor: not-allowed; }
.af-otp-error { margin: 4px 0 0; color: var(--af-error, #dc2626); font-size: 12px; }
@media (max-width: 639px) {
  .af-otp-input { height: 38px; }
  .af-otp-send { min-height: 38px; padding: 0 10px; font-size: 12px; }
}
</style>
