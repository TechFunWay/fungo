<!--
  Fungo 前端模板 · TimeField.vue（时间选择）

  这是什么：
  单行时间输入的统一外观，底层用原生 <input type="time">；
  手机端调系统时间选择器，桌面端用浏览器原生控件，不引第三方库。

  复制到哪：
  <应用>/web/src/components/TimeField.vue。

  用法：
    <FormField label="提醒时间" required>
      <TimeField v-model="form.time" step="60" />
    </FormField>

  依赖：
  - 只依赖 vue；
  - CSS 变量：--af-input --af-surface --af-text --af-muted --af-border
    --af-primary --af-error --af-radius。

  验收点：
  1. 375 宽无横向滚动，字号 16px；
  2. step=1 时可选到秒，step=60 时分钟粒度；
  3. 清空后值为空串。
-->
<template>
  <div class="af-time" :class="{ 'is-error': !!error, 'is-disabled': disabled }">
    <input
      :id="id"
      class="af-time-input"
      type="time"
      :value="modelValue"
      :step="step"
      :min="min"
      :max="max"
      :disabled="disabled"
      :readonly="readonly"
      :aria-invalid="!!error"
      @input="onInput"
      @blur="$emit('blur', $event)"
    />
    <button
      v-if="clearable && modelValue && !disabled && !readonly"
      type="button"
      class="af-time-clear"
      aria-label="清空时间"
      @click="clear"
    >
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
        <path stroke-linecap="round" d="M6 6l12 12M18 6 6 18" />
      </svg>
    </button>
  </div>
</template>

<script setup lang="ts">
withDefaults(defineProps<{
  modelValue?: string
  id?: string
  /** 秒级粒度步长，默认 60（分钟）；传 1 可选到秒。 */
  step?: number
  min?: string
  max?: string
  disabled?: boolean
  readonly?: boolean
  clearable?: boolean
  error?: string
}>(), {
  modelValue: '',
  id: '',
  step: 60,
  min: '',
  max: '',
  disabled: false,
  readonly: false,
  clearable: false,
  error: '',
})

const emit = defineEmits<{
  'update:modelValue': [value: string]
  blur: [event: FocusEvent]
}>()

function onInput(event: Event) {
  emit('update:modelValue', (event.target as HTMLInputElement).value)
}

function clear() {
  emit('update:modelValue', '')
}
</script>

<style scoped>
.af-time {
  display: flex;
  align-items: center;
  gap: 6px;
  min-height: 40px;
  padding: 0 10px;
  border: 1px solid var(--af-border, #cbd5e1);
  border-radius: var(--af-radius, 10px);
  background: var(--af-input, var(--af-surface, #fff));
}
.af-time:focus-within {
  border-color: var(--af-primary, #4f46e5);
  box-shadow: 0 0 0 3px color-mix(in srgb, var(--af-primary, #4f46e5) 16%, transparent);
}
.af-time.is-error { border-color: var(--af-error, #dc2626); }
.af-time.is-disabled { opacity: 0.6; }
.af-time-input {
  flex: 1;
  min-width: 0;
  height: 38px;
  border: 0;
  outline: 0;
  background: transparent;
  color: var(--af-text, #0f172a);
  font-size: 16px;
  line-height: 1.4;
  font-variant-numeric: tabular-nums;
}
.af-time-clear {
  position: relative;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  padding: 0;
  border: 0;
  border-radius: 999px;
  background: transparent;
  color: var(--af-muted, #94a3b8);
  cursor: pointer;
}
/* 纯图标按钮视觉 24px，热区外扩到 40px。 */
.af-time-clear::after { content: ""; position: absolute; inset: -8px; }
.af-time-clear svg { width: 13px; height: 13px; }
</style>
