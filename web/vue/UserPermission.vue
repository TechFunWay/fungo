<!--
  Fungo 前端模板 · UserPermission.vue（用户与权限管理页）

  这是什么：
  配套 core/iam 的完整管理页：用户列表（含岗位）、岗位（角色）增删改、岗位权限矩阵、
  给用户分配岗位。注册/登录/用户增删改密仍由 core/user 的页面负责，本页只管
  「岗位 + 用户-岗位关系 + 岗位权限」。

  复制到哪：
  <应用>/web/src/views/UserPermissionView.vue，并同时复制它依赖的
  PageHeader / DataTable / EmptyState / Pagination / TextField / FormField /
  Modal / ConfirmDialog（都在本目录）。
  然后在路由与侧栏里挂上这个页面（管理员可见）。

  接入：
    <UserPermissionView />
    // 默认同源 fetch + Cookie，解 {code,message,data} 信封；
    // JWT 应用传 request 覆盖鉴权头即可：
    <UserPermissionView :request="myRequest" />

  依赖：
  - 只依赖 vue 与上面列出的同目录组件；
  - CSS 变量：--af-page --af-surface --af-text --af-muted --af-border
    --af-primary --af-on-primary --af-danger --af-radius。

  验收点：
  1. 1280 桌面：用户/岗位两个标签页、表格、弹窗均正常，无横向滚动；
  2. 375 手机：表格切卡片、标签页等宽、权限矩阵单列、弹窗贴底且一屏可操作；
  3. 删除有成员的岗位时后端 409，页面提示原因而不是白屏；
  4. 权限矩阵勾选后保存，重新打开回显与保存结果一致；
  5. 不出现 alert/confirm/prompt，确认删除走 ConfirmDialog。
-->
<template>
  <div class="af-iam">
    <PageHeader :title="title" :description="description">
      <template #actions>
        <button type="button" class="af-btn" :disabled="busy" @click="refreshAll">刷新</button>
      </template>
    </PageHeader>

    <div class="af-iam-tabs" role="tablist" aria-label="用户与权限">
      <button
        type="button"
        role="tab"
        class="af-iam-tab"
        :class="{ 'is-active': tab === 'users' }"
        :aria-selected="tab === 'users'"
        @click="tab = 'users'"
      >用户</button>
      <button
        type="button"
        role="tab"
        class="af-iam-tab"
        :class="{ 'is-active': tab === 'roles' }"
        :aria-selected="tab === 'roles'"
        @click="tab = 'roles'"
      >岗位</button>
    </div>

    <p v-if="notice" class="af-iam-notice" :class="'is-' + notice.type" role="status">{{ notice.text }}</p>

    <DataTable
      v-if="tab === 'users'"
      :columns="userColumns"
      :rows="users"
      row-key="id"
      :loading="usersLoading"
      empty-title="还没有用户"
      empty-description="注册或由管理员建号后，这里会出现账号。"
    >
      <template #toolbar>
        <div class="af-iam-toolbar">
          <div class="af-iam-search">
            <TextField v-model="userSearch" placeholder="搜索用户名" clearable @enter="searchUsers" />
          </div>
          <button type="button" class="af-btn" @click="searchUsers">搜索</button>
        </div>
      </template>

      <template #cell-username="{ row }">
        <div class="af-iam-user">
          <span class="af-iam-avatar" aria-hidden="true">{{ initial(row.username) }}</span>
          <span class="af-iam-user__name">{{ row.username }}</span>
        </div>
      </template>
      <template #cell-role="{ row }">
        <span class="af-iam-badge" :class="{ 'is-admin': row.role === 'admin' }">{{ roleLabel(row.role) }}</span>
      </template>
      <template #cell-status="{ row }">
        <span class="af-iam-badge" :class="row.status === 1 ? 'is-on' : 'is-off'">
          {{ row.status === 1 ? '启用' : '停用' }}
        </span>
      </template>
      <template #cell-roles="{ row }">
        <div class="af-iam-chips">
          <span v-for="role in row.roles" :key="role.id" class="af-iam-chip">{{ role.name }}</span>
          <span v-if="!row.roles.length" class="af-iam-muted">未分配</span>
        </div>
      </template>
      <template #actions="{ row }">
        <button type="button" class="af-btn af-btn--link" @click="openAssign(row)">分配岗位</button>
        <button type="button" class="af-btn af-btn--link" @click="openUserCaps(row)">单独权限</button>
      </template>

      <template #footer>
        <Pagination
          v-model:page="userPage"
          v-model:page-size="userPageSize"
          :total="userTotal"
          :page-sizes="[10, 20, 50]"
        />
      </template>
    </DataTable>

    <DataTable
      v-else
      :columns="roleColumns"
      :rows="roles"
      row-key="id"
      :loading="rolesLoading"
      empty-title="还没有岗位"
      empty-description="先建一个岗位（如收银员、财务），勾选权限后再把用户挂上去。"
    >
      <template #toolbar>
        <div class="af-iam-toolbar">
          <span class="af-iam-hint">岗位就是角色，可一人多岗，权限取并集。</span>
          <button type="button" class="af-btn af-btn--primary" @click="openCreateRole">新建岗位</button>
        </div>
      </template>

      <template #cell-name="{ row }">
        <div class="af-iam-role">
          <span class="af-iam-role__name">{{ row.name }}</span>
          <span class="af-iam-muted">{{ row.code }}</span>
        </div>
      </template>
      <template #cell-description="{ row }">
        <span :class="{ 'af-iam-muted': !row.description }">{{ row.description || '—' }}</span>
      </template>
      <template #cell-user_count="{ row }">{{ row.user_count }} 人</template>
      <template #cell-caps="{ row }">{{ row.caps.length }} 项</template>
      <template #actions="{ row }">
        <button type="button" class="af-btn af-btn--link" @click="openEditRole(row)">编辑</button>
        <button type="button" class="af-btn af-btn--link" @click="openCaps(row)">权限</button>
        <button type="button" class="af-btn af-btn--link is-danger" @click="askDelete(row)">删除</button>
      </template>
    </DataTable>

    <!-- 岗位表单 -->
    <Modal v-model="roleModal.open" :title="roleModal.mode === 'create' ? '新建岗位' : '编辑岗位'" size="md">
      <div class="af-iam-form af-iam-scope">
        <FormField label="岗位编码" required hint="小写字母开头，创建后不可修改">
          <TextField v-model="roleModal.code" :disabled="roleModal.mode === 'edit'" placeholder="如 cashier" />
        </FormField>
        <FormField label="岗位名称" required>
          <TextField v-model="roleModal.name" placeholder="如 收银员" />
        </FormField>
        <FormField label="说明">
          <TextField v-model="roleModal.description" placeholder="这个岗位负责什么" />
        </FormField>
        <p v-if="roleModal.error" class="af-iam-error">{{ roleModal.error }}</p>
      </div>
      <template #footer>
        <div class="af-iam-scope af-iam-actions">
          <button type="button" class="af-btn" @click="roleModal.open = false">取消</button>
          <button type="button" class="af-btn af-btn--primary" :disabled="roleModal.saving" @click="saveRole">
            {{ roleModal.saving ? '保存中…' : '保存' }}
          </button>
        </div>
      </template>
    </Modal>

    <!-- 岗位权限矩阵 -->
    <Modal v-model="capsModal.open" :title="'权限 · ' + (capsModal.role?.name || '')" size="lg">
      <div class="af-iam-scope">
        <p class="af-iam-hint">勾选这个岗位能做的事。用户级覆盖可在用户详情里单独调整，覆盖优先于岗位。</p>
        <div v-if="modules.length" class="af-iam-matrix">
          <section v-for="module in modules" :key="module.module" class="af-iam-module">
            <header class="af-iam-module__head">
              <div>
                <strong>{{ module.label }}</strong>
                <span v-if="module.hint" class="af-iam-muted">{{ module.hint }}</span>
              </div>
              <button type="button" class="af-btn af-btn--link" @click="toggleModule(module)">
                {{ moduleAllSelected(module) ? '取消全选' : '全选' }}
              </button>
            </header>
            <div class="af-iam-checks">
              <label v-for="action in module.actions" :key="action.key" class="af-iam-check">
                <input
                  type="checkbox"
                  :checked="capsModal.selected.has(action.key)"
                  @change="toggleCap(action.key)"
                />
                <span>{{ action.label }}</span>
              </label>
            </div>
          </section>
        </div>
        <p v-else class="af-iam-muted">应用还没有登记能力矩阵，先完成 authz.New(...) 并 iam.Configure。</p>
        <p v-if="capsModal.error" class="af-iam-error">{{ capsModal.error }}</p>
      </div>
      <template #footer>
        <div class="af-iam-scope af-iam-actions">
          <button type="button" class="af-btn" @click="capsModal.open = false">取消</button>
          <button type="button" class="af-btn af-btn--primary" :disabled="capsModal.saving" @click="saveCaps">
            {{ capsModal.saving ? '保存中…' : '保存权限' }}
          </button>
        </div>
      </template>
    </Modal>

    <!-- 给用户单独设置权限（覆盖岗位） -->
    <Modal v-model="userCapsModal.open" :title="'单独权限 · ' + (userCapsModal.user?.username || '')" size="lg">
      <div class="af-iam-scope">
        <p class="af-iam-hint">用户级权限覆盖优先于岗位；关闭时跟随岗位并集。</p>
        <label class="af-iam-check af-iam-switch">
          <input v-model="userCapsModal.custom" type="checkbox" />
          <span class="af-iam-check__main">单独设置权限（关闭则跟随岗位）</span>
        </label>
        <div v-if="userCapsModal.custom" class="af-iam-matrix">
          <section v-for="module in modules" :key="module.module" class="af-iam-module">
            <header class="af-iam-module__head">
              <div>
                <strong>{{ module.label }}</strong>
                <span v-if="module.hint" class="af-iam-muted">{{ module.hint }}</span>
              </div>
              <button type="button" class="af-btn af-btn--link" @click="toggleUserModule(module)">
                {{ userModuleAllSelected(module) ? '取消全选' : '全选' }}
              </button>
            </header>
            <div class="af-iam-checks">
              <label v-for="action in module.actions" :key="action.key" class="af-iam-check">
                <input
                  type="checkbox"
                  :checked="userCapsModal.selected.has(action.key)"
                  @change="toggleUserCap(action.key)"
                />
                <span>{{ action.label }}</span>
              </label>
            </div>
          </section>
        </div>
        <div v-else class="af-iam-effective">
          <span class="af-iam-muted">
            {{ userCapsModal.loading ? '读取中…' : '当前有效权限 ' + userCapsModal.selected.size + ' 项：' }}
          </span>
          <div class="af-iam-chips">
            <span v-for="key in userCapsModal.selected" :key="key" class="af-iam-chip">{{ capLabel(key) }}</span>
            <span v-if="!userCapsModal.loading && !userCapsModal.selected.size" class="af-iam-muted">没有任何权限</span>
          </div>
        </div>
        <p v-if="userCapsModal.error" class="af-iam-error">{{ userCapsModal.error }}</p>
      </div>
      <template #footer>
        <div class="af-iam-scope af-iam-actions">
          <button type="button" class="af-btn" @click="userCapsModal.open = false">取消</button>
          <button type="button" class="af-btn af-btn--primary" :disabled="userCapsModal.saving || userCapsModal.loading" @click="saveUserCaps">
            {{ userCapsModal.saving ? '保存中…' : '保存' }}
          </button>
        </div>
      </template>
    </Modal>

    <!-- 给用户分配岗位 -->
    <Modal v-model="assignModal.open" :title="'分配岗位 · ' + (assignModal.user?.username || '')" size="md">
      <div class="af-iam-scope">
        <div v-if="roles.length" class="af-iam-checks af-iam-checks--single">
          <label v-for="role in roles" :key="role.id" class="af-iam-check">
            <input
              type="checkbox"
              :checked="assignModal.selected.has(role.id)"
              @change="toggleAssign(role.id)"
            />
            <span class="af-iam-check__main">{{ role.name }}</span>
            <span class="af-iam-muted">{{ role.user_count }} 人</span>
          </label>
        </div>
        <p v-else class="af-iam-muted">还没有岗位，先到「岗位」页新建一个。</p>
        <p v-if="assignModal.error" class="af-iam-error">{{ assignModal.error }}</p>
      </div>
      <template #footer>
        <div class="af-iam-scope af-iam-actions">
          <button type="button" class="af-btn" @click="assignModal.open = false">取消</button>
          <button type="button" class="af-btn af-btn--primary" :disabled="assignModal.saving" @click="saveAssign">
            {{ assignModal.saving ? '保存中…' : '保存' }}
          </button>
        </div>
      </template>
    </Modal>

    <ConfirmDialog
      v-model="deleteDialog.open"
      title="删除岗位"
      :message="deleteMessage"
      confirm-text="删除"
      confirm-type="danger"
      @confirm="confirmDelete"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import PageHeader from './PageHeader.vue'
import DataTable, { type DataTableColumn } from './DataTable.vue'
import Pagination from './Pagination.vue'
import TextField from './TextField.vue'
import FormField from './FormField.vue'
import Modal from './Modal.vue'
import ConfirmDialog from './ConfirmDialog.vue'

/** 业务行允许额外字段：DataTable 的 rows 类型是 Record<string, unknown>。 */
interface UserRow {
  [key: string]: unknown
  id: number
  username: string
  role: string
  status: number
  roles: RoleRow[]
}

interface RoleRow {
  [key: string]: unknown
  id: number
  code: string
  name: string
  description: string
  caps: string[]
  user_count: number
}

interface ActionDef {
  key: string
  action: string
  label: string
}

interface ModuleDef {
  module: string
  label: string
  hint?: string
  actions: ActionDef[]
}

const props = withDefaults(defineProps<{
  apiBase?: string
  title?: string
  description?: string
  /** 自定义请求函数：入参 path + init，返回已解包的 data。JWT 应用在这里加鉴权头。 */
  request?: (path: string, init?: RequestInit) => Promise<unknown>
}>(), {
  apiBase: '/api',
  title: '用户与权限',
  description: '管理账号、岗位（角色）与权限；岗位可多个，权限取并集。',
  request: undefined,
})

const tab = ref<'users' | 'roles'>('users')
const busy = computed(() => usersLoading.value || rolesLoading.value)

const users = ref<UserRow[]>([])
const userTotal = ref(0)
const userPage = ref(1)
const userPageSize = ref(20)
const userSearch = ref('')
const usersLoading = ref(false)

const roles = ref<RoleRow[]>([])
const rolesLoading = ref(false)

const modules = ref<ModuleDef[]>([])
const notice = ref<{ type: 'ok' | 'error'; text: string } | null>(null)
let noticeTimer: ReturnType<typeof setTimeout> | undefined

const userColumns: DataTableColumn[] = [
  { key: 'username', label: '用户' },
  { key: 'role', label: '平台角色', width: '110px' },
  { key: 'status', label: '状态', width: '90px' },
  { key: 'roles', label: '岗位' },
]
const roleColumns: DataTableColumn[] = [
  { key: 'name', label: '岗位' },
  { key: 'description', label: '说明' },
  { key: 'user_count', label: '成员', width: '90px', align: 'right' },
  { key: 'caps', label: '权限', width: '80px', align: 'right' },
]

const roleModal = reactive({
  open: false,
  mode: 'create' as 'create' | 'edit',
  id: 0,
  code: '',
  name: '',
  description: '',
  saving: false,
  error: '',
})

const capsModal = reactive({
  open: false,
  role: null as RoleRow | null,
  selected: new Set<string>(),
  saving: false,
  error: '',
})

const assignModal = reactive({
  open: false,
  user: null as UserRow | null,
  selected: new Set<number>(),
  saving: false,
  error: '',
})

const userCapsModal = reactive({
  open: false,
  user: null as UserRow | null,
  custom: false,
  selected: new Set<string>(),
  loading: false,
  saving: false,
  error: '',
})

const deleteDialog = reactive({ open: false, role: null as RoleRow | null })
const deleteMessage = computed(() => {
  const role = deleteDialog.role
  if (!role) return ''
  if (role.user_count > 0) return `「${role.name}」还有 ${role.user_count} 位成员，先把成员移出再删除。`
  return `删除岗位「${role.name}」后不可恢复，确定继续吗？`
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

function errorText(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

function showNotice(type: 'ok' | 'error', text: string) {
  notice.value = { type, text }
  if (noticeTimer) clearTimeout(noticeTimer)
  noticeTimer = setTimeout(() => { notice.value = null }, type === 'error' ? 6000 : 3000)
}

async function loadPermissions() {
  try {
    const data = await api<{ modules: ModuleDef[] }>('/iam/permissions')
    modules.value = data?.modules || []
  } catch (err) {
    showNotice('error', '读取权限清单失败：' + errorText(err))
  }
}

async function loadRoles() {
  rolesLoading.value = true
  try {
    const data = await api<{ items: RoleRow[] }>('/iam/roles')
    roles.value = data?.items || []
  } catch (err) {
    showNotice('error', '读取岗位失败：' + errorText(err))
  } finally {
    rolesLoading.value = false
  }
}

async function loadUsers() {
  usersLoading.value = true
  try {
    const query = new URLSearchParams({
      page: String(userPage.value),
      page_size: String(userPageSize.value),
    })
    if (userSearch.value.trim()) query.set('search', userSearch.value.trim())
    const data = await api<{ items: UserRow[]; total: number }>('/iam/users?' + query.toString())
    users.value = data?.items || []
    userTotal.value = data?.total || 0
  } catch (err) {
    showNotice('error', '读取用户失败：' + errorText(err))
  } finally {
    usersLoading.value = false
  }
}

function refreshAll() {
  loadPermissions()
  loadRoles()
  loadUsers()
}

function searchUsers() {
  if (userPage.value !== 1) {
    userPage.value = 1
  }
  loadUsers()
}

watch([userPage, userPageSize], () => { loadUsers() })

function roleLabel(role: string) {
  if (role === 'admin') return '管理员'
  if (role === 'user') return '普通用户'
  return role || '—'
}

function initial(name: string) {
  return String(name || '?').slice(0, 1).toUpperCase()
}

function openCreateRole() {
  Object.assign(roleModal, {
    open: true, mode: 'create', id: 0, code: '', name: '', description: '', saving: false, error: '',
  })
}

function openEditRole(row: RoleRow) {
  Object.assign(roleModal, {
    open: true, mode: 'edit', id: row.id, code: row.code, name: row.name,
    description: row.description || '', saving: false, error: '',
  })
}

async function saveRole() {
  roleModal.error = ''
  if (!roleModal.name.trim()) {
    roleModal.error = '请填写岗位名称'
    return
  }
  if (roleModal.mode === 'create' && !roleModal.code.trim()) {
    roleModal.error = '请填写岗位编码'
    return
  }
  roleModal.saving = true
  try {
    if (roleModal.mode === 'create') {
      await api('/iam/roles', {
        method: 'POST',
        body: JSON.stringify({
          code: roleModal.code.trim(),
          name: roleModal.name.trim(),
          description: roleModal.description.trim(),
          caps: [],
        }),
      })
      showNotice('ok', '岗位已创建，接着点「权限」勾选能力')
    } else {
      await api('/iam/roles/' + roleModal.id, {
        method: 'PUT',
        body: JSON.stringify({
          name: roleModal.name.trim(),
          description: roleModal.description.trim(),
        }),
      })
      showNotice('ok', '岗位已保存')
    }
    roleModal.open = false
    await loadRoles()
  } catch (err) {
    roleModal.error = errorText(err)
  } finally {
    roleModal.saving = false
  }
}

function openCaps(row: RoleRow) {
  Object.assign(capsModal, {
    open: true, role: row, selected: new Set(row.caps || []), saving: false, error: '',
  })
}

function toggleCap(key: string) {
  const next = new Set(capsModal.selected)
  if (next.has(key)) next.delete(key)
  else next.add(key)
  capsModal.selected = next
}

function moduleAllSelected(module: ModuleDef) {
  return module.actions.length > 0 && module.actions.every((action) => capsModal.selected.has(action.key))
}

function toggleModule(module: ModuleDef) {
  const next = new Set(capsModal.selected)
  if (moduleAllSelected(module)) {
    module.actions.forEach((action) => next.delete(action.key))
  } else {
    module.actions.forEach((action) => next.add(action.key))
  }
  capsModal.selected = next
}

async function saveCaps() {
  if (!capsModal.role) return
  capsModal.saving = true
  capsModal.error = ''
  try {
    await api('/iam/roles/' + capsModal.role.id + '/caps', {
      method: 'PUT',
      body: JSON.stringify({ caps: Array.from(capsModal.selected) }),
    })
    capsModal.open = false
    showNotice('ok', '岗位权限已保存')
    await loadRoles()
  } catch (err) {
    capsModal.error = errorText(err)
  } finally {
    capsModal.saving = false
  }
}

function openAssign(row: UserRow) {
  Object.assign(assignModal, {
    open: true, user: row, selected: new Set((row.roles || []).map((role) => role.id)),
    saving: false, error: '',
  })
}

function toggleAssign(id: number) {
  const next = new Set(assignModal.selected)
  if (next.has(id)) next.delete(id)
  else next.add(id)
  assignModal.selected = next
}

async function saveAssign() {
  if (!assignModal.user) return
  assignModal.saving = true
  assignModal.error = ''
  try {
    await api('/iam/users/' + assignModal.user.id + '/roles', {
      method: 'PUT',
      body: JSON.stringify({ role_ids: Array.from(assignModal.selected) }),
    })
    assignModal.open = false
    showNotice('ok', '岗位已更新')
    await Promise.all([loadUsers(), loadRoles()])
  } catch (err) {
    assignModal.error = errorText(err)
  } finally {
    assignModal.saving = false
  }
}

async function openUserCaps(row: UserRow) {
  Object.assign(userCapsModal, {
    open: true, user: row, custom: false, selected: new Set<string>(),
    loading: true, saving: false, error: '',
  })
  try {
    const data = await api<{ caps_override: string[] | null; effective: { caps: string[] } }>('/iam/users/' + row.id)
    const override = data?.caps_override
    userCapsModal.custom = Array.isArray(override)
    userCapsModal.selected = new Set(Array.isArray(override) ? override : (data?.effective?.caps || []))
  } catch (err) {
    userCapsModal.error = errorText(err)
  } finally {
    userCapsModal.loading = false
  }
}

function toggleUserCap(key: string) {
  const next = new Set(userCapsModal.selected)
  if (next.has(key)) next.delete(key)
  else next.add(key)
  userCapsModal.selected = next
}

function userModuleAllSelected(module: ModuleDef) {
  return module.actions.length > 0 && module.actions.every((action) => userCapsModal.selected.has(action.key))
}

function toggleUserModule(module: ModuleDef) {
  const next = new Set(userCapsModal.selected)
  if (userModuleAllSelected(module)) {
    module.actions.forEach((action) => next.delete(action.key))
  } else {
    module.actions.forEach((action) => next.add(action.key))
  }
  userCapsModal.selected = next
}

function capLabel(key: string) {
  for (const module of modules.value) {
    for (const action of module.actions) {
      if (action.key === key) return module.label + '·' + action.label
    }
  }
  return key
}

async function saveUserCaps() {
  if (!userCapsModal.user) return
  userCapsModal.saving = true
  userCapsModal.error = ''
  try {
    const caps = userCapsModal.custom ? Array.from(userCapsModal.selected) : null
    await api('/iam/users/' + userCapsModal.user.id + '/caps', {
      method: 'PUT',
      body: JSON.stringify({ caps }),
    })
    userCapsModal.open = false
    showNotice('ok', userCapsModal.custom ? '单独权限已保存' : '已恢复跟随岗位')
  } catch (err) {
    userCapsModal.error = errorText(err)
  } finally {
    userCapsModal.saving = false
  }
}

function askDelete(row: RoleRow) {
  deleteDialog.role = row
  deleteDialog.open = true
}async function confirmDelete() {
  const role = deleteDialog.role
  deleteDialog.open = false
  if (!role) return
  try {
    await api('/iam/roles/' + role.id, { method: 'DELETE' })
    showNotice('ok', '岗位已删除')
    await Promise.all([loadRoles(), loadUsers()])
  } catch (err) {
    showNotice('error', errorText(err))
  }
}

onMounted(() => { refreshAll() })
onBeforeUnmount(() => {
  if (noticeTimer) clearTimeout(noticeTimer)
})
</script>

<style scoped>
/* 基础规则给全部视觉，媒体查询只放手机端差异。 */
.af-iam, .af-iam-scope {
  --af-border: #e2e8f0;
  --af-surface: #fff;
  --af-text: #0f172a;
  --af-muted: #64748b;
  --af-primary: #4f46e5;
  --af-on-primary: #fff;
  --af-danger: #dc2626;
  --af-page: #f1f5f9;
  --af-radius: 12px;
  color: var(--af-text);
  font-size: 13px;
}
.af-iam {
  display: grid;
  gap: 12px;
  min-width: 0;
}
/* Teleport 到 body 的弹窗会脱离 .af-iam，用它自己的作用域再声明一份令牌。 */
.af-iam-scope { min-width: 0; }
.af-iam-actions { display: flex; gap: 8px; }
.af-iam-tabs {
  display: inline-flex;
  gap: 4px;
  padding: 3px;
  border-radius: 10px;
  background: var(--af-page);
  width: fit-content;
}
.af-iam-tab {
  min-height: 34px;
  padding: 0 16px;
  border: 0;
  border-radius: 8px;
  background: transparent;
  color: var(--af-muted);
  font-size: 13px;
  font-weight: 600;
  cursor: pointer;
}
.af-iam-tab.is-active {
  background: var(--af-surface);
  color: var(--af-text);
  box-shadow: 0 1px 2px rgba(15, 23, 42, .08);
}
.af-iam-notice {
  margin: 0;
  padding: 8px 12px;
  border-radius: var(--af-radius);
  font-size: 12.5px;
  line-height: 1.5;
}
.af-iam-notice.is-ok { background: #ecfdf5; color: #047857; border: 1px solid #a7f3d0; }
.af-iam-notice.is-error { background: #fef2f2; color: #b91c1c; border: 1px solid #fecaca; }
.af-iam-toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  width: 100%;
}
.af-iam-search { flex: 1 1 220px; min-width: 0; }
.af-iam-hint { flex: 1 1 220px; color: var(--af-muted); font-size: 12px; line-height: 1.5; }
.af-iam-user { display: flex; align-items: center; gap: 8px; min-width: 0; }
.af-iam-avatar {
  flex: 0 0 auto;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 28px;
  height: 28px;
  border-radius: 999px;
  background: color-mix(in srgb, var(--af-primary) 12%, transparent);
  color: var(--af-primary);
  font-size: 12px;
  font-weight: 700;
}
.af-iam-user__name { font-weight: 600; overflow-wrap: anywhere; }
.af-iam-role { display: grid; gap: 1px; min-width: 0; }
.af-iam-role__name { font-weight: 600; }
.af-iam-muted { color: var(--af-muted); font-size: 12px; }
.af-iam-badge {
  display: inline-flex;
  align-items: center;
  padding: 1px 8px;
  border-radius: 999px;
  background: var(--af-page);
  color: var(--af-muted);
  font-size: 11.5px;
  font-weight: 600;
  white-space: nowrap;
}
.af-iam-badge.is-admin { background: color-mix(in srgb, var(--af-primary) 12%, transparent); color: var(--af-primary); }
.af-iam-badge.is-on { background: #ecfdf5; color: #047857; }
.af-iam-badge.is-off { background: #f1f5f9; color: #94a3b8; }
.af-iam-chips { display: flex; flex-wrap: wrap; gap: 4px; }
.af-iam-chip {
  display: inline-flex;
  align-items: center;
  padding: 1px 8px;
  border: 1px solid var(--af-border);
  border-radius: 999px;
  background: var(--af-surface);
  font-size: 11.5px;
  white-space: nowrap;
}
.af-iam-form { display: grid; gap: 12px; }
.af-iam-error { margin: 0; color: var(--af-danger); font-size: 12.5px; line-height: 1.5; }
.af-iam-matrix { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
.af-iam-module {
  border: 1px solid var(--af-border);
  border-radius: var(--af-radius);
  padding: 10px 12px;
  background: var(--af-surface);
  min-width: 0;
}
.af-iam-module__head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 8px;
  margin-bottom: 6px;
}
.af-iam-module__head strong { font-size: 13px; }
.af-iam-module__head .af-iam-muted { display: block; margin-top: 2px; }
.af-iam-checks { display: grid; gap: 4px; }
.af-iam-checks--single { gap: 2px; }
.af-iam-switch { margin-bottom: 10px; padding: 8px 10px; background: var(--af-page); border-radius: 10px; }
.af-iam-effective { display: grid; gap: 6px; padding: 2px 0 4px; }
.af-iam-check {
  display: flex;
  align-items: center;
  gap: 8px;
  min-height: 32px;
  padding: 2px 4px;
  border-radius: 8px;
  cursor: pointer;
  font-size: 13px;
}
.af-iam-check:hover { background: var(--af-page); }
.af-iam-check input { width: 18px; height: 18px; accent-color: var(--af-primary); flex: 0 0 auto; }
.af-iam-check__main { flex: 1; min-width: 0; }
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
.af-btn:disabled { opacity: .6; cursor: not-allowed; }
.af-btn--primary { background: var(--af-primary); border-color: var(--af-primary); color: var(--af-on-primary); }
.af-btn--link {
  min-height: 32px;
  padding: 0 6px;
  border: 0;
  background: transparent;
  color: var(--af-primary);
}
.af-btn--link.is-danger { color: var(--af-danger); }
.af-btn:focus-visible, .af-iam-tab:focus-visible { outline: 2px solid var(--af-primary); outline-offset: 2px; }
@media (max-width: 639px) {
  .af-iam-tabs { width: 100%; }
  .af-iam-tab { flex: 1; min-height: 32px; padding: 0 10px; font-size: 12.5px; }
  .af-iam-toolbar { gap: 6px; }
  .af-iam-search { flex: 1 1 160px; }
  .af-iam-toolbar .af-btn { min-height: 32px; padding: 0 10px; font-size: 12.5px; }
  .af-iam-hint { flex: 1 1 100%; }
  .af-iam-avatar { width: 24px; height: 24px; font-size: 11px; }
  .af-iam-matrix { grid-template-columns: minmax(0, 1fr); gap: 8px; }
  .af-iam-module { padding: 8px 10px; }
  .af-iam-check { min-height: 30px; font-size: 12.5px; }
  .af-iam-check input { width: 17px; height: 17px; }
}
</style>
