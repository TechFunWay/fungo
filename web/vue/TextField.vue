<!--
  Fungo 前端模板 · TextField.vue（文本输入）

  这是什么：
  单行文本输入的统一外观：16px 字号（手机聚焦不放大）、错误态、前后缀插槽、可选清空。
  与 FormField 搭配使用；密码、邮箱、数字等只换 type/inputmode。

  复制到哪：
  <应用>/web/src/components/TextField.vue。

  依赖：
  - 只依赖 vue；
  - CSS 变量：--af-input --af-surface --af-text --af-muted --af-border
    --af-primary --af-error --af-radius。
-->
<template>
  <div class="af-input-wrap" :class="{ 'is-error': !!error, 'is-disabled': disabled }">
    <span v-if="$slots.prefix" class="af-input-affix"><slot name="prefix" /></span>
    <input
      :id="id"
      class="af-input"
      :type="type"
      :value="modelValue"
      :placeholder="placeholder"
      :disabled="disabled"
      :readonly="readonly"
      :autocomplete="autocomplete"
      :inputmode="inputmode"
      :maxlength="maxlength"
      :aria-invalid="!!error"
      @input="onInput"
      @keydown.enter="$emit('enter', $event)"
      @blur="$emit('blur', $event)"
    />
    <button
      v-if="clearable && String(modelValue ?? '') !== '' && !disabled && !readonly"
      type="button"
      class="af-input-clear"
      aria-label="清空"
      @click="clear"
    >
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
        <path stroke-linecap="round" d="M6 6l12 12M18 6 6 18" />
      </svg>
    </button>
    <span v-if="$slots.suffix" class="af-input-affix"><slot name="suffix" /></span>
  </div>
</template>

<script setup lang="ts">
withDefaults(defineProps<{
  modelValue?: string | number
  id?: string
  type?: string
  placeholder?: string
  disabled?: boolean
  readonly?: boolean
  clearable?: boolean
  error?: string
  autocomplete?: string
  inputmode?: 'text' | 'numeric' | 'decimal' | 'email' | 'tel' | 'search' | 'url' | 'none'
  maxlength?: number
}>(), {
  modelValue: '',
  id: '',
  type: 'text',
  placeholder: '',
  disabled: false,
  readonly: false,
  clearable: false,
  error: '',
  autocomplete: 'off',
  inputmode: 'text',
  maxlength: undefined,
})

const emit = defineEmits<{
  'update:modelValue': [value: string]
  enter: [event: KeyboardEvent]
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
.af-input-wrap {
  display: flex;
  align-items: center;
  gap: 6px;
  min-height: 40px;
  padding: 0 10px;
  border: 1px solid var(--af-border, #cbd5e1);
  border-radius: var(--af-radius, 10px);
  background: var(--af-input, var(--af-surface, #fff));
  transition: border-color 0.15s ease, box-shadow 0.15s ease;
}
.af-input-wrap:focus-within {
  border-color: var(--af-primary, #4f46e5);
  box-shadow: 0 0 0 3px color-mix(in srgb, var(--af-primary, #4f46e5) 16%, transparent);
}
.af-input-wrap.is-error {
  border-color: var(--af-error, #dc2626);
}
.af-input-wrap.is-error:focus-within {
  box-shadow: 0 0 0 3px color-mix(in srgb, var(--af-error, #dc2626) 14%, transparent);
}
.af-input-wrap.is-disabled { opacity: 0.6; }
.af-input {
  flex: 1;
  min-width: 0;
  height: 38px;
  border: 0;
  outline: 0;
  background: transparent;
  color: var(--af-text, #0f172a);
  font-size: 16px;
  line-height: 1.4;
}
.af-input::placeholder { color: var(--af-muted, #94a3b8); }
.af-input-affix {
  display: inline-flex;
  align-items: center;
  color: var(--af-muted, #64748b);
  font-size: 13px;
  flex-shrink: 0;
}
.af-input-affix :deep(svg) { width: 16px; height: 16px; }
.af-input-clear {
  position: relative;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 22px;
  height: 22px;
  padding: 0;
  border: 0;
  border-radius: 999px;
  background: transparent;
  color: var(--af-muted, #94a3b8);
  cursor: pointer;
}
/* 纯图标按钮视觉 22px，用伪元素把可点热区外扩到 40px（mobile-ui 硬下限）。 */
.af-input-clear::after { content: ""; position: absolute; inset: -9px; }
.af-input-clear:hover { background: rgba(100, 116, 139, 0.12); }
.af-input-clear svg { width: 13px; height: 13px; }
</style>
