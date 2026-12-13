<!--
  Fungo 前端模板 · DataTable.vue（数据表格 + 手机卡片）

  这是什么：
  家族列表页的统一表格：
  - 桌面：表头粘顶、行 hover、列对齐、数字列 tabular-nums、可选工具条与操作列；
  - 手机：自动切成卡片列表，每张卡片按列显示「标签 / 值」，操作区放卡片底部；
  - 加载：骨架行；空态：复用 EmptyState；
  - 列内容自定义：用 `#cell-<key>` 插槽；操作列用 `#actions` 插槽。

  复制到哪：
  <应用>/web/src/components/DataTable.vue（同时复制 EmptyState.vue）。

  用法：
    <DataTable :columns="columns" :rows="rows" row-key="id" :loading="loading">
      <template #cell-amount="{ value }">{{ formatMoney(value) }}</template>
      <template #actions="{ row }">
        <button type="button" @click="edit(row)">编辑</button>
      </template>
    </DataTable>

  依赖：
  - 只依赖 vue 与同目录 EmptyState.vue；
  - CSS 变量：--af-surface --af-page --af-text --af-muted --af-border
    --af-primary --af-radius --af-shadow。
-->
<template>
  <section class="af-table-card">
    <div v-if="$slots.toolbar" class="af-table-toolbar">
      <slot name="toolbar" />
    </div>

    <div class="af-table-scroll">
      <table v-if="!loading && rows.length" class="af-table" :class="{ 'is-dense': dense }">
        <thead :class="{ 'is-sticky': stickyHeader }">
          <tr>
            <th
              v-for="col in columns"
              :key="col.key"
              :style="{ width: col.width, textAlign: col.align || 'left' }"
              :class="col.class"
              scope="col"
            >{{ col.label }}</th>
            <th v-if="$slots.actions" class="af-th-actions" scope="col">操作</th>
          </tr>
        </thead>
        <tbody>
          <tr
            v-for="(row, index) in rows"
            :key="keyOf(row, index)"
            :class="{ 'is-clickable': clickable }"
            @click="clickable && $emit('row-click', row, index)"
          >
            <td
              v-for="col in columns"
              :key="col.key"
              :class="[col.class, { 'is-num': col.align === 'right' }]"
              :style="{ textAlign: col.align || 'left' }"
            >
              <slot :name="`cell-${col.key}`" :row="row" :value="row[col.key]" :index="index">
                {{ display(row[col.key]) }}
              </slot>
            </td>
            <td v-if="$slots.actions" class="af-td-actions" @click.stop>
              <slot name="actions" :row="row" :index="index" />
            </td>
          </tr>
        </tbody>
      </table>

      <div v-else-if="loading" class="af-skeleton" aria-busy="true" aria-live="polite">
        <div v-for="i in 5" :key="i" class="af-skeleton-row">
          <span v-for="col in columns" :key="col.key" class="af-skeleton-cell" />
        </div>
      </div>

      <EmptyState
        v-else
        :title="emptyTitle"
        :description="emptyDescription"
        icon="inbox"
      >
        <template v-if="$slots['empty-action']" #action>
          <slot name="empty-action" />
        </template>
      </EmptyState>
    </div>

    <div class="af-cards">
      <template v-if="!loading && rows.length">
        <article
          v-for="(row, index) in rows"
          :key="keyOf(row, index)"
          class="af-row-card"
          :class="{ 'is-clickable': clickable }"
          @click="clickable && $emit('row-click', row, index)"
        >
          <div
            v-for="col in columns.filter((c) => !c.hideOnMobile)"
            :key="col.key"
            class="af-row-card__line"
          >
            <span class="af-row-card__label">{{ col.label }}</span>
            <span class="af-row-card__value" :class="{ 'is-num': col.align === 'right' }">
              <slot :name="`cell-${col.key}`" :row="row" :value="row[col.key]" :index="index">
                {{ display(row[col.key]) }}
              </slot>
            </span>
          </div>
          <div v-if="$slots.actions" class="af-row-card__actions" @click.stop>
            <slot name="actions" :row="row" :index="index" />
          </div>
        </article>
      </template>
      <div v-else-if="loading" class="af-skeleton af-skeleton--cards">
        <div v-for="i in 3" :key="i" class="af-skeleton-card" />
      </div>
      <EmptyState
        v-else
        :title="emptyTitle"
        :description="emptyDescription"
        icon="inbox"
      >
        <template v-if="$slots['empty-action']" #action>
          <slot name="empty-action" />
        </template>
      </EmptyState>
    </div>

    <div v-if="$slots.footer" class="af-table-footer">
      <slot name="footer" />
    </div>
  </section>
</template>

<script setup lang="ts">
import EmptyState from './EmptyState.vue'

export interface DataTableColumn {
  key: string
  label: string
  width?: string
  align?: 'left' | 'right' | 'center'
  class?: string
  hideOnMobile?: boolean
}

const props = withDefaults(defineProps<{
  columns: DataTableColumn[]
  rows: Record<string, unknown>[]
  rowKey?: string | ((row: Record<string, unknown>, index: number) => string | number)
  loading?: boolean
  dense?: boolean
  stickyHeader?: boolean
  clickable?: boolean
  emptyTitle?: string
  emptyDescription?: string
}>(), {
  rowKey: '',
  loading: false,
  dense: false,
  stickyHeader: true,
  clickable: false,
  emptyTitle: '暂无数据',
  emptyDescription: '',
})

defineEmits<{
  'row-click': [row: Record<string, unknown>, index: number]
}>()

function keyOf(row: Record<string, unknown>, index: number): string | number {
  if (typeof props.rowKey === 'function') return props.rowKey(row, index)
  if (props.rowKey && row[props.rowKey] !== undefined) return String(row[props.rowKey])
  return index
}

function display(value: unknown): string {
  if (value === null || value === undefined || value === '') return '—'
  return String(value)
}
</script>

<style scoped>
.af-table-card {
  border: 1px solid var(--af-border, #e2e8f0);
  border-radius: var(--af-radius, 14px);
  background: var(--af-surface, #fff);
  box-shadow: var(--af-shadow, 0 1px 2px rgba(15, 23, 42, 0.04));
  overflow: hidden;
}
.af-table-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 10px 14px;
  border-bottom: 1px solid var(--af-border, #e2e8f0);
  background: var(--af-surface, #fff);
}
.af-table-scroll { overflow-x: auto; }
.af-table {
  width: 100%;
  border-collapse: separate;
  border-spacing: 0;
  font-size: 13px;
  color: var(--af-text, #0f172a);
}
.af-table th {
  padding: 10px 14px;
  border-bottom: 1px solid var(--af-border, #e2e8f0);
  background: var(--af-page, #f8fafc);
  color: var(--af-muted, #64748b);
  font-size: 12px;
  font-weight: 600;
  text-align: left;
  white-space: nowrap;
}
.af-table thead.is-sticky th { position: sticky; top: 0; z-index: 1; }
.af-table td {
  padding: 11px 14px;
  border-bottom: 1px solid var(--af-border, #e2e8f0);
  vertical-align: middle;
  overflow-wrap: anywhere;
}
.af-table tbody tr:last-child td { border-bottom: 0; }
.af-table tbody tr:hover { background: color-mix(in srgb, var(--af-primary, #4f46e5) 4%, transparent); }
.af-table.is-dense th { padding: 7px 12px; }
.af-table.is-dense td { padding: 7px 12px; }
.af-table tr.is-clickable { cursor: pointer; }
.af-table .is-num { font-variant-numeric: tabular-nums; }
.af-table th.af-th-actions, .af-table td.af-td-actions { text-align: right; white-space: nowrap; }
.af-td-actions :deep(button) { margin-left: 6px; }

.af-skeleton { padding: 12px 14px; }
.af-skeleton-row {
  display: flex;
  gap: 12px;
  padding: 10px 0;
  border-bottom: 1px solid var(--af-border, #e2e8f0);
}
.af-skeleton-row:last-child { border-bottom: 0; }
.af-skeleton-cell {
  flex: 1;
  height: 12px;
  border-radius: 6px;
  background: linear-gradient(90deg, #eef2f7 25%, #e2e8f0 37%, #eef2f7 63%);
  background-size: 400% 100%;
  animation: af-shimmer 1.4s ease infinite;
}
.af-skeleton-card {
  height: 88px;
  border-radius: 12px;
  margin-bottom: 10px;
  background: linear-gradient(90deg, #eef2f7 25%, #e2e8f0 37%, #eef2f7 63%);
  background-size: 400% 100%;
  animation: af-shimmer 1.4s ease infinite;
}
@keyframes af-shimmer {
  0% { background-position: 100% 50%; }
  100% { background-position: 0 50%; }
}

.af-cards { display: none; }
.af-row-card {
  padding: 12px 14px;
  border-bottom: 1px solid var(--af-border, #e2e8f0);
}
.af-row-card:last-child { border-bottom: 0; }
.af-row-card.is-clickable { cursor: pointer; }
.af-row-card__line {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
  padding: 3px 0;
  font-size: 13px;
}
.af-row-card__label { color: var(--af-muted, #64748b); flex-shrink: 0; }
.af-row-card__value {
  color: var(--af-text, #0f172a);
  text-align: right;
  overflow-wrap: anywhere;
}
.af-row-card__value.is-num { font-variant-numeric: tabular-nums; }
.af-row-card__actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
  margin-top: 8px;
  padding-top: 8px;
  border-top: 1px dashed var(--af-border, #e2e8f0);
}
.af-table-footer {
  padding: 10px 14px;
  border-top: 1px solid var(--af-border, #e2e8f0);
}

@media (max-width: 640px) {
  .af-table-scroll { display: none; }
  .af-cards { display: block; }
  .af-table-card { border-radius: 12px; }
}
</style>
