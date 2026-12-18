# 统一登录流程与权限规范（2026-12-18 定稿）

> 适用：使用 fungo 底座、带飞牛统一网关入口的所有应用。
> 来源：积分管家 v0.3.3–v0.3.5 的登录流程改造。用户 2026-12-18 晚确认「今晚做的登录流程和逻辑没有问题了」，并要求「以后的应用都照着逻辑来做来实现」。
> 参考实现：points-hub 的 server/pointshub/unified_login.go、fnos_state.go、admin.go，web/src/views/member/Login.vue、web/src/views/admin/Pending.vue、Users.vue。
> 底座契约：fungo core/user（用户、注册、飞牛登录）、core/server（双入口）、core/sysconfig（allow_register）。本文同步一份在 fungo/docs/unified-login-flow.md。
> 与 2026-10-16 的旧《飞牛NAS账号登录实现说明》冲突时，以本文为准。

## 1. 核心原则（硬规矩）

1. **一个统一登录入口 /login**：管理员与成员共用，不再保留各自独立的登录页（旧 /a/login 改为重定向 /login，删除旧 admin/Login.vue）。账号输入支持用户名、邮箱、手机号（成员可用编号），后端自动识别。
2. **首次安装必须显式创建超级管理员**：库里没有账号（setup-required=true）时，登录页默认就是「创建超级管理员」表单；不能靠飞牛授权自动生成第一个管理员。
3. **超级管理员全系统只有一个**：唯一性由 super_admin_slot 唯一索引保证。旧版本按 role=admin 判断、没有槽位的「假超管」在迁移时降为普通用户。前端/后端都用「role=admin 且有超管槽位」判定超管。
4. **飞牛身份只在显式确认后使用**：用户点「使用 NAS 登录」→ 读出当前飞牛账号并显示授权弹窗 → 点「授权」之后，才能读取 X-Trim-* 并换应用会话。账号密码登录/注册绝不读取网关注入身份，也绝不自动绑定（见 fnos-login-explicit-only 记忆）。
5. **飞牛授权新建的账号默认是普通用户**：role=user、无后台权限。只有首次安装（库里还没有账号）时的第一个账号才是超级管理员。飞牛账号是不是 NAS 管理员（fnos_is_admin）不等于应用管理员，不再据此授管理员。
6. **无后台权限不等于登录失败**：登录得到管理员令牌后，前端调 /pointshub/admin/overview 发现没有权限（403）则跳 /a/pending「等待管理员授权」页；超级管理员在「管理员权限」页勾选权限后，用户点「刷新权限」即可进 /a/overview。
7. **自助注册统一受 allow_register 开关控制**：关闭时，未绑定的飞牛账号不能「创建应用账号」也不能「跳过，暂不绑定」，只允许「绑定已有账号」，并显示「当前未开放注册功能，请联系管理员开通账号」。绑定已有账号不受该开关限制；首次无账号时的创建超级管理员也不受限制。
8. **邮箱/手机号登录必须用 database.FindUserByLogin 取回真实用户**，不能只按 username 查（曾因此生成 uid=0 的无效令牌 → 后台 401）。

## 2. 登录页状态机

前端登录页（参考 Login.vue）只有三种状态：step = register | login | unbound。

```text
/login（页面进来先 GET /api/auth/setup-required）
├─ setup_required=true → step=register 「创建超级管理员」
│   ├─ 单账号框 + 密码 + 确认密码 → POST /api/auth/register → 超级管理员 → /a/overview
│   └─ 使用 NAS 登录 → 授权弹窗 → 授权 → 仍停留在 register，显示
│      「已授权飞牛账号「xxx」，创建时会绑定该飞牛账号」
│      ├─ 填账号+密码创建 → 超级管理员并绑定该飞牛账号 → /a/overview
│      └─ 「跳过，暂不绑定，先用飞牛身份进入」→ 纯飞牛身份超级管理员 → /a/overview
└─ setup_required=false → step=login 「登录」
    ├─ 账号/邮箱/手机号 + 密码 → POST /api/pointshub/auth/login
    │   ├─ kind=admin → 校验后台权限 → 有权限 /a/overview；无权限 /a/pending
    │   └─ kind=member → /m
    └─ 使用 NAS 登录 → 授权弹窗 → 授权
        ├─ admin_bound  → 管理员登录（可进 /a/overview，无权限 /a/pending）
        ├─ member_bound → 成员端登录 /m
        ├─ first_admin_required → 回到 register（已授权飞牛账号）
        └─ 未绑定 → step=unbound 「绑定应用账号」
            ├─ can_register=true：创建应用账号 / 绑定已有账号 / 跳过，暂不绑定
            └─ can_register=false：提示当前未开放注册功能 + 绑定已有账号 + 退出到登录页面
```

### 2.1 「创建超级管理员」页

- 默认首屏（空库）就是它，不是登录页。
- 只有一个「账号」输入框（placeholder：账号 / 邮箱 / 手机号），自动识别邮箱/手机号/普通账号，**不再有独立的邮箱、手机号栏**；有密码（至少 6 位）与确认密码。
- 提交 POST /api/auth/register，body 支持 {account, password}（也兼容 username/email/phone）。成功后 setAdminToken 并进 /a/overview。
- 页面还有「使用 NAS 登录」入口；授权后文案变成「已授权飞牛账号「xxx」，创建时会绑定该飞牛账号」，并出现「跳过，暂不绑定，先用飞牛身份进入」。
- 「跳过」走 /api/auth/fnos/bind，mode=register，username=auto_username，password 为空，创建纯飞牛身份账号（无密码，之后可在个人中心「设置账号」里补本地登录方式）。

### 2.2 普通登录页

- 输入框 placeholder：「账号 / 邮箱 / 手机号（成员可用编号）」，密码，登录按钮；原生 form + type=submit（回车可提交，登录页通用规范）。
- 登录调用 POST /api/pointshub/auth/login，body {account, password, captcha_id?, captcha_code?}。
  - 先试 user.Login（管理员账号），成功返回 {kind:"admin", token, name, redirect:"/a/overview"} → 再调 /pointshub/admin/overview；成功进 /a/overview，403 进 /a/pending。
  - 再试成员账号密码（member_login_mode 不是 query_code 时）；成功返回 {kind:"member", token, redirect:"/m", member:...}。
- 成员登录模式沿用现有三种：
  - account_password（默认）：账号密码，成员可填编号/邮箱/手机号等；
  - employee_password：输入框标签「工号 / 管理员账号」；
  - query_code：管理员登录表单 + 「成员请用查询码登录 → /q」。
- 登录失败统一提示「账号或密码错误」，不要吞错；返回里有 kind 时只按 kind 跳转。**不要用响应里的 role 当权限**。
- 密码错误按账号+IP 次数锁定（沿用底座 login_guard）。
- 忘记密码：提示「忘记密码请联系管理员」。

### 2.3 飞牛授权弹窗与未绑定页

- 只有点「使用 NAS 登录」时才 POST /api/pointshub/auth/fnos-state 读取当前飞牛账号；页面加载时绝不预取。该接口只在网关入口可用，直连端口应 404。
- 弹窗显示当前 fnos_username；只有「授权」「取消」两个按钮，**没有「使用其他账号」**；点击遮罩不关闭；PC 端居中；手机端仍是底部抽屉。
- 点「授权」后按 fnos-state 的字段分流：
  - admin_bound=true：POST /api/auth/fnos/login 管理员登录 → 若 overview 403 则 /a/pending；
  - member_bound=true：POST /api/pointshub/member/fnos-login → /m；
  - first_admin_required=true：step=register，并标记 fnosAuthorized，显示已授权账号；
  - 否则：step=unbound。
- 未绑定页标题「绑定应用账号」，说明：「这个飞牛账号还没有绑定应用账号。创建后默认为普通用户，由超级管理员在后台「管理员权限」里设置角色和权限。」
  - can_register=true：「创建应用账号」「绑定已有账号」「跳过，暂不绑定，直接用飞牛身份进入」；
  - can_register=false：「当前未开放注册功能，请联系管理员开通账号」；只留「绑定已有账号」，无创建、无跳过；有「退出到登录页面」链接（重置状态回 step=login）。
  - 「创建应用账号」表单：账号（账号 / 邮箱 / 手机号）+ 密码（≥6 位）+ 确认密码；创建后角色为 user。
  - 「绑定已有账号」：账号（账号 / 邮箱 / 手机号）+ 密码；先试管理员 /api/auth/fnos/bind mode=bind，再试成员 /pointshub/member/fnos-login mode=bind。
  - 「跳过」：管理员账号走 /api/auth/fnos/bind mode=register、username=auto_username、password 留空；成员走 /pointshub/member/fnos-login mode=register；结果默认普通用户（无后台权限）→ /a/pending。
- 未绑定创建/跳过使用 fnos_is_admin 分流到「管理员账号（users）」或「成员账号（members）」；**fnos_is_admin 只决定身份类别，不授予应用权限**。

### 2.4 等待管理员授权页（Pending）

- 路由 /a/pending（meta 需要管理员 token，不强制有权限）。文案「等待管理员授权」+ 说明 + 「刷新权限」+「退出登录」。
- 「刷新权限」重新请求 /pointshub/admin/overview：200 则进 /a/overview；403 留在本页。
- 超级管理员在「管理员权限」页（/a/users）把普通用户勾选权限后，该账号下一次请求即生效（权限每次实时算，不用重新登录）。

## 3. 超级管理员与管理员权限

- 超管判定：isSuperAdminUser(u) = u.Role == "admin" && u.SuperAdminSlot != nil。只有超管可以做管理员的建号/改权限/停用/删号/重置密码（requireSuperAdmin 硬校验）。
- 旧库迁移：UPDATE users SET role='user' WHERE role='admin' AND super_admin_slot IS NULL，启动时无条件执行一次（幂等），把旧版因飞牛管理员身份授过的「假超管」降为普通用户。
- 「管理员权限」页列出所有后台账号（users），包括 role=user 无权限账号；权限列为空显示「未授予后台权限」。
- 角色标签：超管、管理员（有任意权限）、普通用户（role=user）。修改权限用 PATCH /pointshub/admin/users/:id，body {name, perms:[...]}；perms 为空即退回普通用户。
- 新增管理员表单初始密码至少 8 位；首次创建超级管理员/飞牛授权建号密码至少 6 位（前端+后端一致校验）。管理类接口必须 403 给「该账号还没有后台权限，请让超级管理员在「管理员权限」里授予权限」，不能 401 吓成登录失败。
- 管理员权限页「飞牛绑定」列：adminUserView 返回已有字段 fnos_bound（u.FnOSUserID != nil），显示「已绑定 / 未绑定」。

## 4. 关键接口（积分管家参考实现）

| 接口 | 作用 | 关键字段/规则 |
|---|---|---|
| GET /api/auth/setup-required | 是否首次使用 | {setup_required}；userCount==0 |
| POST /api/auth/register | 建首个超级管理员 | {account, password} 或 username/email/phone；仅空库第一个是超管；手机号/邮箱自动识别 |
| POST /api/auth/login | 底座账密登录（username） | 账号密码；/api/pointshub/auth/login 才是统一的 account 登录 |
| POST /api/pointshub/auth/login | 统一登录（管理员+成员） | {account,password,captcha_id?,captcha_code?} → {kind:"admin"|"member", token, redirect, ...} |
| GET /api/auth/fnos/identity 或 POST /api/pointshub/auth/fnos-state | 授权前读当前飞牛身份 | 只读、不建号、不绑定、不发令牌；只用网关注入身份；返回 fnos_username、fnos_is_admin、admin_bound、member_bound、first_admin_required、can_register、auto_username |
| POST /api/auth/fnos/login | 已绑定账号用飞牛身份登录 | 必须已绑定；未绑定返回 binding_required；首次无账号 first_admin_required |
| POST /api/auth/fnos/bind | 授权确认后的建号/绑定 | {mode:"register"|"bind", username|account, password, email?, phone?}；register 的空密码=纯飞牛身份账号 |
| POST /api/pointshub/member/fnos-login | 成员端飞牛授权登录/绑定 | mode: login / register / bind；body 用 account |
| GET /api/pointshub/admin/overview | 后台权限验收 | 有权限 200；无后台权限 403 的 message 用于 pending 引导，不当作登录报错 |

- 上述 fungo 路由（/api/auth/*）只在网关入口存在；直连端口不注册 fnos 接口（双入口硬隔离）。
- 后端写入/读取登录标识统一走 database.FindUserByLogin（用户名→邮箱→手机号）；resolveLoginAccount 把「账号」输入框拆成 username/email/phone，邮箱前缀/手机号派生内部 username。
- 网关域登录成功后要种 HttpOnly 会话 Cookie（Path=网关前缀），前端 localStorage JWT + X-App-Token 兜底（详见 fnos-login-explicit-only）。
- allow_register 的语义：只控制「自助注册 + 未绑定飞牛身份创建账号」；不控制账号登录、绑定已有账号、首次无账号建超级管理员、管理员在后台建号。

## 5. 实现检查清单（新应用照做）

- [ ] 只有一个 /login 路由；删除旧 admin 登录页；/a/login 重定向。
- [ ] setup-required 为 true 时默认 register 页（单账号框 + 密码 + 确认密码），不是 login。
- [ ] 登录页有「使用 NAS 登录」按钮；只有点击后才请求 fnos 状态；授权弹窗显示当前飞牛账号、授权/取消、无使用其他账号、遮罩不关闭、PC 居中。
- [ ] 授权后按 admin_bound / member_bound / first_admin_required / 未绑定 四分支；未绑定区分 can_register。
- [ ] 关闭 allow_register 时：无创建、无跳过，只留绑定已有账号 + 「当前未开放注册功能」+ 退出到登录页。
- [ ] 首次超管唯一（super_admin_slot）、旧假超管迁移降权；飞牛授权新建默认 role=user。
- [ ] 无权限账号得管理员 token，前端 overview 403 → /a/pending；有「刷新权限 / 退出登录」；超管可在 /a/users 勾权限。
- [ ] 登录账号字段支持邮箱/手机号，取用户走 FindUserByLogin；后端不可只按 username 查。
- [ ] 飞牛状态接口只在网关入口存在；直连端口 404。
- [ ] 登录表单用原生 form + type=submit，回车可提交；同表单其它按钮 type=button。
- [ ] 管理员权限页显示「飞牛绑定」列（fnos_bound），已绑定/未绑定。

## 6. 验收矩阵（2026-12-18 已在 151 x86 / 30 ARM / 本机 8915 实测）

1. 全新安装 → /login 显示「创建超级管理员」；账号框输入邮箱注册 → /a/overview。
2. 有超管后 /login 显示登录页；NAS 授权弹窗正常（当前账号/授权/取消）。
3. 未绑定且 allow_register=true → 三选一创建/绑定/跳过；「跳过」得到普通用户 → /a/pending。
4. 未绑定且 allow_register=false → 只显示未开放注册提示 + 绑定已有账号；开启后恢复三个入口。
5. 「创建应用账号」用邮箱新建 → 普通用户 → /a/pending。
6. 超管在管理员权限给普通用户勾权限 → 用户点「刷新权限」→ /a/overview。
7. 「绑定已有账号」用邮箱+密码绑定 → 成功登录；再次 NAS 授权直接登录。
8. 邮箱+密码统一登录 → /a/overview（曾 401：uid=0 bug，改为 FindUserByLogin 后通过）。
9. 旧假超管迁移降为普通用户，只有一个真超管。
10. 管理员权限页同时显示「已绑定 / 未绑定」用户。
11. PC 弹窗垂直居中；手机端仍底部抽屉。

## 7. 相关文件

- 父仓库记忆：.agents/memory/fnos-unified-login-flow.md
- 底座文档：fungo/docs/unified-login-flow.md
- 相关旧记忆：.agents/memory/fnos-login-explicit-only.md、fnos-login-session.md、fnos-admin-claim-register.md
- 参考实现提交：points-hub b3c36bf（统一入口）、83c8cbf（唯一超管）、4ff07ea（默认普通用户）、f3ee992（注册开关）、b690f2e（pending）、be0f7f6（邮箱手机号查找）、cdf0a40/250c04f（v0.3.5 UI）
