<!--
  Fungo 前端模板 · Pagination.vue（分页）

  这是什么：
  列表分页条：上一页/下一页、页码（带省略号）、可选每页条数与总数。
  手机端只保留上一页/下一页与「第 x / y 页」，不把页码挤成两行。

  复制到哪：
  <应用>/web/src/components/Pagination.vue。

  依赖：
  - 只依赖 vue；
  - CSS 变量：--af-surface --af-text --af-muted --af-border --af-primary
    --af-on-primary --af-radius。
-->
<template>
  <nav class="af-pagination" aria-label="分页">
    <div class="af-pagination__summary">
      <span v-if="showTotal">共 {{ total }} 条</span>
      <label v-if="showSize" class="af-pagination__size">
        每页
        <select :value="pageSize" @change="onSizeChange">
          <option v-for="size in pageSizes" :key="size" :value="size">{{ size }}</option>
        </select>
        条
      </label>
    </div>

    <div class="af-pagination__pages">
      <button type="button" class="af-page-btn af-page-btn--arrow" :disabled="page <= 1"
        aria-label="上一页" @click="go(page - 1)">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"
          stroke-linecap="round" aria-hidden="true"><path d="m15 6-6 6 6 6" /></svg>
      </button>

      <template v-for="(item, index) in pageItems" :key="`${item}-${index}`">
        <span v-if="item === -1" class="af-page-ellipsis" aria-hidden="true">…</span>
        <button
          v-else
          type="button"
          class="af-page-btn"
          :class="{ 'is-active': item === page }"
          :aria-current="item === page ? 'page' : undefined"
          @click="go(item)"
        >{{ item }}</button>
      </template>

      <span class="af-page-mobile">第 {{ page }} / {{ pageCount }} 页</span>

      <button type="button" class="af-page-btn af-page-btn--arrow" :disabled="page >= pageCount"
        aria-label="下一页" @click="go(page + 1)">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"
          stroke-linecap="round" aria-hidden="true"><path d="m9 6 6 6-6 6" /></svg>
      </button>
    </div>
  </nav>
</template>

<script setup lang="ts">
import { computed } from 'vue'

const props = withDefaults(defineProps<{
  page: number
  pageSize: number
  total: number
  pageSizes?: number[]
  showSize?: boolean
  showTotal?: boolean
}>(), {
  pageSizes: () => [10, 20, 50, 100],
  showSize: true,
  showTotal: true,
})

const emit = defineEmits<{
  'update:page': [value: number]
  'update:pageSize': [value: number]
}>()

const pageCount = computed(() => Math.max(1, Math.ceil(props.total / Math.max(1, props.pageSize))))

const pageItems = computed<number[]>(() => {
  const count = pageCount.value
  const current = Math.min(Math.max(1, props.page), count)
  if (count <= 7) return Array.from({ length: count }, (_, i) => i + 1)
  const items: number[] = [1]
  const start = Math.max(2, current - 1)
  const end = Math.min(count - 1, current + 1)
  if (start > 2) items.push(-1)
  for (let i = start; i <= end; i++) items.push(i)
  if (end < count - 1) items.push(-1)
  items.push(count)
  return items
})

function go(target: number) {
  const next = Math.min(Math.max(1, target), pageCount.value)
  if (next !== props.page) emit('update:page', next)
}

function onSizeChange(event: Event) {
  const size = Number((event.target as HTMLSelectElement).value)
  if (size > 0 && size !== props.pageSize) {
    emit('update:pageSize', size)
    emit('update:page', 1)
  }
}
</script>

<style scoped>
.af-pagination {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  flex-wrap: wrap;
  padding-top: 12px;
  font-size: 12px;
  color: var(--af-muted, #64748b);
}
.af-pagination__summary {
  display: flex;
  align-items: center;
  gap: 12px;
}
.af-pagination__size { display: inline-flex; align-items: center; gap: 4px; }
.af-pagination__size select {
  height: 28px;
  padding: 0 4px;
  border: 1px solid var(--af-border, #e2e8f0);
  border-radius: 7px;
  background: var(--af-surface, #fff);
  color: var(--af-text, #0f172a);
  font-size: 12px;
}
.af-pagination__pages {
  display: flex;
  align-items: center;
  gap: 4px;
}
.af-page-btn {
  min-width: 30px;
  height: 30px;
  padding: 0 7px;
  border: 1px solid var(--af-border, #e2e8f0);
  border-radius: 8px;
  background: var(--af-surface, #fff);
  color: var(--af-text, #0f172a);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
  cursor: pointer;
  transition: border-color 0.15s ease, background 0.15s ease;
}
.af-page-btn:hover:not(:disabled) { border-color: var(--af-primary, #4f46e5); }
.af-page-btn:disabled { opacity: 0.45; cursor: not-allowed; }
.af-page-btn.is-active {
  border-color: var(--af-primary, #4f46e5);
  background: var(--af-primary, #4f46e5);
  color: var(--af-on-primary, #fff);
}
.af-page-btn--arrow { display: inline-flex; align-items: center; justify-content: center; padding: 0; }
.af-page-btn--arrow { position: relative; }
/* 纯图标翻页按钮视觉 30px，热区外扩到 40px。 */
.af-page-btn--arrow::after { content: ""; position: absolute; inset: -5px; }
.af-page-btn--arrow svg { width: 15px; height: 15px; }
.af-page-ellipsis { padding: 0 2px; color: var(--af-muted, #94a3b8); }
.af-page-mobile { display: none; font-variant-numeric: tabular-nums; }
@media (max-width: 640px) {
  .af-pagination { justify-content: center; }
  .af-pagination__summary { width: 100%; justify-content: center; }
  .af-pagination__pages .af-page-btn:not(.af-page-btn--arrow),
  .af-pagination__pages .af-page-ellipsis { display: none; }
  .af-page-mobile { display: inline; }
}
</style>
