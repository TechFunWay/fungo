<!--
  Fungo 前端模板 · FormField.vue（表单行）

  这是什么：
  表单项的统一外壳：标签（必填星号）+ 控件插槽 + 提示 + 错误文案。
  让输入框、选择器、日期控件共用同一套间距、字号与错误态位置。

  复制到哪：
  <应用>/web/src/components/FormField.vue。

  依赖：
  - 只依赖 vue；
  - CSS 变量：--af-text --af-muted --af-border --af-error。
-->
<template>
  <div class="af-field" :class="{ 'has-error': !!error }">
    <label v-if="label" class="af-field__label" :for="htmlFor">
      {{ label }}
      <span v-if="required" class="af-field__required" aria-hidden="true">*</span>
    </label>
    <div class="af-field__control">
      <slot />
    </div>
    <p v-if="error" class="af-field__error" role="alert">{{ error }}</p>
    <p v-else-if="hint" class="af-field__hint">{{ hint }}</p>
  </div>
</template>

<script setup lang="ts">
withDefaults(defineProps<{
  label?: string
  htmlFor?: string
  required?: boolean
  hint?: string
  error?: string
}>(), {
  label: '',
  htmlFor: '',
  required: false,
  hint: '',
  error: '',
})
</script>

<style scoped>
.af-field {
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
}
.af-field__label {
  font-size: 13px;
  font-weight: 550;
  color: var(--af-text, #0f172a);
  line-height: 1.4;
}
.af-field__required {
  margin-left: 2px;
  color: var(--af-error, #dc2626);
}
.af-field__control { min-width: 0; }
.af-field__hint,
.af-field__error {
  margin: 0;
  font-size: 12px;
  line-height: 1.5;
}
.af-field__hint { color: var(--af-muted, #64748b); }
.af-field__error { color: var(--af-error, #dc2626); }
</style>
