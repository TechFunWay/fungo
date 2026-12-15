<!--
  Fungo 前端模板 · CaptchaField.vue（图形验证码）

  这是什么：
  图形验证码输入行：左侧输入框、右侧验证码图片（点击换一张），
  配套 core/captcha 的 POST /api/captcha/image 与业务提交时的 Verify。

  复制到哪：
  <应用>/web/src/components/CaptchaField.vue。

  用法：
    <FormField label="验证码" required>
      <CaptchaField v-model="form.code" v-model:captcha-id="form.captchaId" scene="login" />
    </FormField>
    // 提交时把 captchaId 与 code 一起交给后端，由业务 handler 调 captcha.Verify。

  依赖：
  - 只依赖 vue；
  - 默认同源 fetch + Cookie；JWT 应用传 request 覆盖鉴权头；
  - 默认 apiBase 由 ../utils/api-base.js 按 import.meta.env.BASE_URL 推导（复制本组件时一并复制
    web/api-base.js 到 web/src/utils/api-base.js）；
  - CSS 变量：--af-surface --af-text --af-muted --af-border --af-primary
    --af-error --af-radius。

  验收点：
  1. 375 宽输入框与图片同一行不溢出，输入框字号 16px；
  2. 点击图片或「换一张」会重新请求并清空已输入的码；
  3. 请求失败时显示错误文案，图片区有占位，不白屏。
-->
<template>
  <div class="af-captcha">
    <input
      class="af-captcha-input"
      :value="modelValue"
      type="text"
      inputmode="text"
      autocomplete="off"
      :maxlength="maxlength"
      placeholder="输入验证码"
      :aria-invalid="!!error"
      @input="onInput"
    />
    <button type="button" class="af-captcha-image" :disabled="loading" aria-label="刷新验证码" @click="refresh">
      <img v-if="image" :src="image" alt="验证码" />
      <span v-else class="af-captcha-placeholder">{{ loading ? '加载中…' : '点击刷新' }}</span>
    </button>
  </div>
  <p v-if="error" class="af-captcha-error">{{ error }}</p>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { resolveApiBase } from '../utils/api-base.js'

const props = withDefaults(defineProps<{
  modelValue?: string
  captchaId?: number
  scene: string
  maxlength?: number
  apiBase?: string
  request?: (path: string, init?: RequestInit) => Promise<unknown>
}>(), {
  modelValue: '',
  captchaId: 0,
  maxlength: 6,
  apiBase: resolveApiBase({ baseUrl: import.meta.env.BASE_URL }),
  request: undefined,
})

const emit = defineEmits<{
  'update:modelValue': [value: string]
  'update:captchaId': [value: number]
}>()

const image = ref('')
const loading = ref(false)
const error = ref('')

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

async function refresh() {
  if (loading.value) return
  loading.value = true
  error.value = ''
  try {
    const data = await api<{ id: number; image: string }>('/captcha/image', {
      method: 'POST',
      body: JSON.stringify({ scene: props.scene }),
    })
    image.value = data?.image || ''
    emit('update:captchaId', data?.id || 0)
    emit('update:modelValue', '')
  } catch (err) {
    image.value = ''
    error.value = err instanceof Error ? err.message : '验证码加载失败'
  } finally {
    loading.value = false
  }
}

function onInput(event: Event) {
  emit('update:modelValue', (event.target as HTMLInputElement).value.trim())
}

onMounted(refresh)
defineExpose({ refresh })
</script>

<style scoped>
.af-captcha {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}
.af-captcha-input {
  flex: 1 1 auto;
  min-width: 0;
  height: 40px;
  padding: 0 10px;
  border: 1px solid var(--af-border, #cbd5e1);
  border-radius: var(--af-radius, 10px);
  background: var(--af-surface, #fff);
  color: var(--af-text, #0f172a);
  font-size: 16px;
  letter-spacing: 0.08em;
  outline: 0;
}
.af-captcha-input:focus {
  border-color: var(--af-primary, #4f46e5);
  box-shadow: 0 0 0 3px color-mix(in srgb, var(--af-primary, #4f46e5) 16%, transparent);
}
.af-captcha-image {
  flex: 0 0 auto;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 112px;
  height: 40px;
  padding: 0;
  border: 1px solid var(--af-border, #cbd5e1);
  border-radius: var(--af-radius, 10px);
  background: var(--af-surface, #fff);
  overflow: hidden;
  cursor: pointer;
}
.af-captcha-image img { width: 100%; height: 100%; object-fit: cover; display: block; }
.af-captcha-placeholder { font-size: 12px; color: var(--af-muted, #64748b); }
.af-captcha-image:disabled { cursor: wait; opacity: .7; }
.af-captcha-error { margin: 4px 0 0; color: var(--af-error, #dc2626); font-size: 12px; }
@media (max-width: 639px) {
  .af-captcha-image { width: 96px; height: 38px; }
  .af-captcha-input { height: 38px; }
}
</style>
