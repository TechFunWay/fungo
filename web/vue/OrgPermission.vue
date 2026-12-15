<!--
  Fungo 前端模板 · OrgPermission.vue（组织管理页）

  这是什么：
  配套 core/space 组织模式的管理页，一块页覆盖四层授权：
  - 成员：邀请、角色、部门、岗位、单独权限、移出；
  - 部门：树（最多 10 层）、父级调整、部门权限；
  - 岗位：编码/名称、所属部门、岗位权限；
  - 设置：组织权限上限、移交组织管理员、多组织开关（仅超级管理员）。

  权限语义（页面文案必须与后端一致）：
    用户覆盖 > 岗位 > 部门（继承祖先并集）> 组织默认，最终与组织权限取交集；
    组织管理员每组织唯一，只能通过「移交」换人，角色下拉里不出现管理员。

  复制到哪：
  <应用>/web/src/views/OrgPermissionView.vue，并同时复制它依赖的
  PageHeader / DataTable / EmptyState / TextField / SelectField / FormField /
  Modal / ConfirmDialog / CapsMatrix（都在本目录）。
  然后在路由与侧栏里挂上这个页面（管理员可见）。

  接入：
    <OrgPermissionView />
    // 默认同源 fetch + Cookie，解 {code,message,data} 信封；
    // JWT 应用传 request 覆盖鉴权头即可：
    <OrgPermissionView :request="myRequest" />
    // 默认 apiBase 由 ../utils/api-base.js 按 import.meta.env.BASE_URL 推导；复制本页时一并复制
    // web/api-base.js 到 web/src/utils/api-base.js。

  依赖接口（core/space 的 /api/orgs）：
    GET    /orgs?all=1                 组织列表（超级管理员带 all=1 看全部）
    POST   /orgs                       新建组织
    GET    /orgs/:id/me                我的角色与有效权限（source 说明来自哪一层）
    GET    /orgs/:id/permissions       能力矩阵（应用未配置时 503）
    GET    /orgs/:id/caps              组织权限上限
    PUT    /orgs/:id/caps              改组织权限上限（组织管理员）
    POST   /orgs/:id/admin/transfer    移交组织管理员（组织管理员）
    GET    /orgs/settings              多组织开关
    PUT    /orgs/settings              改多组织开关（仅超级管理员）
    GET/POST/PATCH/DELETE  /orgs/:id/members
    GET/POST/PATCH/DELETE  /orgs/:id/departments
    GET/POST/PATCH/DELETE  /orgs/:id/positions

  验收点：
  1. 1440 桌面：四个标签页、部门树、弹窗都正常，无横向滚动；
  2. 375 手机：标签页等宽、表格切卡片、部门树缩进不溢出、弹窗贴底且一屏可操作；
  3. 非组织管理员：看不到部门/岗位增删改、权限上限与移交入口，但仍能看全部列表；
  4. 删除有成员/子部门的对象时后端 409，页面提示原因而不是白屏；
  5. 应用没配置能力矩阵时，成员与部门仍可用，权限编辑入口隐藏并说明原因；
  6. 不出现 alert/confirm/prompt，所有确认走 ConfirmDialog。
-->
<template>
  <div class="af-org">
    <PageHeader :title="title" :description="description">
      <template #actions>
        <button type="button" class="af-btn" :disabled="loading" @click="reload">刷新</button>
        <button type="button" class="af-btn af-btn--primary" @click="openCreateOrg">新建组织</button>
      </template>
    </PageHeader>

    <p v-if="notice" class="af-org-notice" :class="'is-' + notice.type" role="status">{{ notice.text }}</p>

    <!-- 首次读取：给三行骨架，避免空白页像坏了 -->
    <div v-if="orgsLoading" class="af-org-skeleton" aria-busy="true" aria-live="polite">
      <span v-for="i in 3" :key="i" class="af-org-skeleton__bar" />
    </div>

    <EmptyState
      v-else-if="!orgs.length"
      title="还没有组织"
      description="组织是部门、岗位与成员的容器。创建后你就是它的组织管理员。"
      icon="inbox"
    >
      <template #action>
        <button type="button" class="af-btn af-btn--primary" @click="openCreateOrg">新建组织</button>
      </template>
    </EmptyState>

    <template v-else>
      <section class="af-org-bar">
        <div class="af-org-bar__pick">
          <label class="af-org-bar__label" for="af-org-select">当前组织</label>
          <SelectField
            id="af-org-select"
            :model-value="String(orgId)"
            :options="orgOptions"
            @update:model-value="chooseOrg"
          />
        </div>
        <div class="af-org-bar__meta">
          <span v-if="me" class="af-org-badge" :class="{ 'is-admin': me.role === 'admin' }">
            {{ roleLabel(me.role) }}
          </span>
          <span class="af-org-count">
            {{ departments.length }} 部门 · {{ positions.length }} 岗位 · {{ members.length }} 成员
          </span>
        </div>
      </section>

      <div class="af-org-tabs" role="tablist" aria-label="组织管理">
        <button
          v-for="item in tabs"
          :key="item.key"
          type="button"
          role="tab"
          class="af-org-tab"
          :class="{ 'is-active': tab === item.key }"
          :aria-selected="tab === item.key"
          @click="tab = item.key"
        >{{ item.label }}</button>
      </div>

      <!-- 成员 -->
      <DataTable
        v-if="tab === 'members'"
        :columns="memberColumns"
        :rows="filteredMembers"
        row-key="id"
        :loading="loading"
        empty-title="还没有成员"
        empty-description="把已有账号邀请进来，再分配部门、岗位与权限。"
      >
        <template #toolbar>
          <div class="af-org-toolbar">
            <div class="af-org-search">
              <TextField v-model="memberSearch" placeholder="搜索成员" clearable />
            </div>
            <button v-if="canManage" type="button" class="af-btn af-btn--primary" @click="openInvite">
              邀请成员
            </button>
          </div>
        </template>

        <template #cell-username="{ row }">
          <div class="af-org-user">
            <span class="af-org-avatar" aria-hidden="true">{{ initial(row.username) }}</span>
            <span class="af-org-user__main">
              <span class="af-org-user__name">{{ row.username }}</span>
              <span v-if="row.nickname" class="af-org-muted">{{ row.nickname }}</span>
            </span>
          </div>
        </template>
        <template #cell-role="{ row }">
          <span class="af-org-badge" :class="{ 'is-admin': row.role === 'admin', 'is-manager': row.role === 'manager' }">
            {{ roleLabel(row.role) }}
          </span>
        </template>
        <template #cell-department_id="{ row }">
          <span :class="{ 'af-org-muted': !row.department_id }">{{ departmentName(row.department_id) }}</span>
        </template>
        <template #cell-position_id="{ row }">
          <span :class="{ 'af-org-muted': !row.position_id }">{{ positionName(row.position_id) }}</span>
        </template>
        <template #cell-caps_source="{ row }">{{ memberCapsLabel(row) }}</template>
        <template #actions="{ row }">
          <button v-if="canEditMember(row)" type="button" class="af-btn af-btn--link" @click="openEditMember(row)">
            编辑
          </button>
          <button v-if="isOrgAdmin && row.role !== 'admin'" type="button" class="af-btn af-btn--link" @click="openMemberCaps(row)">
            单独权限
          </button>
          <button v-if="canRemoveMember(row)" type="button" class="af-btn af-btn--link is-danger" @click="askRemoveMember(row)">
            移出
          </button>
        </template>
      </DataTable>

      <!-- 部门 -->
      <section v-else-if="tab === 'departments'" class="af-org-panel">
        <header class="af-org-panel__head">
          <div class="af-org-panel__title">
            <h2>部门</h2>
            <p>最多 10 层。子部门继承上级权限（并集）；成员挂了岗位时以岗位为准。</p>
          </div>
          <button v-if="isOrgAdmin" type="button" class="af-btn" @click="openCreateDepartment(0)">新建部门</button>
        </header>

        <div v-if="loading" class="af-org-skeleton af-org-skeleton--inline" aria-busy="true">
          <span v-for="i in 3" :key="i" class="af-org-skeleton__bar" />
        </div>
        <ul v-else-if="departmentRows.length" class="af-tree">
          <li
            v-for="node in departmentRows"
            :key="node.id"
            class="af-tree__row"
            :style="{ '--af-depth': Math.min(node.depth, 6) }"
          >
            <div class="af-tree__main">
              <span class="af-tree__dot" aria-hidden="true" />
              <span class="af-tree__name">{{ node.name }}</span>
              <span class="af-tree__meta">{{ node.caps.length }} 项权限 · {{ departmentMemberCount(node.id) }} 人</span>
            </div>
            <div v-if="isOrgAdmin" class="af-tree__actions">
              <button type="button" class="af-btn af-btn--link" @click="openCreateDepartment(node.id)">子部门</button>
              <button type="button" class="af-btn af-btn--link" @click="openEditDepartment(node)">编辑</button>
              <button type="button" class="af-btn af-btn--link is-danger" @click="askDeleteDepartment(node)">删除</button>
            </div>
          </li>
        </ul>
        <EmptyState
          v-else
          title="还没有部门"
          description="部门是可选的：只用岗位和单独权限也能跑起来。"
          icon="inbox"
        >
          <template #action>
            <button v-if="isOrgAdmin" type="button" class="af-btn" @click="openCreateDepartment(0)">新建部门</button>
          </template>
        </EmptyState>
      </section>

      <!-- 岗位 -->
      <DataTable
        v-else-if="tab === 'positions'"
        :columns="positionColumns"
        :rows="positionRows"
        row-key="id"
        :loading="loading"
        empty-title="还没有岗位"
        empty-description="岗位是权限的主要载体，一个成员最多挂一个。"
      >
        <template #toolbar>
          <div class="af-org-toolbar">
            <span class="af-org-hint">岗位权限优先于部门；成员没有岗位时才按部门解析。</span>
            <button v-if="isOrgAdmin" type="button" class="af-btn af-btn--primary" @click="openCreatePosition">
              新建岗位
            </button>
          </div>
        </template>

        <template #cell-name="{ row }">
          <div class="af-org-role">
            <span class="af-org-role__name">{{ row.name }}</span>
            <span class="af-org-muted">{{ row.code }}</span>
          </div>
        </template>
        <template #cell-department_id="{ row }">
          <span :class="{ 'af-org-muted': !row.department_id }">{{ departmentName(row.department_id) }}</span>
        </template>
        <template #cell-member_count="{ row }">{{ row.member_count }} 人</template>
        <template #cell-caps="{ row }">{{ row.caps.length }} 项</template>
        <template #actions="{ row }">
          <button v-if="isOrgAdmin" type="button" class="af-btn af-btn--link" @click="openEditPosition(row)">编辑</button>
          <button v-if="isOrgAdmin" type="button" class="af-btn af-btn--link is-danger" @click="askDeletePosition(row)">
            删除
          </button>
        </template>
      </DataTable>

      <!-- 设置 -->
      <div v-else class="af-org-settings">
        <section class="af-org-panel">
          <header class="af-org-panel__head">
            <div class="af-org-panel__title">
              <h2>组织信息</h2>
              <p>组织编号是后端租户键，权限与数据都按它隔离。</p>
            </div>
          </header>
          <dl class="af-facts">
            <div class="af-facts__row">
              <dt>组织名称</dt>
              <dd>{{ org ? org.name : '—' }}</dd>
            </div>
            <div class="af-facts__row">
              <dt>组织编号</dt>
              <dd>#{{ orgId }}</dd>
            </div>
            <div class="af-facts__row">
              <dt>我的角色</dt>
              <dd>
                {{ roleLabel(me?.role) }}
                <span v-if="isSuper" class="af-org-muted">（超级管理员，可跨组织）</span>
              </dd>
            </div>
            <div class="af-facts__row">
              <dt>成员</dt>
              <dd>{{ members.length }} 人</dd>
            </div>
          </dl>
        </section>

        <section class="af-org-panel">
          <header class="af-org-panel__head">
            <div class="af-org-panel__title">
              <h2>组织权限上限</h2>
              <p>组织没有的能力，下面任何人都不能有。保存空列表等于关闭全部能力。</p>
            </div>
          </header>
          <div class="af-org-row">
            <div class="af-org-row__main">
              <strong>{{ orgCapsLabel }}</strong>
              <span class="af-org-muted">
                {{ matrixReady ? '当前 ' + orgCaps.length + ' / ' + totalCapCount + ' 项' : '应用还没有登记能力矩阵' }}
              </span>
            </div>
            <button v-if="isOrgAdmin && matrixReady" type="button" class="af-btn" @click="openOrgCaps">
              编辑权限
            </button>
          </div>
        </section>

        <section class="af-org-panel">
          <header class="af-org-panel__head">
            <div class="af-org-panel__title">
              <h2>组织管理员</h2>
              <p>每个组织只有一位。移交后你会变成普通成员，之后由新管理员接管。</p>
            </div>
          </header>
          <div class="af-org-row">
            <div class="af-org-row__main">
              <strong>{{ adminMember ? adminMember.username : '—' }}</strong>
              <span class="af-org-muted">组织管理员</span>
            </div>
            <button
              v-if="isOrgAdmin && transferableMembers.length"
              type="button"
              class="af-btn"
              @click="openTransfer"
            >移交</button>
          </div>
        </section>

        <section v-if="isSuper" class="af-org-panel">
          <header class="af-org-panel__head">
            <div class="af-org-panel__title">
              <h2>多组织</h2>
              <p>关闭后整个部署只允许一个组织，且只有超级管理员能创建。</p>
            </div>
          </header>
          <div class="af-org-row">
            <div class="af-org-row__main">
              <strong>支持多组织</strong>
              <span class="af-org-muted">
                {{ multiOrg === null ? '读取中…' : multiOrg ? '已开启' : '已关闭' }}
              </span>
            </div>
            <button
              type="button"
              class="af-switch"
              role="switch"
              :aria-checked="multiOrg === true"
              :aria-label="multiOrg ? '关闭多组织' : '开启多组织'"
              :disabled="multiOrg === null || multiOrgSaving"
              @click="toggleMultiOrg"
            >
              <span class="af-switch__knob" />
            </button>
          </div>
        </section>
      </div>
    </template>

    <!-- 新建组织 -->
    <Modal v-model="orgModal.open" title="新建组织" size="md">
      <div class="af-org-scope">
        <p class="af-org-hint">创建后你是组织管理员；成员、部门、岗位都可以稍后再建。</p>
        <FormField label="组织名称" required>
          <TextField v-model="orgModal.name" placeholder="如 科技智趣坊" :maxlength="100" />
        </FormField>
        <p v-if="orgModal.error" class="af-org-error">{{ orgModal.error }}</p>
      </div>
      <template #footer>
        <div class="af-org-scope af-org-actions">
          <button type="button" class="af-btn" @click="orgModal.open = false">取消</button>
          <button type="button" class="af-btn af-btn--primary" :disabled="orgModal.saving" @click="saveOrg">
            {{ orgModal.saving ? '创建中…' : '创建' }}
          </button>
        </div>
      </template>
    </Modal>

    <!-- 邀请 / 编辑成员 -->
    <Modal
      v-model="memberModal.open"
      :title="memberModal.mode === 'invite' ? '邀请成员' : '编辑成员 · ' + (memberModal.member?.username || '')"
      size="md"
    >
      <div class="af-org-scope af-org-form">
        <FormField v-if="memberModal.mode === 'invite'" label="账号用户名" required hint="账号要先建好，这里只做邀请">
          <TextField v-model="memberModal.username" placeholder="如 alice" />
        </FormField>
        <FormField v-if="isOrgAdmin && memberModal.mode === 'invite'" label="角色">
          <SelectField v-model="memberModal.role" :options="inviteRoleOptions" />
        </FormField>
        <FormField v-if="isOrgAdmin && memberModal.mode === 'edit'" label="角色" hint="组织管理员只能通过「移交」换人">
          <SelectField v-model="memberModal.role" :options="inviteRoleOptions" />
        </FormField>
        <FormField label="部门">
          <SelectField v-model="memberModal.departmentID" :options="departmentOptions" placeholder="不指定" />
        </FormField>
        <FormField label="岗位" hint="有岗位时按岗位权限解析，部门那一层不再参与">
          <SelectField v-model="memberModal.positionID" :options="positionOptions" placeholder="不指定" />
        </FormField>
        <p v-if="memberModal.error" class="af-org-error">{{ memberModal.error }}</p>
      </div>
      <template #footer>
        <div class="af-org-scope af-org-actions">
          <button type="button" class="af-btn" @click="memberModal.open = false">取消</button>
          <button type="button" class="af-btn af-btn--primary" :disabled="memberModal.saving" @click="saveMember">
            {{ memberModal.saving ? '保存中…' : (memberModal.mode === 'invite' ? '邀请' : '保存') }}
          </button>
        </div>
      </template>
    </Modal>

    <!-- 成员单独权限 -->
    <Modal
      v-model="memberCapsModal.open"
      :title="'单独权限 · ' + (memberCapsModal.member?.username || '')"
      size="lg"
    >
      <div class="af-org-scope">
        <p class="af-org-hint">用户级权限覆盖优先于岗位与部门；关闭时回到「岗位 &gt; 部门 &gt; 组织」。</p>
        <label class="af-org-check af-org-switch-row">
          <input v-model="memberCapsModal.custom" type="checkbox" />
          <span class="af-org-check__main">单独设置权限（关闭则跟随岗位/部门）</span>
        </label>
        <p v-if="memberCapsModal.custom" class="af-org-muted af-org-note">
          单独权限从空开始：只保留勾选项，岗位与部门那一层不再参与。
        </p>
        <CapsMatrix v-if="memberCapsModal.custom" v-model="memberCapsModal.selected" :modules="modules" />
        <div v-else class="af-org-effective">
          <span class="af-org-muted">
            当前来源：{{ memberCapsModal.member ? memberCapsLabel(memberCapsModal.member) : '—' }}
          </span>
          <span v-if="memberCapsModal.hasOverride" class="af-org-muted">
            保存后单独权限会被清除，回到「岗位 &gt; 部门 &gt; 组织」。
          </span>
        </div>
        <p v-if="!matrixReady" class="af-org-muted">应用还没有登记能力矩阵，暂时不能单独授权。</p>
        <p v-if="memberCapsModal.error" class="af-org-error">{{ memberCapsModal.error }}</p>
      </div>
      <template #footer>
        <div class="af-org-scope af-org-actions">
          <button type="button" class="af-btn" @click="memberCapsModal.open = false">取消</button>
          <button
            type="button"
            class="af-btn af-btn--primary"
            :disabled="memberCapsModal.saving || !matrixReady"
            @click="saveMemberCaps"
          >{{ memberCapsModal.saving ? '保存中…' : '保存' }}</button>
        </div>
      </template>
    </Modal>

    <!-- 部门 -->
    <Modal
      v-model="departmentModal.open"
      :title="departmentModal.mode === 'create' ? '新建部门' : '编辑部门'"
      size="lg"
    >
      <div class="af-org-scope af-org-form">
        <FormField label="部门名称" required>
          <TextField v-model="departmentModal.name" placeholder="如 生产部" :maxlength="60" />
        </FormField>
        <FormField label="上级部门">
          <SelectField v-model="departmentModal.parentID" :options="parentOptions" />
        </FormField>
        <FormField label="部门权限" hint="子部门会继承；成员挂了岗位时以岗位为准">
          <CapsMatrix v-if="matrixReady" v-model="departmentModal.caps" :modules="modules" />
          <p v-else class="af-org-muted">应用还没有登记能力矩阵，部门只做层级分组。</p>
        </FormField>
        <p v-if="departmentModal.error" class="af-org-error">{{ departmentModal.error }}</p>
      </div>
      <template #footer>
        <div class="af-org-scope af-org-actions">
          <button type="button" class="af-btn" @click="departmentModal.open = false">取消</button>
          <button type="button" class="af-btn af-btn--primary" :disabled="departmentModal.saving" @click="saveDepartment">
            {{ departmentModal.saving ? '保存中…' : '保存' }}
          </button>
        </div>
      </template>
    </Modal>

    <!-- 岗位 -->
    <Modal
      v-model="positionModal.open"
      :title="positionModal.mode === 'create' ? '新建岗位' : '编辑岗位'"
      size="lg"
    >
      <div class="af-org-scope af-org-form">
        <FormField label="岗位编码" required hint="小写字母开头，创建后不可修改">
          <TextField
            v-model="positionModal.code"
            :disabled="positionModal.mode === 'edit'"
            placeholder="如 cashier"
            :maxlength="32"
          />
        </FormField>
        <FormField label="岗位名称" required>
          <TextField v-model="positionModal.name" placeholder="如 收银员" :maxlength="60" />
        </FormField>
        <FormField label="所属部门">
          <SelectField v-model="positionModal.departmentID" :options="departmentOptions" placeholder="组织直属" />
        </FormField>
        <FormField label="岗位权限">
          <CapsMatrix v-if="matrixReady" v-model="positionModal.caps" :modules="modules" />
          <p v-else class="af-org-muted">应用还没有登记能力矩阵，岗位只做分组。</p>
        </FormField>
        <p v-if="positionModal.error" class="af-org-error">{{ positionModal.error }}</p>
      </div>
      <template #footer>
        <div class="af-org-scope af-org-actions">
          <button type="button" class="af-btn" @click="positionModal.open = false">取消</button>
          <button type="button" class="af-btn af-btn--primary" :disabled="positionModal.saving" @click="savePosition">
            {{ positionModal.saving ? '保存中…' : '保存' }}
          </button>
        </div>
      </template>
    </Modal>

    <!-- 组织权限上限 -->
    <Modal v-model="orgCapsModal.open" title="组织权限上限" size="lg">
      <div class="af-org-scope">
        <p class="af-org-hint">这里是天花板：勾掉的项，部门、岗位、个人再怎么配都不会生效。</p>
        <CapsMatrix v-model="orgCapsModal.selected" :modules="modules" />
        <p v-if="orgCapsModal.error" class="af-org-error">{{ orgCapsModal.error }}</p>
      </div>
      <template #footer>
        <div class="af-org-scope af-org-actions">
          <button type="button" class="af-btn" @click="orgCapsModal.open = false">取消</button>
          <button type="button" class="af-btn af-btn--primary" :disabled="orgCapsModal.saving" @click="saveOrgCaps">
            {{ orgCapsModal.saving ? '保存中…' : '保存权限' }}
          </button>
        </div>
      </template>
    </Modal>

    <!-- 移交组织管理员 -->
    <Modal v-model="transferModal.open" title="移交组织管理员" size="md">
      <div class="af-org-scope af-org-form">
        <p class="af-org-hint">移交后你会变成普通成员，立刻失去组织管理权限。对方必须已经是本组织成员。</p>
        <FormField label="移交给" required>
          <SelectField v-model="transferModal.memberID" :options="transferOptions" placeholder="选择成员" />
        </FormField>
        <p v-if="transferModal.error" class="af-org-error">{{ transferModal.error }}</p>
      </div>
      <template #footer>
        <div class="af-org-scope af-org-actions">
          <button type="button" class="af-btn" @click="transferModal.open = false">取消</button>
          <button type="button" class="af-btn af-btn--danger" :disabled="transferModal.saving" @click="saveTransfer">
            {{ transferModal.saving ? '移交中…' : '确认移交' }}
          </button>
        </div>
      </template>
    </Modal>

    <ConfirmDialog
      v-model="confirmState.open"
      :title="confirmState.title"
      :message="confirmState.message"
      confirm-text="删除"
      confirm-type="danger"
      @confirm="runConfirm"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import PageHeader from './PageHeader.vue'
import DataTable, { type DataTableColumn } from './DataTable.vue'
import EmptyState from './EmptyState.vue'
import TextField from './TextField.vue'
import SelectField from './SelectField.vue'
import FormField from './FormField.vue'
import Modal from './Modal.vue'
import CapsMatrix, { type CapsModule } from './CapsMatrix.vue'
import ConfirmDialog from './ConfirmDialog.vue'
import { resolveApiBase } from '../utils/api-base.js'

/** DataTable 的 rows 是 Record<string, unknown>，业务行都带索引签名。 */
interface OrgRow {
  [key: string]: unknown
  id: number
  name: string
  type: string
  role: string
}

interface MemberRow {
  [key: string]: unknown
  id: number
  user_id: number
  username: string
  nickname: string
  role: string
  department_id: number
  position_id: number
  permissions: string
}

interface DepartmentRow {
  [key: string]: unknown
  id: number
  parent_id: number
  name: string
  caps: string[]
}

interface PositionRow {
  [key: string]: unknown
  id: number
  code: string
  name: string
  department_id: number
  caps: string[]
}

interface OrgEffective {
  space_id: number
  user_id: number
  role: string
  department_id: number
  position_id: number
  source: string
  caps?: string[]
}

type TabKey = 'members' | 'departments' | 'positions' | 'settings'

const props = withDefaults(defineProps<{
  apiBase?: string
  title?: string
  description?: string
  /** 自定义请求函数：入参 path + init，返回已解包的 data。JWT 应用在这里加鉴权头。 */
  request?: (path: string, init?: RequestInit) => Promise<unknown>
}>(), {
  apiBase: resolveApiBase({ baseUrl: import.meta.env.BASE_URL }),
  title: '组织管理',
  description: '部门、岗位、成员与四层权限；组织上限决定所有人能拿到的天花板。',
  request: undefined,
})

const tabs: Array<{ key: TabKey; label: string }> = [
  { key: 'members', label: '成员' },
  { key: 'departments', label: '部门' },
  { key: 'positions', label: '岗位' },
  { key: 'settings', label: '设置' },
]

const tab = ref<TabKey>('members')
const orgs = ref<OrgRow[]>([])
const orgsLoading = ref(true)
const orgId = ref(0)
const org = computed(() => orgs.value.find((row) => row.id === orgId.value) || null)
const me = ref<OrgEffective | null>(null)
const members = ref<MemberRow[]>([])
const departments = ref<DepartmentRow[]>([])
const positions = ref<PositionRow[]>([])
const modules = ref<CapsModule[]>([])
const orgCaps = ref<string[]>([])
const matrixReady = ref(false)
const multiOrg = ref<boolean | null>(null)
const multiOrgSaving = ref(false)
const loading = ref(false)
const memberSearch = ref('')

const notice = ref<{ type: 'ok' | 'error'; text: string } | null>(null)
let noticeTimer: ReturnType<typeof setTimeout> | undefined

/** 连续切换组织时只认最后一次请求，避免旧响应覆盖新组织的数据。 */
let loadToken = 0

const isOrgAdmin = computed(() => me.value?.role === 'admin')
const isSuper = computed(() => me.value?.source === 'super')
const canManage = computed(() => isOrgAdmin.value || me.value?.role === 'manager')
const totalCapCount = computed(() => modules.value.reduce((sum, module) => sum + module.actions.length, 0))
const orgCapsLabel = computed(() => {
  if (!matrixReady.value) return '未配置'
  if (!totalCapCount.value) return '未收紧（全部能力）'
  return orgCaps.value.length < totalCapCount.value ? '已收紧' : '未收紧（全部能力）'
})

const orgOptions = computed(() => orgs.value.map((row) => ({ value: row.id, label: row.name })))
const adminMember = computed(() => members.value.find((row) => row.role === 'admin') || null)
const transferableMembers = computed(() => members.value.filter((row) => row.role !== 'admin'))

const memberColumns: DataTableColumn[] = [
  { key: 'username', label: '成员' },
  { key: 'role', label: '角色', width: '120px' },
  { key: 'department_id', label: '部门' },
  { key: 'position_id', label: '岗位' },
  { key: 'caps_source', label: '权限来源' },
]

const positionColumns: DataTableColumn[] = [
  { key: 'name', label: '岗位' },
  { key: 'department_id', label: '部门' },
  { key: 'member_count', label: '成员', width: '80px', align: 'right' },
  { key: 'caps', label: '权限', width: '80px', align: 'right' },
]

const filteredMembers = computed(() => {
  const keyword = memberSearch.value.trim().toLowerCase()
  if (!keyword) return members.value
  return members.value.filter((row) => {
    return `${row.username} ${row.nickname || ''}`.toLowerCase().includes(keyword)
  })
})

/** 部门树拍平成「深度 + 行」，渲染用（递归组件对模板来说太重）。 */
const departmentRows = computed(() => {
  const children = new Map<number, DepartmentRow[]>()
  for (const row of departments.value) {
    const parent = row.parent_id || 0
    const bucket = children.get(parent) || []
    bucket.push(row)
    children.set(parent, bucket)
  }
  const out: Array<DepartmentRow & { depth: number }> = []
  const walk = (parentID: number, depth: number) => {
    for (const row of children.get(parentID) || []) {
      out.push({ ...row, depth })
      walk(row.id, depth + 1)
    }
  }
  walk(0, 0)
  return out
})

const departmentOptions = computed(() => {
  return departmentRows.value.map((row) => ({
    value: row.id,
    label: '　'.repeat(row.depth) + row.name,
  }))
})

const positionRows = computed(() => {
  return positions.value.map((row) => ({
    ...row,
    member_count: members.value.filter((member) => member.position_id === row.id).length,
  }))
})

const positionOptions = computed(() => {
  return positions.value.map((row) => {
    const scope = row.department_id ? departmentName(row.department_id) : '组织直属'
    return { value: row.id, label: `${row.name}（${scope}）` }
  })
})

const orgModal = reactive({ open: false, name: '', saving: false, error: '' })

const memberModal = reactive({
  open: false,
  mode: 'invite' as 'invite' | 'edit',
  member: null as MemberRow | null,
  username: '',
  role: 'member',
  departmentID: '',
  positionID: '',
  saving: false,
  error: '',
})

const memberCapsModal = reactive({
  open: false,
  member: null as MemberRow | null,
  hasOverride: false,
  custom: false,
  selected: [] as string[],
  saving: false,
  error: '',
})

const departmentModal = reactive({
  open: false,
  mode: 'create' as 'create' | 'edit',
  id: 0,
  parentID: '0',
  name: '',
  caps: [] as string[],
  saving: false,
  error: '',
})

/** 编辑部门时，父级候选要排掉自己与整棵子树，否则后端会报成环。 */
const parentOptions = computed(() => {
  const blocked = new Set<number>()
  if (departmentModal.mode === 'edit' && departmentModal.id) {
    blocked.add(departmentModal.id)
    let changed = true
    while (changed) {
      changed = false
      for (const row of departments.value) {
        if (!blocked.has(row.id) && blocked.has(row.parent_id)) {
          blocked.add(row.id)
          changed = true
        }
      }
    }
  }
  return [
    { value: 0, label: '组织直属' },
    ...departmentRows.value
      .filter((row) => !blocked.has(row.id))
      .map((row) => ({ value: row.id, label: '　'.repeat(row.depth) + row.name })),
  ]
})

const inviteRoleOptions = [
  { value: 'member', label: '成员' },
  { value: 'manager', label: '管理者（可管成员与部门）' },
]

const transferOptions = computed(() => {
  return transferableMembers.value.map((row) => ({
    value: row.id,
    label: `${row.username}（${roleLabel(row.role)}）`,
  }))
})

const positionModal = reactive({
  open: false,
  mode: 'create' as 'create' | 'edit',
  id: 0,
  code: '',
  name: '',
  departmentID: '',
  caps: [] as string[],
  saving: false,
  error: '',
})

const orgCapsModal = reactive({ open: false, selected: [] as string[], saving: false, error: '' })
const transferModal = reactive({ open: false, memberID: '', saving: false, error: '' })
const confirmState = reactive({
  open: false,
  title: '',
  message: '',
  run: null as null | (() => Promise<void>),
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

function roleLabel(role?: string) {
  switch (role) {
    case 'admin': return '组织管理员'
    case 'manager': return '管理者'
    case 'member': return '成员'
    case 'restricted': return '受限'
    default: return '—'
  }
}

function initial(name: unknown) {
  return String(name || '?').slice(0, 1).toUpperCase()
}

function departmentName(id: number) {
  if (!id) return '—'
  const row = departments.value.find((item) => item.id === id)
  return row ? row.name : `#${id}`
}

function positionName(id: number) {
  if (!id) return '—'
  const row = positions.value.find((item) => item.id === id)
  return row ? row.name : `#${id}`
}

function departmentMemberCount(id: number) {
  return members.value.filter((row) => row.department_id === id).length
}

/** 成员权限来源：列表接口没有解析后的来源，这里按可推导的层给出说明。 */
function memberCapsLabel(row: MemberRow) {
  if (row.role === 'admin') return '组织全部'
  if (row.role === 'restricted') return '无（受限）'
  const override = parseCaps(row.permissions)
  if (override !== null) return `单独设置 ${override.length} 项`
  if (row.position_id) return '随岗位'
  if (row.department_id) return '随部门'
  return '随组织默认'
}

/** 空串表示没有覆盖（回落到岗位/部门）；返回 null 与空数组是两种语义，别合并。 */
function parseCaps(raw: string): string[] | null {
  const text = String(raw || '').trim()
  if (!text) return null
  try {
    const keys = JSON.parse(text)
    return Array.isArray(keys) ? keys.filter((key): key is string => typeof key === 'string') : null
  } catch {
    return null
  }
}

function canEditMember(row: MemberRow) {
  if (!canManage.value) return false
  if (row.role === 'admin') return isOrgAdmin.value
  if (isOrgAdmin.value) return true
  // 管理者只能动普通成员：管理员与其他管理者都要组织管理员操作。
  return row.role === 'member' || row.role === 'restricted'
}

function canRemoveMember(row: MemberRow) {
  if (!canManage.value) return false
  if (row.role === 'admin') return false
  if (isOrgAdmin.value) return true
  return row.role === 'member' || row.role === 'restricted'
}

async function loadOrgs(preferredId?: number) {
  orgsLoading.value = true
  try {
    // all=1 只有超级管理员会真的看到全部；其他角色后端按成员关系返回。
    const data = await api<OrgRow[]>('/orgs?all=1')
    orgs.value = data || []
    const wanted = preferredId || orgId.value
    const next = orgs.value.some((row) => row.id === wanted) ? wanted : (orgs.value[0]?.id || 0)
    if (next) {
      await loadOrg(next)
    } else {
      orgId.value = 0
      me.value = null
    }
  } catch (err) {
    showNotice('error', '读取组织列表失败：' + errorText(err))
  } finally {
    orgsLoading.value = false
  }
}

async function loadOrg(id: number) {
  const token = ++loadToken
  orgId.value = id
  loading.value = true
  try {
    const [meData, memberData, departmentData, positionData] = await Promise.all([
      api<OrgEffective>(`/orgs/${id}/me`),
      api<MemberRow[]>(`/orgs/${id}/members`),
      api<{ items: DepartmentRow[] }>(`/orgs/${id}/departments`),
      api<{ items: PositionRow[] }>(`/orgs/${id}/positions`),
    ])
    if (token !== loadToken) return
    me.value = meData || null
    members.value = memberData || []
    departments.value = departmentData?.items || []
    positions.value = positionData?.items || []
  } catch (err) {
    if (token !== loadToken) return
    me.value = null
    members.value = []
    departments.value = []
    positions.value = []
    modules.value = []
    orgCaps.value = []
    matrixReady.value = false
    showNotice('error', '读取组织失败：' + errorText(err))
  } finally {
    if (token === loadToken) loading.value = false
  }
  if (token === loadToken) loadMatrix(id)
}

/**
 * 能力矩阵与组织上限单独取：应用没配置矩阵时这两个接口会 503，
 * 这时候成员、部门、岗位仍然应该能管理，只是权限编辑入口隐藏。
 */
async function loadMatrix(id: number) {
  const token = loadToken
  try {
    const [permissions, caps] = await Promise.all([
      api<{ modules: CapsModule[] }>(`/orgs/${id}/permissions`),
      api<{ caps: string[] }>(`/orgs/${id}/caps`),
    ])
    if (token !== loadToken) return
    modules.value = permissions?.modules || []
    orgCaps.value = caps?.caps || []
    matrixReady.value = modules.value.length > 0
  } catch {
    if (token !== loadToken) return
    modules.value = []
    orgCaps.value = []
    matrixReady.value = false
  }
}

async function loadSettings() {
  try {
    const data = await api<{ multi_org: boolean }>('/orgs/settings')
    multiOrg.value = !!data?.multi_org
  } catch {
    multiOrg.value = null
  }
}

function chooseOrg(value: string) {
  const id = Number(value)
  if (id && id !== orgId.value) loadOrg(id)
}

function reload() {
  loadOrgs()
  loadSettings()
}

function openCreateOrg() {
  Object.assign(orgModal, { open: true, name: '', saving: false, error: '' })
}

async function saveOrg() {
  const name = orgModal.name.trim()
  orgModal.error = ''
  if (!name) {
    orgModal.error = '请填写组织名称'
    return
  }
  orgModal.saving = true
  try {
    const created = await api<{ id: number }>('/orgs', {
      method: 'POST',
      body: JSON.stringify({ name, type: 'organization' }),
    })
    orgModal.open = false
    showNotice('ok', `组织「${name}」已创建`)
    await loadOrgs(created?.id)
  } catch (err) {
    orgModal.error = errorText(err)
  } finally {
    orgModal.saving = false
  }
}

function openInvite() {
  Object.assign(memberModal, {
    open: true, mode: 'invite', member: null, username: '',
    role: 'member', departmentID: '', positionID: '', saving: false, error: '',
  })
}

function openEditMember(row: MemberRow) {
  Object.assign(memberModal, {
    open: true, mode: 'edit', member: row, username: row.username,
    role: row.role, departmentID: row.department_id ? String(row.department_id) : '',
    positionID: row.position_id ? String(row.position_id) : '', saving: false, error: '',
  })
}

async function saveMember() {
  memberModal.error = ''
  const departmentID = Number(memberModal.departmentID) || 0
  const positionID = Number(memberModal.positionID) || 0
  const username = memberModal.username.trim()
  if (memberModal.mode === 'invite' && !username) {
    memberModal.error = '请填写账号用户名'
    return
  }
  memberModal.saving = true
  try {
    if (memberModal.mode === 'invite') {
      await api(`/orgs/${orgId.value}/members`, {
        method: 'POST',
        body: JSON.stringify({
          username,
          role: isOrgAdmin.value ? memberModal.role : 'member',
          department_id: departmentID,
          position_id: positionID,
        }),
      })
      showNotice('ok', `已邀请 ${username}`)
    } else if (memberModal.member) {
      const body: Record<string, unknown> = { department_id: departmentID, position_id: positionID }
      if (isOrgAdmin.value) body.role = memberModal.role
      await api(`/orgs/${orgId.value}/members/${memberModal.member.id}`, {
        method: 'PATCH',
        body: JSON.stringify(body),
      })
      showNotice('ok', '成员已更新')
    }
    memberModal.open = false
    await loadOrg(orgId.value)
  } catch (err) {
    memberModal.error = errorText(err)
  } finally {
    memberModal.saving = false
  }
}

function openMemberCaps(row: MemberRow) {
  const override = parseCaps(row.permissions)
  Object.assign(memberCapsModal, {
    open: true, member: row, hasOverride: override !== null, custom: override !== null,
    selected: override || [], saving: false, error: '',
  })
}

async function saveMemberCaps() {
  const row = memberCapsModal.member
  if (!row) return
  memberCapsModal.saving = true
  memberCapsModal.error = ''
  try {
    const permissions = memberCapsModal.custom ? JSON.stringify(memberCapsModal.selected) : ''
    await api(`/orgs/${orgId.value}/members/${row.id}`, {
      method: 'PATCH',
      body: JSON.stringify({ permissions }),
    })
    memberCapsModal.open = false
    showNotice('ok', memberCapsModal.custom ? '单独权限已保存' : '已恢复跟随岗位/部门')
    await loadOrg(orgId.value)
  } catch (err) {
    memberCapsModal.error = errorText(err)
  } finally {
    memberCapsModal.saving = false
  }
}

function openCreateDepartment(parentID: number) {
  Object.assign(departmentModal, {
    open: true, mode: 'create', id: 0, parentID: String(parentID), name: '', caps: [],
    saving: false, error: '',
  })
}

function openEditDepartment(row: DepartmentRow) {
  Object.assign(departmentModal, {
    open: true, mode: 'edit', id: row.id, parentID: String(row.parent_id || 0), name: row.name,
    caps: [...(row.caps || [])], saving: false, error: '',
  })
}

async function saveDepartment() {
  const name = departmentModal.name.trim()
  departmentModal.error = ''
  if (!name) {
    departmentModal.error = '请填写部门名称'
    return
  }
  departmentModal.saving = true
  try {
    const payload = { name, parent_id: Number(departmentModal.parentID) || 0, caps: departmentModal.caps }
    if (departmentModal.mode === 'create') {
      await api(`/orgs/${orgId.value}/departments`, { method: 'POST', body: JSON.stringify(payload) })
      showNotice('ok', '部门已创建')
    } else {
      await api(`/orgs/${orgId.value}/departments/${departmentModal.id}`, {
        method: 'PATCH',
        body: JSON.stringify(payload),
      })
      showNotice('ok', '部门已保存')
    }
    departmentModal.open = false
    await loadOrg(orgId.value)
  } catch (err) {
    departmentModal.error = errorText(err)
  } finally {
    departmentModal.saving = false
  }
}

function openCreatePosition() {
  Object.assign(positionModal, {
    open: true, mode: 'create', id: 0, code: '', name: '', departmentID: '', caps: [],
    saving: false, error: '',
  })
}

function openEditPosition(row: PositionRow) {
  Object.assign(positionModal, {
    open: true, mode: 'edit', id: row.id, code: row.code, name: row.name,
    departmentID: row.department_id ? String(row.department_id) : '',
    caps: [...(row.caps || [])], saving: false, error: '',
  })
}

async function savePosition() {
  positionModal.error = ''
  const name = positionModal.name.trim()
  if (!name) {
    positionModal.error = '请填写岗位名称'
    return
  }
  const code = positionModal.code.trim()
  if (positionModal.mode === 'create' && !code) {
    positionModal.error = '请填写岗位编码'
    return
  }
  const departmentID = Number(positionModal.departmentID) || 0
  positionModal.saving = true
  try {
    if (positionModal.mode === 'create') {
      await api(`/orgs/${orgId.value}/positions`, {
        method: 'POST',
        body: JSON.stringify({ code, name, department_id: departmentID, caps: positionModal.caps }),
      })
      showNotice('ok', '岗位已创建')
    } else {
      await api(`/orgs/${orgId.value}/positions/${positionModal.id}`, {
        method: 'PATCH',
        body: JSON.stringify({ name, department_id: departmentID, caps: positionModal.caps }),
      })
      showNotice('ok', '岗位已保存')
    }
    positionModal.open = false
    await loadOrg(orgId.value)
  } catch (err) {
    positionModal.error = errorText(err)
  } finally {
    positionModal.saving = false
  }
}

function openOrgCaps() {
  Object.assign(orgCapsModal, {
    open: true, selected: [...orgCaps.value], saving: false, error: '',
  })
}

async function saveOrgCaps() {
  orgCapsModal.saving = true
  orgCapsModal.error = ''
  try {
    const data = await api<{ caps: string[] }>(`/orgs/${orgId.value}/caps`, {
      method: 'PUT',
      body: JSON.stringify({ caps: orgCapsModal.selected }),
    })
    orgCaps.value = data?.caps || []
    orgCapsModal.open = false
    showNotice('ok', '组织权限上限已保存')
  } catch (err) {
    orgCapsModal.error = errorText(err)
  } finally {
    orgCapsModal.saving = false
  }
}

function openTransfer() {
  Object.assign(transferModal, { open: true, memberID: '', saving: false, error: '' })
}

async function saveTransfer() {
  const memberID = Number(transferModal.memberID) || 0
  transferModal.error = ''
  if (!memberID) {
    transferModal.error = '请选择要移交的成员'
    return
  }
  transferModal.saving = true
  try {
    await api(`/orgs/${orgId.value}/admin/transfer`, {
      method: 'POST',
      body: JSON.stringify({ member_id: memberID }),
    })
    transferModal.open = false
    showNotice('ok', '已移交组织管理员，你现在的角色是成员')
    await loadOrgs(orgId.value)
  } catch (err) {
    transferModal.error = errorText(err)
  } finally {
    transferModal.saving = false
  }
}

async function toggleMultiOrg() {
  if (multiOrg.value === null) return
  const next = !multiOrg.value
  multiOrgSaving.value = true
  try {
    const data = await api<{ multi_org: boolean }>('/orgs/settings', {
      method: 'PUT',
      body: JSON.stringify({ multi_org: next }),
    })
    multiOrg.value = !!data?.multi_org
    showNotice('ok', next ? '已开启多组织' : '已关闭多组织：部署里只能保留一个组织')
  } catch (err) {
    showNotice('error', errorText(err))
  } finally {
    multiOrgSaving.value = false
  }
}

function askConfirm(title: string, message: string, run: () => Promise<void>) {
  Object.assign(confirmState, { open: true, title, message, run })
}

async function runConfirm() {
  const run = confirmState.run
  confirmState.open = false
  confirmState.run = null
  if (run) await run()
}

function askRemoveMember(row: MemberRow) {
  askConfirm(
    '移出成员',
    `把「${row.username}」移出组织后，他立刻失去这个组织的全部数据与权限。确定继续吗？`,
    async () => {
      try {
        await api(`/orgs/${orgId.value}/members/${row.id}`, { method: 'DELETE' })
        showNotice('ok', '成员已移出')
        await loadOrg(orgId.value)
      } catch (err) {
        showNotice('error', errorText(err))
      }
    },
  )
}

function askDeleteDepartment(row: DepartmentRow) {
  askConfirm(
    '删除部门',
    `删除「${row.name}」后不可恢复。部门下还有子部门、成员或岗位时不能删除。`,
    async () => {
      try {
        await api(`/orgs/${orgId.value}/departments/${row.id}`, { method: 'DELETE' })
        showNotice('ok', '部门已删除')
        await loadOrg(orgId.value)
      } catch (err) {
        showNotice('error', errorText(err))
      }
    },
  )
}

function askDeletePosition(row: PositionRow) {
  askConfirm(
    '删除岗位',
    `删除「${row.name}」后不可恢复。岗位上还有成员时不能删除。`,
    async () => {
      try {
        await api(`/orgs/${orgId.value}/positions/${row.id}`, { method: 'DELETE' })
        showNotice('ok', '岗位已删除')
        await loadOrg(orgId.value)
      } catch (err) {
        showNotice('error', errorText(err))
      }
    },
  )
}

onMounted(() => {
  loadOrgs()
  loadSettings()
})

onBeforeUnmount(() => {
  if (noticeTimer) clearTimeout(noticeTimer)
})
</script>

<style scoped>
/* 基础规则写全视觉，媒体查询只放手机端差异。 */
.af-org,
.af-org-scope {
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
  color: var(--af-text);
  font-size: 13px;
}
.af-org {
  display: grid;
  gap: 12px;
  min-width: 0;
}
.af-org-scope { min-width: 0; }

.af-org-notice {
  margin: 0;
  padding: 8px 12px;
  border-radius: var(--af-radius);
  font-size: 12.5px;
  line-height: 1.5;
}
.af-org-notice.is-ok { background: #ecfdf5; color: #047857; border: 1px solid #a7f3d0; }
.af-org-notice.is-error { background: #fef2f2; color: #b91c1c; border: 1px solid #fecaca; }

.af-org-skeleton { display: grid; gap: 8px; padding: 4px 0; }
.af-org-skeleton--inline { padding: 12px 14px; }
.af-org-skeleton__bar {
  height: 44px;
  border-radius: 10px;
  background: linear-gradient(90deg, #eef2f7 25%, #e2e8f0 37%, #eef2f7 63%);
  background-size: 400% 100%;
  animation: af-org-shimmer 1.4s ease infinite;
}
@keyframes af-org-shimmer {
  0% { background-position: 100% 50%; }
  100% { background-position: 0 50%; }
}

/* 组织上下文条 */
.af-org-bar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 10px 14px;
  padding: 10px 12px;
  border: 1px solid var(--af-border);
  border-radius: var(--af-radius);
  background: var(--af-surface);
  box-shadow: var(--af-shadow);
}
.af-org-bar__pick {
  display: flex;
  align-items: center;
  gap: 8px;
  flex: 1 1 260px;
  min-width: 0;
  max-width: 380px;
}
.af-org-bar__label {
  flex: 0 0 auto;
  color: var(--af-muted);
  font-size: 12px;
}
.af-org-bar__meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px 10px;
  margin-left: auto;
}
.af-org-count {
  color: var(--af-muted);
  font-size: 12px;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}

/* 标签页 */
.af-org-tabs {
  display: inline-flex;
  gap: 4px;
  padding: 3px;
  width: fit-content;
  border-radius: 10px;
  background: var(--af-page);
}
.af-org-tab {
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
.af-org-tab.is-active {
  background: var(--af-surface);
  color: var(--af-text);
  box-shadow: 0 1px 2px rgba(15, 23, 42, 0.08);
}

/* 工具条 */
.af-org-toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  width: 100%;
}
.af-org-search { flex: 1 1 200px; max-width: 340px; min-width: 0; }
.af-org-hint { flex: 1 1 220px; color: var(--af-muted); font-size: 12px; line-height: 1.6; }
.af-org-muted { color: var(--af-muted); font-size: 12px; }

/* 成员单元格 */
.af-org-user { display: flex; align-items: center; gap: 8px; min-width: 0; }
.af-org-avatar {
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
.af-org-user__main { display: grid; gap: 1px; min-width: 0; }
.af-org-user__name { font-weight: 600; overflow-wrap: anywhere; }
.af-org-role { display: grid; gap: 1px; min-width: 0; }
.af-org-role__name { font-weight: 600; }

.af-org-badge {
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
.af-org-badge.is-admin { background: color-mix(in srgb, var(--af-primary) 12%, transparent); color: var(--af-primary); }
.af-org-badge.is-manager { background: #fff7ed; color: #c2410c; }

/* 面板：部门 / 设置共用 */
.af-org-panel {
  border: 1px solid var(--af-border);
  border-radius: var(--af-radius);
  background: var(--af-surface);
  box-shadow: var(--af-shadow);
  overflow: hidden;
}
.af-org-panel__head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
  padding: 12px 14px;
  border-bottom: 1px solid var(--af-border);
}
.af-org-panel__title { min-width: 0; }
.af-org-panel__title h2 {
  margin: 0;
  font-size: 13.5px;
  font-weight: 650;
}
.af-org-panel__title p {
  margin: 4px 0 0;
  max-width: 70ch;
  color: var(--af-muted);
  font-size: 12px;
  line-height: 1.6;
}
.af-org-settings { display: grid; gap: 12px; }

/* 部门树：用缩进 + 竖向引导线表达层级，不做递归组件 */
.af-tree {
  margin: 0;
  padding: 0;
  list-style: none;
}
.af-tree__row {
  --af-indent: 14px;
  position: relative;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 6px 12px;
  padding: 10px 14px 10px calc(14px + var(--af-depth, 0) * var(--af-indent));
  border-bottom: 1px solid var(--af-border);
}
/* 每一层画一条竖线：深一层多一条，层级比纯缩进更好认 */
.af-tree__row::before {
  content: "";
  position: absolute;
  top: 0;
  bottom: 0;
  left: 14px;
  width: max(calc(var(--af-depth, 0) * var(--af-indent) - 6px), 0px);
  background-image: repeating-linear-gradient(to right, var(--af-border) 0 1px, transparent 1px var(--af-indent));
  pointer-events: none;
}
.af-tree__row:last-child { border-bottom: 0; }
.af-tree__row:hover { background: color-mix(in srgb, var(--af-primary) 3%, transparent); }
.af-tree__main {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  min-width: 0;
}
.af-tree__dot {
  flex: 0 0 auto;
  width: 5px;
  height: 5px;
  border-radius: 999px;
  background: color-mix(in srgb, var(--af-primary) 45%, #cbd5e1);
}
.af-tree__name { font-weight: 600; overflow-wrap: anywhere; }
.af-tree__meta {
  color: var(--af-muted);
  font-size: 11.5px;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
}
.af-tree__actions { display: flex; gap: 2px; flex: 0 0 auto; }

/* 设置行 */
.af-org-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 8px 12px;
  padding: 12px 14px;
}
.af-org-row + .af-org-row { border-top: 1px solid var(--af-border); }
.af-org-row__main { display: grid; gap: 2px; min-width: 0; }
.af-org-row__main strong { font-size: 13px; font-weight: 600; }

.af-facts {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 1px;
  margin: 0;
  background: var(--af-border);
}
.af-facts__row {
  display: grid;
  gap: 2px;
  padding: 10px 14px;
  background: var(--af-surface);
}
.af-facts__row dt { color: var(--af-muted); font-size: 11.5px; }
.af-facts__row dd { margin: 0; font-size: 13px; font-weight: 550; overflow-wrap: anywhere; }

/* 开关 */
.af-switch {
  position: relative;
  flex: 0 0 auto;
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
.af-switch:disabled { opacity: 0.55; cursor: not-allowed; }
.af-switch:focus-visible::before { outline: 2px solid var(--af-primary); outline-offset: 2px; }

/* 弹窗内表单 */
.af-org-form { display: grid; gap: 12px; }
.af-org-actions { display: flex; gap: 8px; }
.af-org-error { margin: 0; color: var(--af-danger); font-size: 12.5px; line-height: 1.5; }
.af-org-check {
  display: flex;
  align-items: center;
  gap: 8px;
  min-height: 36px;
  padding: 2px 4px;
  border-radius: 8px;
  font-size: 13px;
  cursor: pointer;
}
.af-org-check input { flex: 0 0 auto; width: 18px; height: 18px; accent-color: var(--af-primary); }
.af-org-check__main { flex: 1; min-width: 0; }
.af-org-switch-row {
  margin-bottom: 10px;
  padding: 8px 10px;
  background: var(--af-page);
  border-radius: 10px;
}
.af-org-effective { display: grid; gap: 4px; padding: 2px 0; }
.af-org-note { margin: -4px 0 8px; line-height: 1.6; }

/* 按钮 */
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
.af-btn--danger { background: var(--af-danger); border-color: var(--af-danger); color: #fff; }
.af-btn--link {
  min-height: 32px;
  padding: 0 6px;
  border: 0;
  background: transparent;
  color: var(--af-primary);
}
.af-btn--link.is-danger { color: var(--af-danger); }
.af-btn:focus-visible,
.af-org-tab:focus-visible { outline: 2px solid var(--af-primary); outline-offset: 2px; }

@media (max-width: 639px) {
  .af-org-tabs { width: 100%; }
  .af-org-tab { flex: 1; min-height: 32px; padding: 0 6px; font-size: 12.5px; }
  .af-org-bar { gap: 8px; padding: 10px; }
  .af-org-bar__pick { flex: 1 1 100%; max-width: none; }
  .af-org-bar__meta { margin-left: 0; }
  .af-org-count { font-size: 11.5px; }
  .af-org-toolbar { gap: 6px; }
  .af-org-toolbar .af-btn { min-height: 32px; padding: 0 10px; font-size: 12.5px; }
  .af-org-hint { flex: 1 1 100%; }
  .af-org-panel__head { flex-direction: column; align-items: stretch; gap: 8px; padding: 12px; }
  .af-org-panel__head .af-btn { align-self: flex-start; }
  .af-org-search { flex: 1 1 160px; max-width: none; }
  .af-tree__row {
    --af-indent: 10px;
    padding: 10px 12px 10px calc(12px + var(--af-depth, 0) * var(--af-indent));
  }
  .af-tree__row::before { left: 12px; }
  .af-tree__actions { width: 100%; justify-content: flex-end; }
  .af-tree__meta { font-size: 11px; }
  .af-facts { grid-template-columns: minmax(0, 1fr); }
  .af-org-row { padding: 12px; }
  .af-org-avatar { width: 24px; height: 24px; font-size: 11px; }
  .af-org-check { min-height: 40px; font-size: 12.5px; }
}
</style>
