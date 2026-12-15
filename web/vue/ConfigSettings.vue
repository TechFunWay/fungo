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
    （默认 apiBase 由 `../utils/api-base.js` 按 import.meta.env.BASE_URL 推导；复制本组件时一并复制
     web/api-base.js 到 web/src/utils/api-base.js。）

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

        <div
          v-for="item in group.items"
          :key="item.key"
          class="af-cfg-row"
          :class="{ 'is-dirty': isDirty(item), 'is-wide': isJsonForm(item) }"
        >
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
              v-else-if="item.json && item.json.mode === 'dynamic'"
              class="af-cfg-json"
              rows="5"
              spellcheck="false"
              :aria-label="item.name"
              :value="item.json.text"
              @input="setJsonText(item, ($event.target as HTMLTextAreaElement).value)"
            />

            <!-- 固定 / 混合 JSON：字段按类型渲染成控件，混合模式另加动态键值 -->
            <div v-else-if="item.json" class="af-json-form">
              <div class="af-json-fields">
                <div v-for="field in item.json.fields" :key="field.key" class="af-json-field">
                  <div class="af-json-field__head">
                    <span class="af-json-field__label">{{ field.label }}</span>
                    <code class="af-json-field__key">{{ field.key }}</code>
                    <span v-if="field.readonly" class="af-json-field__badge">只读</span>
                  </div>
                  <span v-if="field.readonly" class="af-json-field__value">
                    {{ displayJsonScalar(field.fallback) }}
                  </span>
                  <button
                    v-else-if="field.kind === 'switch'"
                    type="button"
                    class="af-switch"
                    role="switch"
                    :aria-checked="!!(item.json.bools[field.key])"
                    :aria-label="field.label"
                    @click="toggleJsonField(item, field)"
                  >
                    <span class="af-switch__knob" />
                  </button>
                  <SelectField
                    v-else-if="field.kind === 'select'"
                    :model-value="jsonFieldText(item, field)"
                    :options="field.options"
                    @update:model-value="setJsonFieldText(item, field, $event)"
                  />
                  <TextField
                    v-else
                    :model-value="jsonFieldText(item, field)"
                    :type="field.kind === 'number' ? 'number' : 'text'"
                    :inputmode="field.kind === 'number' ? 'decimal' : 'text'"
                    @update:model-value="setJsonFieldText(item, field, $event)"
                  >
                    <template v-if="field.unit" #suffix>
                      <span class="af-cfg-unit">{{ field.unit }}</span>
                    </template>
                  </TextField>
                </div>
              </div>

              <div v-if="item.json.mode === 'hybrid'" class="af-json-rows">
                <div class="af-json-rows__head">
                  <span class="af-json-rows__title">动态键值</span>
                  <button type="button" class="af-btn af-btn--link" @click="addJsonRow(item)">添加键值</button>
                </div>
                <div v-for="row in item.json.rows" :key="row.id" class="af-json-row">
                  <TextField
                    :model-value="row.key"
                    placeholder="键，如 shop_id"
                    @update:model-value="setJsonRow(item, row, $event, row.value)"
                  />
                  <TextField
                    :model-value="row.value"
                    placeholder="值，支持 JSON 字面量"
                    @update:model-value="setJsonRow(item, row, row.key, $event)"
                  />
                  <button
                    type="button"
                    class="af-json-row__remove"
                    :aria-label="'删除动态键 ' + (row.key || '未命名')"
                    @click="removeJsonRow(item, row.id)"
                  >
                    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"
                      stroke-linecap="round" aria-hidden="true">
                      <path d="M6 18 18 6M6 6l12 12" />
                    </svg>
                  </button>
                </div>
                <p v-if="!item.json.rows.length" class="af-cfg-muted">暂无动态键值，可添加自定义字段。</p>
              </div>
            </div>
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
import { resolveApiBase } from '../utils/api-base.js'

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
  /** 只有 kind === 'json' 才有：fixed/hybrid 用字段表单，dynamic 用文本域。 */
  json?: JsonState
  error: string
}

interface JsonFieldView {
  key: string
  label: string
  kind: Kind
  options: ConfigOption[]
  fallback: unknown
  readonly: boolean
  unit: string
  min?: number
  max?: number
}

interface JsonState {
  mode: 'fixed' | 'dynamic' | 'hybrid'
  fields: JsonFieldView[]
  /** 文本 / 数字 / 单选字段的编辑文本，键是字段 key。 */
  drafts: Record<string, string>
  /** 开关字段的当前值。 */
  bools: Record<string, boolean>
  /** dynamic 模式的原始 JSON 文本。 */
  text: string
  /** hybrid 模式新增的动态键值。 */
  rows: Array<{ id: number; key: string; value: string }>
}

interface BusinessField {
  key: string
  label: string
  type: string
  options?: ConfigOption[]
  default?: unknown
  readonly?: boolean
  unit?: string
  min?: number
  max?: number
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
    mode?: string
    fields?: BusinessField[]
  } | null
}

interface SystemField {
  key: string
  label: string
  type: string
  options?: string[] | null
  default: string
  readonly?: boolean
  unit?: string
  min?: number | null
  max?: number | null
}

interface SystemMeta {
  key: string
  type: string
  group: string
  label: string
  description: string
  value: string
  options?: string[] | null
  min?: number | null
  max?: number | null
  json_mode?: string
  json_fields?: SystemField[] | null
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
  apiBase: resolveApiBase({ baseUrl: import.meta.env.BASE_URL }),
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

/** 固定/混合 JSON 用字段表单，占满整行；dynamic 仍用右侧文本域。 */
function isJsonForm(item: ConfigItem) {
  return item.kind === 'json' && !!item.json && item.json.mode !== 'dynamic'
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

let rowSequence = 0

/** 业务配置的字段默认值是 JSON 字面量，系统配置的是「装着 JSON 字面量的字符串」。 */
function parseFieldDefault(raw: unknown): unknown {
  if (typeof raw !== 'string') return raw
  try {
    return JSON.parse(raw)
  } catch {
    return raw
  }
}

function normalizeMode(raw?: string): 'fixed' | 'dynamic' | 'hybrid' {
  return raw === 'fixed' || raw === 'hybrid' ? raw : 'dynamic'
}

function buildJsonState(
  mode: 'fixed' | 'dynamic' | 'hybrid',
  fields: JsonFieldView[],
  rawValue: string,
): JsonState {
  const state: JsonState = {
    mode,
    fields,
    drafts: {},
    bools: {},
    text: rawValue,
    rows: [],
  }
  if (mode === 'dynamic') return state
  let object: Record<string, unknown> = {}
  try {
    const parsed = JSON.parse(rawValue || '{}')
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
      object = parsed as Record<string, unknown>
    }
  } catch {
    object = {}
  }
  const known = new Set(fields.map((field) => field.key))
  for (const field of fields) {
    const current = Object.prototype.hasOwnProperty.call(object, field.key)
      ? object[field.key]
      : field.fallback
    if (field.kind === 'switch') {
      state.bools[field.key] = current === true || current === 'true'
      state.drafts[field.key] = state.bools[field.key] ? 'true' : 'false'
      continue
    }
    state.drafts[field.key] = current === undefined || current === null ? '' : String(current)
  }
  if (mode === 'hybrid') {
    state.rows = Object.entries(object)
      .filter(([key]) => !known.has(key))
      .map(([key, value]) => ({
        id: ++rowSequence,
        key,
        value: typeof value === 'string' ? value : JSON.stringify(value),
      }))
  }
  return state
}

function businessJsonFields(raw?: BusinessField[]): JsonFieldView[] {
  return (raw || []).map((field) => ({
    key: field.key,
    label: field.label || field.key,
    kind: kindOf(field.type),
    options: (field.options || []).map((option) => ({ label: option.label, value: String(option.value) })),
    fallback: parseFieldDefault(field.default),
    readonly: !!field.readonly,
    unit: field.unit || '',
    min: typeof field.min === 'number' ? field.min : undefined,
    max: typeof field.max === 'number' ? field.max : undefined,
  }))
}

function systemJsonFields(raw?: SystemField[] | null): JsonFieldView[] {
  return (raw || []).map((field) => ({
    key: field.key,
    label: field.label || field.key,
    kind: kindOf(field.type),
    options: (field.options || []).map((value) => ({ label: value, value })),
    fallback: parseFieldDefault(field.default),
    readonly: !!field.readonly,
    unit: field.unit || '',
    min: typeof field.min === 'number' ? field.min : undefined,
    max: typeof field.max === 'number' ? field.max : undefined,
  }))
}

function fromBusiness(row: BusinessItem): ConfigItem {
  const options = row.options || {}
  const preset = Array.isArray(options.options) ? options.options : []
  const kind = kindOf(row.type)
  const item: ConfigItem = {
    key: row.key,
    name: row.name,
    description: row.description || '',
    kind,
    group: row.group || '未分组',
    draft: row.value_raw,
    initial: row.value_raw,
    options: preset.map((option) => ({ label: option.label, value: String(option.value) })),
    unit: options.unit || '',
    min: typeof options.min === 'number' ? options.min : undefined,
    max: typeof options.max === 'number' ? options.max : undefined,
    error: '',
  }
  if (kind === 'json') {
    item.json = buildJsonState(
      normalizeMode(options.mode),
      businessJsonFields(options.fields),
      row.value_raw,
    )
  }
  return item
}

function fromSystem(row: SystemMeta): ConfigItem {
  const preset = Array.isArray(row.options) ? row.options : []
  const kind = kindOf(row.type)
  const item: ConfigItem = {
    key: row.key,
    name: row.label || row.key,
    description: row.description || '',
    kind,
    group: row.group || '未分组',
    draft: row.value,
    initial: row.value,
    options: preset.map((value) => ({ label: value, value })),
    unit: '',
    min: typeof row.min === 'number' ? row.min : undefined,
    max: typeof row.max === 'number' ? row.max : undefined,
    error: '',
  }
  if (kind === 'json') {
    item.json = buildJsonState(
      normalizeMode(row.json_mode),
      systemJsonFields(row.json_fields),
      row.value,
    )
  }
  return item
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
    if (item.json) {
      item.json = buildJsonState(item.json.mode, item.json.fields, item.initial)
    }
    item.error = ''
  }
}

/** 按键排序的稳定 JSON：与后端 Go 的 map 序列化顺序一致，避免误判脏值。 */
function stableStringify(value: Record<string, unknown>): string {
  const keys = Object.keys(value).sort()
  const ordered: Record<string, unknown> = {}
  for (const key of keys) ordered[key] = value[key]
  return JSON.stringify(ordered)
}

function displayJsonScalar(value: unknown): string {
  if (value === null || value === undefined) return '—'
  if (typeof value === 'boolean') return value ? '是' : '否'
  if (typeof value === 'object') return JSON.stringify(value)
  return String(value)
}

/** 动态键的值按 JSON 字面量解析，解析不了就当普通字符串（与租房管理的口径一致）。 */
function parseLooseValue(text: string): unknown {
  const trimmed = text.trim()
  if (trimmed === '') return ''
  try {
    return JSON.parse(trimmed)
  } catch {
    return text
  }
}

function jsonFieldText(item: ConfigItem, field: JsonFieldView) {
  return item.json?.drafts[field.key] ?? ''
}

function jsonFieldValue(item: ConfigItem, field: JsonFieldView): unknown {
  if (field.kind === 'switch') return !!item.json?.bools[field.key]
  const text = item.json?.drafts[field.key] ?? ''
  if (field.kind === 'number') {
    const parsed = Number(text)
    return text.trim() !== '' && Number.isFinite(parsed) ? parsed : text
  }
  return text
}

function buildJsonObject(item: ConfigItem): Record<string, unknown> {
  const state = item.json
  const object: Record<string, unknown> = {}
  if (!state) return object
  for (const field of state.fields) {
    object[field.key] = field.readonly ? field.fallback : jsonFieldValue(item, field)
  }
  if (state.mode === 'hybrid') {
    for (const row of state.rows) {
      const key = row.key.trim()
      if (!key) continue
      object[key] = parseLooseValue(row.value)
    }
  }
  return object
}

/** 字段表单的每次改动都回写 draft，脏值与保存都只认 draft 一份。 */
function syncJsonDraft(item: ConfigItem) {
  const state = item.json
  if (!state) return
  item.draft = state.mode === 'dynamic' ? state.text : stableStringify(buildJsonObject(item))
  item.error = ''
}

function setJsonText(item: ConfigItem, value: string) {
  if (!item.json) return
  item.json.text = value
  syncJsonDraft(item)
}

function setJsonFieldText(item: ConfigItem, field: JsonFieldView, value: string) {
  if (!item.json) return
  item.json.drafts[field.key] = value
  syncJsonDraft(item)
}

function toggleJsonField(item: ConfigItem, field: JsonFieldView) {
  if (!item.json || field.readonly) return
  item.json.bools[field.key] = !item.json.bools[field.key]
  item.json.drafts[field.key] = item.json.bools[field.key] ? 'true' : 'false'
  syncJsonDraft(item)
}

function addJsonRow(item: ConfigItem) {
  if (!item.json) return
  item.json.rows.push({ id: ++rowSequence, key: '', value: '' })
  syncJsonDraft(item)
}

function removeJsonRow(item: ConfigItem, id: number) {
  if (!item.json) return
  item.json.rows = item.json.rows.filter((row) => row.id !== id)
  syncJsonDraft(item)
}

function setJsonRow(item: ConfigItem, row: { key: string; value: string }, key: string, value: string) {
  row.key = key
  row.value = value
  syncJsonDraft(item)
}

function validateJsonItem(item: ConfigItem): boolean {
  const state = item.json
  if (!state) return true
  if (state.mode === 'dynamic') {
    try {
      const parsed = JSON.parse(state.text || '{}')
      if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
        item.error = 'JSON 值必须是一个对象'
        return false
      }
    } catch {
      item.error = 'JSON 格式不正确'
      return false
    }
    return true
  }
  for (const field of state.fields) {
    if (field.readonly) continue
    const text = (state.drafts[field.key] ?? '').trim()
    if (field.kind === 'number') {
      const parsed = Number(text)
      if (text === '' || !Number.isFinite(parsed)) {
        item.error = `「${field.label}」请填写数字`
        return false
      }
      if (field.min !== undefined && parsed < field.min) {
        item.error = `「${field.label}」不能小于 ${field.min}`
        return false
      }
      if (field.max !== undefined && parsed > field.max) {
        item.error = `「${field.label}」不能大于 ${field.max}`
        return false
      }
    }
    if (field.kind === 'select' && !field.options.some((option) => option.value === text)) {
      item.error = `「${field.label}」请选择候选项`
      return false
    }
  }
  if (state.mode === 'hybrid') {
    const fixed = new Set(state.fields.map((field) => field.key))
    const seen = new Set<string>()
    for (const row of state.rows) {
      const key = row.key.trim()
      if (!key) continue
      if (!/^[a-z][a-z0-9_]*$/.test(key) || key.length > 64) {
        item.error = '动态键需小写字母开头，只含小写字母、数字与下划线，且不超过 64 个字符'
        return false
      }
      if (fixed.has(key)) {
        item.error = `动态键 ${key} 与固定字段重复`
        return false
      }
      if (seen.has(key)) {
        item.error = `动态键 ${key} 重复`
        return false
      }
      seen.add(key)
    }
  }
  return true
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
    return validateJsonItem(item)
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
/* 固定/混合 JSON 的字段表单占满整行：字段多，挤在 300px 控件列里读不清 */
.af-cfg-row.is-wide { grid-template-columns: minmax(0, 1fr); }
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

/* 固定 / 混合 JSON 的字段表单 */
.af-json-form { display: grid; gap: 10px; min-width: 0; }
.af-json-fields {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px 12px;
}
.af-json-field {
  display: grid;
  gap: 6px;
  min-width: 0;
  padding: 8px 10px;
  border: 1px solid var(--af-border);
  border-radius: 10px;
  background: var(--af-page);
}
.af-json-field__head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  min-width: 0;
}
.af-json-field__label { font-size: 12.5px; font-weight: 600; }
.af-json-field__key {
  color: var(--af-muted);
  font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace;
  font-size: 11px;
}
.af-json-field__badge {
  margin-left: auto;
  padding: 0 6px;
  border-radius: 999px;
  background: #fff7ed;
  color: #c2410c;
  font-size: 11px;
  font-weight: 600;
}
.af-json-field__value { font-size: 13px; font-weight: 600; overflow-wrap: anywhere; }
.af-json-rows {
  display: grid;
  gap: 8px;
  padding-top: 10px;
  border-top: 1px dashed var(--af-border);
}
.af-json-rows__head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.af-json-rows__title { font-size: 12.5px; font-weight: 600; }
.af-json-row {
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) 40px;
  align-items: center;
  gap: 8px;
}
.af-json-row__remove {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 40px;
  height: 40px;
  border: 1px solid var(--af-border);
  border-radius: 8px;
  background: var(--af-surface);
  color: var(--af-danger);
  cursor: pointer;
}
.af-json-row__remove svg { width: 16px; height: 16px; }
.af-json-row__remove:hover { border-color: var(--af-danger); }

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
  .af-json-fields { grid-template-columns: minmax(0, 1fr); }
  .af-json-row { grid-template-columns: minmax(0, 1fr) 40px; }
  .af-json-row > :nth-child(1) { grid-column: 1; grid-row: 1; }
  .af-json-row > :nth-child(2) { grid-column: 1; grid-row: 2; }
  .af-json-row > :nth-child(3) { grid-column: 2; grid-row: 1 / span 2; }
}
</style>
