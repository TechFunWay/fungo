<!--
  Fungo 前端模板 · CapsMatrix.vue（能力矩阵）

  这是什么：
  把 core/authz 的模块清单渲染成「按模块分组 + 勾选」的权限面板，
  一块矩阵在组织权限上限、部门、岗位、成员单独权限里反复用，只留这一份实现。
  配套接口：GET /api/orgs/:spaceId/permissions 或 GET /api/iam/permissions。

  复制到哪：
  <应用>/web/src/components/CapsMatrix.vue（UserPermission.vue / OrgPermission.vue 都依赖它）。

  用法：
    <CapsMatrix v-model="selected" :modules="modules" />
    <CapsMatrix :model-value="selected" :modules="modules" disabled />   // 只读
  v-model 是能力键数组（string[]），与后端 caps 字段同形，省掉来回转换。

  依赖：
  - 只依赖 vue；
  - CSS 变量：--af-border --af-surface --af-text --af-muted --af-primary
    --af-page --af-radius（都有兜底色值，弹窗里直接用也成立）。

  验收点：
  1. 1280 桌面：两列排布，模块内勾选互不影响；
  2. 375 手机：单列，勾选框热区 >=40px，无横向滚动；
  3. 只读（disabled）时「全选」按钮与勾选框都不可操作；
  4. 模块清单为空时给一句可执行的说明，而不是空白。
-->
<template>
  <div class="af-caps">
    <p v-if="!modules.length" class="af-caps__empty">
      应用还没有登记能力矩阵，先完成 authz.New(...) 与 iam.Configure。
    </p>
    <div v-else class="af-caps__grid">
      <section v-for="module in modules" :key="module.module" class="af-caps__module">
        <header class="af-caps__head">
          <div class="af-caps__title">
            <strong>{{ module.label }}</strong>
            <span v-if="module.hint" class="af-caps__hint">{{ module.hint }}</span>
          </div>
          <button
            v-if="!disabled"
            type="button"
            class="af-caps__all"
            @click="toggleModule(module)"
          >{{ allSelected(module) ? '取消全选' : '全选' }}</button>
        </header>
        <div class="af-caps__list">
          <label
            v-for="action in module.actions"
            :key="action.key"
            class="af-caps__item"
            :class="{ 'is-disabled': disabled }"
          >
            <input
              type="checkbox"
              :checked="isOn(action.key)"
              :disabled="disabled"
              @change="toggle(action.key)"
            />
            <span>{{ action.label }}</span>
          </label>
        </div>
      </section>
    </div>
  </div>
</template>

<script setup lang="ts">
export interface CapsAction {
  key: string
  action: string
  label: string
}

export interface CapsModule {
  module: string
  label: string
  hint?: string
  actions: CapsAction[]
}

const props = withDefaults(defineProps<{
  modules: CapsModule[]
  modelValue: string[]
  disabled?: boolean
}>(), {
  disabled: false,
})

const emit = defineEmits<{
  'update:modelValue': [value: string[]]
}>()

function isOn(key: string) {
  return props.modelValue.includes(key)
}

function allSelected(module: CapsModule) {
  return module.actions.length > 0 && module.actions.every((action) => isOn(action.key))
}

function toggle(key: string) {
  if (props.disabled) return
  const next = props.modelValue.includes(key)
    ? props.modelValue.filter((item) => item !== key)
    : [...props.modelValue, key]
  emit('update:modelValue', next)
}

function toggleModule(module: CapsModule) {
  if (props.disabled) return
  const keys = module.actions.map((action) => action.key)
  const rest = props.modelValue.filter((item) => !keys.includes(item))
  emit('update:modelValue', allSelected(module) ? rest : [...rest, ...keys])
}
</script>

<style scoped>
.af-caps {
  --af-border: #e2e8f0;
  --af-surface: #fff;
  --af-text: #0f172a;
  --af-muted: #64748b;
  --af-primary: #4f46e5;
  --af-page: #f1f5f9;
  --af-radius: 12px;
  min-width: 0;
  color: var(--af-text);
}
.af-caps__empty {
  margin: 0;
  color: var(--af-muted);
  font-size: 12.5px;
  line-height: 1.6;
}
.af-caps__grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px;
}
.af-caps__module {
  min-width: 0;
  padding: 10px 12px;
  border: 1px solid var(--af-border);
  border-radius: var(--af-radius);
  background: var(--af-surface);
}
.af-caps__head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 8px;
  margin-bottom: 6px;
}
.af-caps__title { min-width: 0; }
.af-caps__title strong { font-size: 13px; }
.af-caps__hint {
  display: block;
  margin-top: 2px;
  color: var(--af-muted);
  font-size: 12px;
  line-height: 1.5;
}
.af-caps__all {
  flex: 0 0 auto;
  min-height: 28px;
  padding: 0 6px;
  border: 0;
  border-radius: 6px;
  background: transparent;
  color: var(--af-primary);
  font-size: 12px;
  font-weight: 600;
  cursor: pointer;
}
.af-caps__all:hover { background: color-mix(in srgb, var(--af-primary) 8%, transparent); }
.af-caps__list { display: grid; gap: 2px; }
.af-caps__item {
  display: flex;
  align-items: center;
  gap: 8px;
  min-height: 32px;
  padding: 2px 4px;
  border-radius: 8px;
  font-size: 13px;
  cursor: pointer;
}
.af-caps__item:hover { background: var(--af-page); }
.af-caps__item.is-disabled { cursor: default; opacity: 0.72; }
.af-caps__item input {
  flex: 0 0 auto;
  width: 18px;
  height: 18px;
  accent-color: var(--af-primary);
}
.af-caps__all:focus-visible,
.af-caps__item input:focus-visible { outline: 2px solid var(--af-primary); outline-offset: 2px; }

@media (max-width: 639px) {
  .af-caps__grid { grid-template-columns: minmax(0, 1fr); gap: 8px; }
  .af-caps__module { padding: 8px 10px; }
  .af-caps__item { min-height: 40px; font-size: 12.5px; }
  .af-caps__item input { width: 17px; height: 17px; }
  .af-caps__all { min-height: 40px; padding: 0 8px; }
}
</style>
