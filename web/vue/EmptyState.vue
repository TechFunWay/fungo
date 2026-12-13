<!--
  Fungo 前端模板 · EmptyState.vue（空态）

  这是什么：
  列表/搜索/详情没有数据时的统一空态：线性图标 + 一句标题 + 可选说明与操作。
  图标是内联 SVG（同一套线性风格），不用 emoji，避免各应用空态画风不一致。

  复制到哪：
  <应用>/web/src/components/EmptyState.vue。

  依赖：
  - 只依赖 vue；
  - CSS 变量：--af-surface --af-text --af-muted --af-border --af-primary。
-->
<template>
  <div class="af-empty" role="status">
    <svg class="af-empty__icon" viewBox="0 0 24 24" fill="none" stroke="currentColor"
      stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
      <template v-if="icon === 'search'">
        <circle cx="11" cy="11" r="6.5" />
        <path d="m16 16 4 4" />
      </template>
      <template v-else-if="icon === 'error'">
        <path d="M12 3 2.8 19.2A1.2 1.2 0 0 0 3.8 21h16.4a1.2 1.2 0 0 0 1-1.8L12 3Z" />
        <path d="M12 9v4.5" />
        <circle cx="12" cy="17" r=".6" fill="currentColor" stroke="none" />
      </template>
      <template v-else>
        <path d="M4 7.5 12 3l8 4.5v9L12 21l-8-4.5v-9Z" />
        <path d="m4 7.5 8 4.5 8-4.5M12 12v9" />
      </template>
    </svg>
    <p class="af-empty__title">{{ title }}</p>
    <p v-if="description" class="af-empty__desc">{{ description }}</p>
    <div v-if="$slots.action" class="af-empty__action">
      <slot name="action" />
    </div>
  </div>
</template>

<script setup lang="ts">
withDefaults(defineProps<{
  title?: string
  description?: string
  icon?: 'inbox' | 'search' | 'error'
}>(), {
  title: '暂无数据',
  description: '',
  icon: 'inbox',
})
</script>

<style scoped>
.af-empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  padding: 40px 20px;
  text-align: center;
  color: var(--af-muted, #64748b);
}
.af-empty__icon {
  width: 40px;
  height: 40px;
  color: var(--af-muted, #94a3b8);
  opacity: 0.85;
}
.af-empty__title {
  margin: 0;
  font-size: 14px;
  font-weight: 600;
  color: var(--af-text, #0f172a);
}
.af-empty__desc {
  margin: 0;
  max-width: 46ch;
  font-size: 13px;
  line-height: 1.6;
}
.af-empty__action { margin-top: 6px; }
</style>
