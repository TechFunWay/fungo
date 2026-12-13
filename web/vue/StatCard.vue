<!--
  Fungo 前端模板 · StatCard.vue（指标卡）

  这是什么：
  总览页的一格指标：图标 + 标签 + 数值 + 辅助说明/趋势。
  数值用 tabular-nums，右对齐不跳动；趋势只用文字与方向箭头，不堆装饰。

  复制到哪：
  <应用>/web/src/components/StatCard.vue。

  依赖：
  - 只依赖 vue；
  - CSS 变量：--af-surface --af-text --af-muted --af-border --af-primary
    --af-success --af-danger --af-warn --af-radius --af-shadow。
-->
<template>
  <section class="af-stat">
    <div class="af-stat__head">
      <span class="af-stat__label">{{ label }}</span>
      <span v-if="$slots.icon" class="af-stat__icon" aria-hidden="true"><slot name="icon" /></span>
    </div>
    <div class="af-stat__value-row">
      <strong class="af-stat__value">{{ value }}</strong>
      <span v-if="unit" class="af-stat__unit">{{ unit }}</span>
    </div>
    <div class="af-stat__foot">
      <span
        v-if="trend !== undefined && trend !== null"
        class="af-stat__trend"
        :class="trendClass"
      >{{ trendText }}</span>
      <span v-if="hint" class="af-stat__hint">{{ hint }}</span>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed } from 'vue'

const props = withDefaults(defineProps<{
  label: string
  value: string | number
  unit?: string
  hint?: string
  trend?: number
  trendLabel?: string
  invertTrend?: boolean
}>(), {
  unit: '',
  hint: '',
  trendLabel: '',
  invertTrend: false,
})

const trendText = computed(() => {
  const n = Number(props.trend ?? 0)
  const arrow = n > 0 ? '↑' : n < 0 ? '↓' : '→'
  const label = props.trendLabel || `${Math.abs(n)}%`
  return `${arrow} ${label}`
})

const trendClass = computed(() => {
  const n = Number(props.trend ?? 0)
  if (n === 0) return 'is-flat'
  const positive = props.invertTrend ? n < 0 : n > 0
  return positive ? 'is-up' : 'is-down'
})
</script>

<style scoped>
.af-stat {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: 16px 18px;
  border: 1px solid var(--af-border, #e2e8f0);
  border-radius: var(--af-radius, 14px);
  background: var(--af-surface, #fff);
  box-shadow: var(--af-shadow, 0 1px 2px rgba(15, 23, 42, 0.04));
  min-width: 0;
}
.af-stat__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}
.af-stat__label {
  font-size: 12px;
  color: var(--af-muted, #64748b);
  letter-spacing: 0.02em;
}
.af-stat__icon {
  display: inline-flex;
  width: 28px;
  height: 28px;
  align-items: center;
  justify-content: center;
  border-radius: 9px;
  color: var(--af-primary, #4f46e5);
  background: var(--af-brand-soft, rgba(79, 70, 229, 0.08));
}
.af-stat__icon :deep(svg) { width: 16px; height: 16px; }
.af-stat__value-row {
  display: flex;
  align-items: baseline;
  gap: 4px;
  min-width: 0;
}
.af-stat__value {
  font-size: clamp(20px, 1.7vw, 24px);
  line-height: 1.2;
  font-weight: 650;
  letter-spacing: -0.01em;
  color: var(--af-text, #0f172a);
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}
.af-stat__unit {
  font-size: 12px;
  color: var(--af-muted, #64748b);
}
.af-stat__foot {
  display: flex;
  align-items: center;
  gap: 8px;
  min-height: 16px;
  font-size: 12px;
  color: var(--af-muted, #64748b);
}
.af-stat__trend { font-weight: 600; font-variant-numeric: tabular-nums; }
.af-stat__trend.is-up { color: var(--af-success, #15803d); }
.af-stat__trend.is-down { color: var(--af-danger, #b91c1c); }
.af-stat__trend.is-flat { color: var(--af-muted, #64748b); }
</style>
