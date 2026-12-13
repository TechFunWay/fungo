<!--
  Fungo 前端模板 · SelectField.vue（下拉选择）

  这是什么：
  单选下拉的统一外观。选项数量不多时用原生 select（手机自带选择器、可用键盘）；
  需要搜索/远程加载时再换成应用自己的组合框，本模板不硬塞。

  复制到哪：
  <应用>/web/src/components/SelectField.vue。

  依赖：
  - 只依赖 vue；
  - CSS 变量：--af-input --af-surface --af-text --af-muted --af-border
    --af-primary --af-error --af-radius。
-->
<template>
  <div class="af-select-wrap" :class="{ 'is-error': !!error, 'is-disabled': disabled }">
    <select
      :id="id"
      class="af-select"
      :value="modelValue"
      :disabled="disabled"
      :aria-invalid="!!error"
      @change="onChange"
    >
      <option v-if="placeholder" value="">{{ placeholder }}</option>
      <option
        v-for="opt in options"
        :key="String(opt.value)"
        :value="opt.value"
        :disabled="opt.disabled"
      >{{ opt.label }}</option>
    </select>
    <svg class="af-select__chevron" viewBox="0 0 24 24" fill="none" stroke="currentColor"
      stroke-width="2" stroke-linecap="round" aria-hidden="true">
      <path d="m6 9 6 6 6-6" />
    </svg>
  </div>
</template>

<script setup lang="ts">
export interface SelectOption {
  value: string | number
  label: string
  disabled?: boolean
}

withDefaults(defineProps<{
  modelValue?: string | number
  id?: string
  options: SelectOption[]
  placeholder?: string
  disabled?: boolean
  error?: string
}>(), {
  modelValue: '',
  id: '',
  placeholder: '',
  disabled: false,
  error: '',
})

const emit = defineEmits<{
  'update:modelValue': [value: string]
}>()

function onChange(event: Event) {
  emit('update:modelValue', (event.target as HTMLSelectElement).value)
}
</script>

<style scoped>
.af-select-wrap {
  position: relative;
  display: flex;
  align-items: center;
  min-height: 40px;
  border: 1px solid var(--af-border, #cbd5e1);
  border-radius: var(--af-radius, 10px);
  background: var(--af-input, var(--af-surface, #fff));
  transition: border-color 0.15s ease, box-shadow 0.15s ease;
}
.af-select-wrap:focus-within {
  border-color: var(--af-primary, #4f46e5);
  box-shadow: 0 0 0 3px color-mix(in srgb, var(--af-primary, #4f46e5) 16%, transparent);
}
.af-select-wrap.is-error { border-color: var(--af-error, #dc2626); }
.af-select-wrap.is-disabled { opacity: 0.6; }
.af-select {
  appearance: none;
  width: 100%;
  height: 38px;
  padding: 0 34px 0 10px;
  border: 0;
  outline: 0;
  background: transparent;
  color: var(--af-text, #0f172a);
  font-size: 16px;
  line-height: 1.4;
  cursor: pointer;
}
.af-select:disabled { cursor: not-allowed; }
.af-select__chevron {
  position: absolute;
  right: 10px;
  width: 15px;
  height: 15px;
  color: var(--af-muted, #64748b);
  pointer-events: none;
}
</style>
