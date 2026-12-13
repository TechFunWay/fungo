<!--
  Fungo 前端模板 · ConfigSettings.vue（按分组渲染的配置页）

  这是什么：
  一块页同时支持两种配置源，按后端返回的分组顺序渲染分区，不再让应用硬编码
  `['场景','身份','积分',…]` 这类分组数组：
  - source="business"：GET/PUT /api/business-configs（core/businessconfig，管理员可改）；
  - source="system"  ：GET /api/configs/meta + PUT /api/configs（core/sysconfig，需要管理员）。
  后端没返回 groups 时按条目顺序就地推导，老版本底座也能用。

  复制到哪：
  <应用>/web/src/views/ConfigSettingsView.vue，并同时复制它依赖的
  PageHeader / EmptyState / TextField / SelectField / FormField（表单外壳按需）与本目录组件。
  然后在路由与侧栏里挂上这个页面（管理员可见）。

  接入：
    <ConfigSettingsView source="business" />
    <ConfigSettingsView source="system" />
    JWT 应用传 request 覆盖鉴权头即可：<ConfigSettingsView :request="myRequest" />

  支持的类型：
    text/string、switch/bool、number/int、radio/select、multiselect、json。
    业务配置的 multiselect 与 json 用「勾选组 / JSON 文本域」编辑，保存前本地先校验格式；
    json 的字段级表单需要应用自己按 options.fields 渲染，本模板只给通用文本域。

  验收点：
  1. 1440 桌面：分组标题、条目说明、控件三段式对齐；只有改动后才出现底部保存条；
  2. 375 手机：每行改为「标题+说明在上、控件在下」，保存条吸底且不遮挡最后一项；
  3. 业务配置保存走批量接口（整体成功或整体失败）；系统配置逐项保存，
     中途失败会保留剩余改动并指出是哪一项；
  4. switch 用按钮 role="switch"（不是原生 checkbox 伪装），热区 >=44px；
  5. 不出现 alert/confirm/prompt；分组为空时给可执行的空态说明。
-->
<template>
  <div class="af-cfg">
    <PageHeader :title="resolvedTitle" :description="resolvedDescription">
      <template #actions>
        <button
          type="button"
          class="af-btn"
          :disabled="loading || saving || dirtyCount > 0"
          @click="load"
        >刷新</button>
      </template>
    </PageHeader>

    <p v-if="notice" class="af-cfg-notice" :class="'is-' + notice.type" role="status">{{ notice.text }}</p>

    <div v-if="loading" class="af-cfg-skeleton" aria-busy="true" aria-live="polite">
      <span v-for="i in 4" :key="i" class="af-cfg-skeleton__bar" />
    </div>

    <EmptyState
      v-else-if="!items.length"
      title="还没有配置项"
      :description="emptyDescription"
      icon="inbox"
    />

    <template v-else>
      <section v-for="group in groupedItems" :key="group.name" class="af-cfg-group">
        <header class="af-cfg-group__head">
          <h2>{{ group.name }}</h2>
          <span class="af-cfg-group__count">{{ group.items.length }} 项</span>
        </header>

        <div v-for="item in group.items" :key="item.key" class="af-cfg-row" :class="{ 'is-dirty': isDirty(item) }">
          <div class="af-cfg-row__main">
            <div class="af-cfg-row__title">
              <span class="af-cfg-row__name">{{ item.name }}</span>
              <span v-if="isDirty(item)" class="af-cfg-dirty">已改动</span>
            </div>
            <p v-if="item.description" class="af-cfg-row__desc">{{ item.description }}</p>
            <p v-if="item.error" class="af-cfg-row__error" role="alert">{{ item.error }}</p>
          </div>

          <div class="af-cfg-row__control">
            <TextField
              v-if="item.kind === 'text'"
              v-model="item.draft"
            >
              <template v-if="item.unit" #suffix>
                <span class="af-cfg-unit">{{ item.unit }}</span>
              </template>
            </TextField>

            <TextField
              v-else-if="item.kind === 'number'"
              v-model="item.draft"
              type="number"
              inputmode="decimal"
            >
              <template v-if="item.unit" #suffix>
                <span class="af-cfg-unit">{{ item.unit }}</span>
              </template>
            </TextField>

            <button
              v-else-if="item.kind === 'switch'"
              type="button"
              class="af-switch"
              role="switch"
              :aria-checked="item.draft === 'true'"
              :aria-label="item.name"
              @click="item.draft = item.draft === 'true' ? 'false' : 'true'"
            >
              <span class="af-switch__knob" />
            </button>

            <SelectField
              v-else-if="item.kind === 'select'"
              v-model="item.draft"
              :options="item.options"
            />

            <div v-else-if="item.kind === 'multiselect'" class="af-cfg-checks">
              <label v-for="option in item.options" :key="option.value" class="af-cfg-check">
                <input
                  type="checkbox"
                  :checked="hasChoice(item, option.value)"
                  @change="toggleChoice(item, option.value)"
                />
                <span>{{ option.label }}</span>
              </label>
              <span v-if="!item.options.length" class="af-cfg-muted">没有候选项</span>
            </div>

            <textarea
              v-else
              class="af-cfg-json"
              rows="5"
              spellcheck="false"
              :aria-label="item.name"
              :value="item.draft"
              @input="onJsonInput(item, $event)"
            />
          </div>
        </div>
      </section>

      <div v-if="dirtyCount" class="af-cfg-savebar">
        <span class="af-cfg-savebar__text">{{ dirtyCount }} 项待保存</span>
        <div class="af-cfg-savebar__actions">
          <button type="button" class="af-btn" :disabled="saving" @click="discard">放弃</button>
          <button type="button" class="af-btn af-btn--primary" :disabled="saving" @click="save">
            {{ saving ? '保存中…' : '保存修改' }}
          </button>
        </div>
      </div>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import PageHeader from './PageHeader.vue'
import EmptyState from './EmptyState.vue'
import TextField from './TextField.vue'
import SelectField from './SelectField.vue'

type Source = 'business' | 'system'
type Kind = 'text' | 'switch' | 'number' | 'select' | 'multiselect' | 'json'

interface ConfigOption {
  label: string
  value: string
}

interface GroupView {
  name: string
  count: number
}

interface ConfigItem {
  key: string
  name: string
  description: string
  kind: Kind
  group: string
  /** 编辑中的规范化字符串：switch 是 "true"/"false"，multiselect/json 是 JSON 文本。 */
  draft: string
  initial: string
  options: ConfigOption[]
  unit: string
  min?: number
  max?: number
  error: string
}

interface BusinessItem {
  key: string
  name: string
  type: string
  group: string
  description: string
  value_raw: string
  options?: {
    options?: ConfigOption[]
    unit?: string
    min?: number
    max?: number
  } | null
}

interface SystemMeta {
  key: string
  type: string
  group: string
  label: string
  description: string
  value: string
  options?: string[] | null
}

const props = withDefaults(defineProps<{
  source?: Source
  apiBase?: string
  title?: string
  description?: string
  /** 自定义请求函数：入参 path + init，返回已解包的 data。JWT 应用在这里加鉴权头。 */
  request?: (path: string, init?: RequestInit) => Promise<unknown>
}>(), {
  source: 'business',
  apiBase: '/api',
  title: '',
  description: '',
  request: undefined,
})

const items = ref<ConfigItem[]>([])
const groupOrder = ref<string[]>([])
const loading = ref(true)
const saving = ref(false)
const notice = ref<{ type: 'ok' | 'error'; text: string } | null>(null)
let noticeTimer: ReturnType<typeof setTimeout> | undefined

const resolvedTitle = computed(() => props.title || (props.source === 'system' ? '系统配置' : '业务配置'))
const resolvedDescription = computed(() => {
  if (props.description) return props.description
  return props.source === 'system'
    ? '影响整个部署的配置；键、类型与分组由代码决定，这里只改值。'
    : '按分组管理应用行为；键、类型与分组由代码决定，管理员只改值。'
})
const emptyDescription = computed(() => {
  return props.source === 'system'
    ? '应用还没有注册系统配置项，先在 init() 里调用 sysconfig.RegisterConfig。'
    : '应用还没有注册业务配置项，先在 init() 里调用 businessconfig.RegisterDefaults。'
})

const dirtyItems = computed(() => items.value.filter((item) => isDirty(item)))
const dirtyCount = computed(() => dirtyItems.value.length)

/** 分组顺序以后端 groups 为准；缺失时按条目出现顺序推导，老底座也能渲染。 */
const groupedItems = computed(() => {
  const names = groupOrder.value.length
    ? [...groupOrder.value]
    : items.value.map((item) => item.group)
  for (const item of items.value) {
    if (!names.includes(item.group)) names.push(item.group)
  }
  return names
    .map((name) => ({ name, items: items.value.filter((item) => item.group === name) }))
    .filter((group) => group.items.length > 0)
})

async function api<T = unknown>(path: string, init: RequestInit = {}): Promise<T> {
  if (props.request) return props.request(path, init) as Promise<T>
  const headers: Record<string, string> = { 'Content-Type': 'application/json' }
  Object.assign(headers, (init.headers as Record<string, string> | undefined) || {})
  const response = await fetch(props.apiBase + path, {
    credentials: 'same-origin',
    ...init,
    headers,
  })
  const body = await response.json().catch(() => null) as { code?: number; message?: string; data?: unknown } | null
  if (!response.ok || !body || (body.code !== undefined && body.code !== 0)) {
    throw new Error(body?.message || `请求失败（${response.status}）`)
  }
  return body.data as T
}

function errorText(err: unknown) {
  return err instanceof Error ? err.message : String(err)
}

function showNotice(type: 'ok' | 'error', text: string) {
  notice.value = { type, text }
  if (noticeTimer) clearTimeout(noticeTimer)
  noticeTimer = setTimeout(() => { notice.value = null }, type === 'error' ? 6000 : 3000)
}

function isDirty(item: ConfigItem) {
  return item.draft !== item.initial
}

function kindOf(type: string): Kind {
  switch (type) {
    case 'switch':
    case 'bool':
      return 'switch'
    case 'number':
    case 'int':
      return 'number'
    case 'radio':
    case 'select':
      return 'select'
    case 'multiselect':
      return 'multiselect'
    case 'json':
      return 'json'
    default:
      return 'text'
  }
}

function fromBusiness(row: BusinessItem): ConfigItem {
  const options = row.options || {}
  const preset = Array.isArray(options.options) ? options.options : []
  return {
    key: row.key,
    name: row.name,
    description: row.description || '',
    kind: kindOf(row.type),
    group: row.group || '未分组',
    draft: row.value_raw,
    initial: row.value_raw,
    options: preset.map((option) => ({ label: option.label, value: String(option.value) })),
    unit: options.unit || '',
    min: typeof options.min === 'number' ? options.min : undefined,
    max: typeof options.max === 'number' ? options.max : undefined,
    error: '',
  }
}

function fromSystem(row: SystemMeta): ConfigItem {
  const preset = Array.isArray(row.options) ? row.options : []
  return {
    key: row.key,
    name: row.label || row.key,
    description: row.description || '',
    kind: kindOf(row.type),
    group: row.group || '未分组',
    draft: row.value,
    initial: row.value,
    options: preset.map((value) => ({ label: value, value })),
    unit: '',
    error: '',
  }
}

async function load() {
  loading.value = true
  try {
    if (props.source === 'system') {
      const data = await api<{ items: SystemMeta[]; groups?: GroupView[] }>('/configs/meta')
      items.value = (data?.items || []).map(fromSystem)
      groupOrder.value = (data?.groups || []).map((group) => group.name)
    } else {
      const data = await api<{ items: BusinessItem[]; groups?: GroupView[] }>('/business-configs')
      items.value = (data?.items || []).map(fromBusiness)
      groupOrder.value = (data?.groups || []).map((group) => group.name)
    }
  } catch (err) {
    items.value = []
    groupOrder.value = []
    showNotice('error', '读取配置失败：' + errorText(err))
  } finally {
    loading.value = false
  }
}

function discard() {
  for (const item of items.value) {
    item.draft = item.initial
    item.error = ''
  }
}

function hasChoice(item: ConfigItem, value: string) {
  return parseArray(item.draft).includes(value)
}

function toggleChoice(item: ConfigItem, value: string) {
  const chosen = parseArray(item.draft)
  const next = chosen.includes(value)
    ? chosen.filter((entry) => entry !== value)
    : [...chosen, value]
  item.draft = JSON.stringify(next)
  item.error = ''
}

function parseArray(raw: string): string[] {
  try {
    const parsed = JSON.parse(raw)
    return Array.isArray(parsed) ? parsed.map((entry) => String(entry)) : []
  } catch {
    return []
  }
}

function onJsonInput(item: ConfigItem, event: Event) {
  item.draft = (event.target as HTMLTextAreaElement).value
  item.error = ''
}

/** 保存前本地校验：数字范围、多选与对象必须是合法 JSON；错误标到具体条目上。 */
function validate(item: ConfigItem): boolean {
  item.error = ''
  if (item.kind === 'number') {
    const value = Number(item.draft)
    if (item.draft.trim() === '' || !Number.isFinite(value)) {
      item.error = '请填写数字'
      return false
    }
    if (item.min !== undefined && value < item.min) {
      item.error = `不能小于 ${item.min}`
      return false
    }
    if (item.max !== undefined && value > item.max) {
      item.error = `不能大于 ${item.max}`
      return false
    }
    return true
  }
  if (item.kind === 'multiselect') {
    try {
      const parsed = JSON.parse(item.draft)
      if (!Array.isArray(parsed)) {
        item.error = '多选值必须是数组'
        return false
      }
    } catch {
      item.error = '多选值不是合法 JSON'
      return false
    }
    return true
  }
  if (item.kind === 'json') {
    try {
      const parsed = JSON.parse(item.draft)
      if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
        item.error = '对象值必须是一个 JSON 对象'
        return false
      }
    } catch {
      item.error = '不是合法 JSON'
      return false
    }
  }
  return true
}

/** 业务配置接口收类型化 JSON，这里按类型还原；系统配置一律传字符串。 */
function toPayloadValue(item: ConfigItem): unknown {
  switch (item.kind) {
    case 'switch': return item.draft === 'true'
    case 'number': return Number(item.draft)
    case 'multiselect':
    case 'json': return JSON.parse(item.draft)
    default: return item.draft
  }
}

async function save() {
  const pending = dirtyItems.value
  if (!pending.length) return
  const invalid = pending.filter((item) => !validate(item))
  if (invalid.length) {
    showNotice('error', `有 ${invalid.length} 项格式不对，先按提示修正`)
    return
  }
  saving.value = true
  try {
    if (props.source === 'system') {
      await saveSystem(pending)
    } else {
      await api('/business-configs', {
        method: 'PUT',
        body: JSON.stringify({
          items: pending.map((item) => ({ key: item.key, value: toPayloadValue(item) })),
        }),
      })
    }
    showNotice('ok', `已保存 ${pending.length} 项`)
    await load()
  } catch (err) {
    showNotice('error', errorText(err))
  } finally {
    saving.value = false
  }
}

/** 系统配置没有批量接口：逐项保存，失败即停并标明是哪一项，剩余改动保留。 */
async function saveSystem(pending: ConfigItem[]) {
  for (const item of pending) {
    try {
      await api('/configs', {
        method: 'PUT',
        body: JSON.stringify({ key: item.key, value: item.draft }),
      })
      item.initial = item.draft
    } catch (err) {
      item.error = errorText(err)
      throw new Error(`「${item.name}」保存失败：${errorText(err)}`)
    }
  }
}

onMounted(load)
onBeforeUnmount(() => {
  if (noticeTimer) clearTimeout(noticeTimer)
})
</script>

<style scoped>
.af-cfg {
  --af-border: #e2e8f0;
  --af-surface: #fff;
  --af-text: #0f172a;
  --af-muted: #64748b;
  --af-primary: #4f46e5;
  --af-on-primary: #fff;
  --af-danger: #dc2626;
  --af-page: #f1f5f9;
  --af-radius: 12px;
  --af-shadow: 0 1px 2px rgba(15, 23, 42, 0.04);
  display: grid;
  gap: 12px;
  min-width: 0;
  color: var(--af-text);
  font-size: 13px;
}
.af-cfg-notice {
  margin: 0;
  padding: 8px 12px;
  border-radius: var(--af-radius);
  font-size: 12.5px;
  line-height: 1.5;
}
.af-cfg-notice.is-ok { background: #ecfdf5; color: #047857; border: 1px solid #a7f3d0; }
.af-cfg-notice.is-error { background: #fef2f2; color: #b91c1c; border: 1px solid #fecaca; }

.af-cfg-skeleton { display: grid; gap: 8px; }
.af-cfg-skeleton__bar {
  height: 48px;
  border-radius: 10px;
  background: linear-gradient(90deg, #eef2f7 25%, #e2e8f0 37%, #eef2f7 63%);
  background-size: 400% 100%;
  animation: af-cfg-shimmer 1.4s ease infinite;
}
@keyframes af-cfg-shimmer {
  0% { background-position: 100% 50%; }
  100% { background-position: 0 50%; }
}

/* 分组面板：组标题是分区，不是卡片堆里的装饰 */
.af-cfg-group {
  border: 1px solid var(--af-border);
  border-radius: var(--af-radius);
  background: var(--af-surface);
  box-shadow: var(--af-shadow);
  overflow: hidden;
}
.af-cfg-group__head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 10px;
  padding: 10px 14px;
  border-bottom: 1px solid var(--af-border);
  background: var(--af-page);
}
.af-cfg-group__head h2 {
  margin: 0;
  font-size: 13px;
  font-weight: 650;
  letter-spacing: 0.01em;
}
.af-cfg-group__count {
  color: var(--af-muted);
  font-size: 11.5px;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

.af-cfg-row {
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(200px, 300px);
  gap: 10px 24px;
  align-items: start;
  padding: 12px 14px;
  border-bottom: 1px solid var(--af-border);
}
.af-cfg-row:last-child { border-bottom: 0; }
.af-cfg-row.is-dirty { background: color-mix(in srgb, var(--af-primary) 3%, transparent); }
.af-cfg-row__main { min-width: 0; }
.af-cfg-row__title {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}
.af-cfg-row__name { font-weight: 600; overflow-wrap: anywhere; }
.af-cfg-dirty {
  padding: 0 6px;
  border-radius: 999px;
  background: color-mix(in srgb, var(--af-primary) 12%, transparent);
  color: var(--af-primary);
  font-size: 11px;
  font-weight: 600;
}
.af-cfg-row__desc {
  margin: 4px 0 0;
  max-width: 72ch;
  color: var(--af-muted);
  font-size: 12px;
  line-height: 1.6;
  overflow-wrap: anywhere;
}
.af-cfg-row__error {
  margin: 4px 0 0;
  color: var(--af-danger);
  font-size: 12px;
  line-height: 1.5;
}
.af-cfg-row__control { min-width: 0; }

.af-cfg-checks {
  display: grid;
  gap: 2px;
  padding: 2px 0;
}
.af-cfg-check {
  display: flex;
  align-items: center;
  gap: 8px;
  min-height: 34px;
  padding: 2px 4px;
  border-radius: 8px;
  font-size: 13px;
  cursor: pointer;
}
.af-cfg-check:hover { background: var(--af-page); }
.af-cfg-check input { width: 18px; height: 18px; accent-color: var(--af-primary); flex: 0 0 auto; }
.af-cfg-muted { color: var(--af-muted); font-size: 12px; }
.af-cfg-unit { padding-right: 4px; color: var(--af-muted); font-size: 12px; white-space: nowrap; }

.af-cfg-json {
  width: 100%;
  padding: 8px 10px;
  border: 1px solid var(--af-border);
  border-radius: 10px;
  background: var(--af-surface);
  color: var(--af-text);
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 16px;
  line-height: 1.5;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  resize: vertical;
}
.af-cfg-json:focus {
  outline: 2px solid color-mix(in srgb, var(--af-primary) 40%, transparent);
  outline-offset: 1px;
  border-color: var(--af-primary);
}

/* 保存条：只在有改动时出现，吸底但不遮最后一行 */
.af-cfg-savebar {
  position: sticky;
  bottom: 12px;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding: 10px 14px;
  border: 1px solid var(--af-border);
  border-radius: var(--af-radius);
  background: var(--af-surface);
  box-shadow: 0 8px 24px rgba(15, 23, 42, 0.12);
}
.af-cfg-savebar__text { font-size: 12.5px; font-weight: 600; }
.af-cfg-savebar__actions { display: flex; gap: 8px; }

.af-switch {
  position: relative;
  width: 44px;
  height: 44px;
  padding: 0;
  border: 0;
  background: transparent;
  cursor: pointer;
}
.af-switch::before {
  content: "";
  position: absolute;
  top: 9px;
  left: 0;
  width: 44px;
  height: 26px;
  border-radius: 999px;
  background: #cbd5e1;
  transition: background 0.16s ease;
}
.af-switch__knob {
  position: absolute;
  top: 12px;
  left: 3px;
  width: 20px;
  height: 20px;
  border-radius: 999px;
  background: #fff;
  box-shadow: 0 1px 2px rgba(15, 23, 42, 0.28);
  transition: transform 0.16s ease;
}
.af-switch[aria-checked="true"]::before { background: var(--af-primary); }
.af-switch[aria-checked="true"] .af-switch__knob { transform: translateX(18px); }
.af-switch:focus-visible::before { outline: 2px solid var(--af-primary); outline-offset: 2px; }

.af-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-height: 34px;
  padding: 0 12px;
  border: 1px solid var(--af-border);
  border-radius: 8px;
  background: var(--af-surface);
  color: var(--af-text);
  font-size: 13px;
  font-weight: 600;
  cursor: pointer;
  white-space: nowrap;
}
.af-btn:hover { border-color: color-mix(in srgb, var(--af-primary) 35%, var(--af-border)); }
.af-btn:disabled { opacity: 0.6; cursor: not-allowed; }
.af-btn--primary { background: var(--af-primary); border-color: var(--af-primary); color: var(--af-on-primary); }
.af-btn:focus-visible { outline: 2px solid var(--af-primary); outline-offset: 2px; }

@media (max-width: 639px) {
  .af-cfg-row {
    grid-template-columns: minmax(0, 1fr);
    gap: 8px;
    padding: 12px;
  }
  .af-cfg-group__head { padding: 10px 12px; }
  .af-cfg-check { min-height: 40px; font-size: 12.5px; }
  .af-cfg-check input { width: 17px; height: 17px; }
  .af-cfg-savebar {
    bottom: 8px;
    padding: 10px 12px;
  }
  .af-cfg-savebar__actions { flex: 1 1 100%; }
  .af-cfg-savebar__actions .af-btn { flex: 1; }
}
</style>
