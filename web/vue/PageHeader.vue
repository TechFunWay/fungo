<!--
  Fungo 前端模板 · PageHeader.vue（页面头）

  这是什么：
  统一的页面标题区：标题 + 说明 + 右侧操作 + 可选元信息。
  替代各应用自己写的一行 h1 + 说明 + 按钮，保证标题层级、间距与按钮位置一致。

  复制到哪：
  <应用>/web/src/components/PageHeader.vue。

  依赖：
  - 只依赖 vue；
  - CSS 变量：--af-text --af-muted --af-border（都有兜底色值）。
-->
<template>
  <header class="af-page-header">
    <div class="af-page-header__main">
      <div class="af-page-header__title-row">
        <h1 class="af-page-header__title">{{ title }}</h1>
        <slot name="badge" />
      </div>
      <p v-if="description" class="af-page-header__desc">{{ description }}</p>
      <div v-if="$slots.meta" class="af-page-header__meta">
        <slot name="meta" />
      </div>
    </div>
    <div v-if="$slots.actions" class="af-page-header__actions">
      <slot name="actions" />
    </div>
  </header>
</template>

<script setup lang="ts">
withDefaults(defineProps<{
  title: string
  description?: string
}>(), { description: '' })
</script>

<style scoped>
.af-page-header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 16px;
  padding-bottom: 14px;
  border-bottom: 1px solid var(--af-border, #e2e8f0);
}
.af-page-header__main { min-width: 0; }
.af-page-header__title-row {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
}
.af-page-header__title {
  margin: 0;
  font-size: 20px;
  line-height: 1.3;
  font-weight: 650;
  letter-spacing: 0.01em;
  color: var(--af-text, #0f172a);
  overflow-wrap: anywhere;
}
.af-page-header__desc {
  margin: 6px 0 0;
  max-width: 68ch;
  font-size: 13px;
  line-height: 1.6;
  color: var(--af-muted, #64748b);
}
.af-page-header__meta {
  margin-top: 8px;
  display: flex;
  flex-wrap: wrap;
  gap: 6px 14px;
  font-size: 12px;
  color: var(--af-muted, #64748b);
}
.af-page-header__actions {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-shrink: 0;
}
@media (max-width: 640px) {
  .af-page-header {
    flex-direction: column;
    align-items: stretch;
    gap: 10px;
    padding-bottom: 12px;
  }
  .af-page-header__title { font-size: 18px; }
  .af-page-header__actions { width: 100%; }
}
</style>
