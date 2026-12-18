package user

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/TechFunWay/fungo/core/audit"
	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/response"
	"github.com/TechFunWay/fungo/core/sysconfig"
	"github.com/TechFunWay/fungo/core/utils"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type fnOSGatewayContextKey struct{}

// MarkFnOSGateway marks a request connection that arrived through the fnOS
// Unix-socket gateway. TCP clients can send the same header names, so headers
// are only trusted when this marker was applied by server.Start's ConnContext.
func MarkFnOSGateway(ctx context.Context) context.Context {
	return context.WithValue(ctx, fnOSGatewayContextKey{}, true)
}

// IsFnOSGatewayRequest reports whether the request arrived on the fnOS gateway
// Unix socket (as opposed to the public TCP listener).
func IsFnOSGatewayRequest(r *http.Request) bool {
	return r.Context().Value(fnOSGatewayContextKey{}) == true
}

func parseUserID(c *gin.Context) (uint, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil || id == 0 {
		response.ErrorBadRequest(c, "无效的用户 ID")
		return 0, false
	}
	return uint(id), true
}

func handleSetupRequired(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var count int64
		if err := db.Model(&database.User{}).Count(&count).Error; err != nil {
			response.ErrorInternal(c, "检查初始化状态失败")
			return
		}
		response.Success(c, map[string]interface{}{
			"setup_required": count == 0,
		})
	}
}

func handleRegister(db *gorm.DB, gatewayPrefix string) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Username string `json:"username"`
			Account  string `json:"account"`
			Password string `json:"password" binding:"required"`
			Email    string `json:"email"`
			Phone    string `json:"phone"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请输入用户名和密码")
			return
		}
		username, email, phone := strings.TrimSpace(req.Username), req.Email, req.Phone
		if acct := strings.TrimSpace(req.Account); acct != "" {
			username, email, phone = resolveLoginAccount(db, acct)
		}

		secret := getJWTSecret(db)
		result, err := RegisterWithContact(db, username, req.Password, email, phone, secret)
		if err != nil {
			switch {
			case errors.Is(err, ErrRegisterDisabled):
				response.Error(c, http.StatusForbidden, response.CodeRegisterDisabled, err.Error())
			case errors.Is(err, ErrUserExists):
				response.Error(c, http.StatusConflict, response.CodeUserExists, err.Error())
			case errors.Is(err, ErrContactTaken):
				response.Error(c, http.StatusConflict, response.CodeUserExists, err.Error())
			case errors.Is(err, ErrPasswordTooShort), errors.Is(err, ErrPasswordTooLong):
				response.ErrorBadRequest(c, err.Error())
			case errors.Is(err, ErrUsernameLength), errors.Is(err, ErrUsernameCharset):
				response.ErrorBadRequest(c, err.Error())
			case errors.Is(err, ErrSetupInProgress):
				response.Error(c, http.StatusConflict, response.CodeConflict, err.Error())
			default:
				response.ErrorInternal(c, "注册失败")
			}
			return
		}

		// 网关域上 Authorization 头会被飞牛接入层拦截，种 HttpOnly 会话
		// Cookie 维持登录态（直连端口仍走 JWT，不种）。
		issueSessionCookie(c, db, gatewayPrefix, result)
		response.Success(c, result)
	}
}

// resolveLoginAccount 把统一的「账号」输入框拆成 username / email / phone：
//   - 含 @ → 当邮箱登录名，内部用户名由邮箱前缀派生一个空闲的；
//   - 纯手机号（6-15 位数字，可带 +）→ 当手机号登录名，用户名用 u+手机号；
//   - 其它 → 当普通用户名。
//
// 登录时 FindUserByLogin 会按 用户名 → 邮箱 → 手机号 依次匹配，所以用户只需要
// 输入同一个值就能登录，不需要分别填邮箱、手机号。
func resolveLoginAccount(db *gorm.DB, account string) (string, string, string) {
	account = strings.TrimSpace(account)
	if strings.Contains(account, "@") {
		e := database.NormalizeEmail(account)
		base := strings.Split(e, "@")[0]
		return deriveAccountUsername(db, base), e, ""
	}
	phone := database.NormalizePhone(account)
	if len(phone) >= 6 && len(phone) <= 20 {
		allDigits := true
		for i, r := range phone {
			if r < '0' || r > '9' {
				if !(i == 0 && r == '+') {
					allDigits = false
					break
				}
			}
		}
		if allDigits {
			return deriveAccountUsername(db, "u"+strings.TrimPrefix(phone, "+")), "", phone
		}
	}
	return account, "", ""
}

// deriveAccountUsername 取邮箱前缀/手机号派生的内部用户名：只保留 [a-z0-9_.-]，
// 不足 2 位补 user，已被占用就按 DeriveFreeFnOSUsername 的规则加后缀。
func deriveAccountUsername(db *gorm.DB, base string) string {
	base = strings.ToLower(strings.TrimSpace(base))
	var b strings.Builder
	for _, r := range base {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.' {
			b.WriteRune(r)
		}
	}
	out := b.String()
	if len(out) < 2 {
		out = "user"
	}
	if len(out) > 24 {
		out = out[:24]
	}
	return DeriveFreeFnOSUsername(db, out)
}

func handleLogin(db *gorm.DB, gatewayPrefix string) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Username    string `json:"username" binding:"required"`
			Password    string `json:"password" binding:"required"`
			PasswordMd5 string `json:"password_md5"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请输入用户名和密码")
			return
		}

		secret := getJWTSecret(db)
		result, err := LoginWithGuard(db, req.Username, req.Password, req.PasswordMd5, secret, c.ClientIP())
		if err != nil {
			var locked *LoginLockedError
			if errors.As(err, &locked) {
				retry := int(locked.RetryAfter.Seconds())
				if retry < 1 {
					retry = 1
				}
				c.Header("Retry-After", strconv.Itoa(retry))
				audit.Log(db, c, "login_locked", "user", 0, "登录失败次数过多，已临时锁定")
				response.Error(c, http.StatusTooManyRequests, response.CodeTooManyRequests, locked.Error())
				return
			}
			if errors.Is(err, ErrInvalidCredentials) {
				audit.Log(db, c, "login_failed", "user", 0, "用户名或密码错误")
			}
			response.Error(c, http.StatusUnauthorized, response.CodeInvalidCredentials, err.Error())
			return
		}

		// 网关域上 Authorization 头会被飞牛接入层拦截，种 HttpOnly 会话
		// Cookie 维持登录态（直连端口仍走 JWT，不种）。
		issueSessionCookie(c, db, gatewayPrefix, result)

		// Populate context so the audit entry is attributed to the logged-in user.
		if u, ok := result["user"].(map[string]interface{}); ok {
			if uid, ok := u["id"].(uint); ok {
				c.Set("userID", uid)
				c.Set("username", req.Username)
			}
		}
		audit.Log(db, c, "login", "user", c.GetUint("userID"), "用户登录")

		response.Success(c, result)
	}
}

// fnOSIdentity resolves the fnOS identity for this request. Requests arriving on
// the gateway's Unix socket carry the identity headers injected by the gateway
// and cannot be forged there. Requests on the public TCP listener must instead
// present a one-time ticket minted by the gateway; the SPA is handed over to
// that listener because the gateway intercepts the application's own
// Authorization credentials.
func fnOSIdentity(c *gin.Context) (FnOSIdentity, bool) {
	if identity, ok := GatewayFnOSIdentity(c); ok {
		return identity, true
	}
	ticket := c.GetHeader("X-FnOS-Ticket")
	if ticket == "" {
		response.ErrorUnauthorized(c, "请从飞牛桌面中的应用入口使用一键登录")
		return FnOSIdentity{}, false
	}
	identity, ok := lookupFnOSTicket(ticket)
	if !ok {
		response.ErrorUnauthorized(c, "飞牛登录凭证无效或已过期，请重新点击飞牛一键登录")
		return FnOSIdentity{}, false
	}
	identity.Username = NormalizeUsername(identity.Username)
	return identity, true
}

// GatewayFnOSIdentity 只读取网关注入的飞牛身份（X-Trim-*），不读一次性票据、
// 不写响应，供应用自己做分支（例如成员端用飞牛身份登录）。
//
// 直连入口会剥离 X-Trim-*，因此这里返回 false，应用据此保持「直连只认应用账号」。
func GatewayFnOSIdentity(c *gin.Context) (FnOSIdentity, bool) {
	if c.Request.Context().Value(fnOSGatewayContextKey{}) != true {
		return FnOSIdentity{}, false
	}
	uid, err := strconv.ParseUint(c.GetHeader("X-Trim-Userid"), 10, 32)
	username := c.GetHeader("X-Trim-Username")
	if err != nil || uid == 0 || username == "" {
		return FnOSIdentity{}, false
	}
	return FnOSIdentity{
		UserID: uint(uid),
		// 登录名统一小写（NormalizeUsername 的注释有跨库原因），网关头原样传大小写不影响匹配。
		Username: NormalizeUsername(username),
		IsAdmin:  c.GetHeader("X-Trim-Isadmin") == "true",
	}, true
}

func setLoginAuditContext(c *gin.Context, result map[string]interface{}) {
	user, ok := result["user"].(map[string]interface{})
	if !ok {
		return
	}
	if uid, ok := user["id"].(uint); ok {
		c.Set("userID", uid)
	}
	if username, ok := user["username"].(string); ok {
		c.Set("username", username)
	}
}

func handleFnOSIdentity(db *gorm.DB, gatewayPrefix string) gin.HandlerFunc {
	return func(c *gin.Context) {
		// 飞牛授权流程的会话归飞牛登录所有：先清残留的账密会话 Cookie。
		clearSessionCookie(c, gatewayPrefix)
		identity, ok := fnOSIdentity(c)
		if !ok {
			return
		}
		// 库里一个账号都没有时，登录页要直接给出「创建超级管理员」表单：
		// 第一个账号必须显式创建（2026-12-18 用户定调），不能靠飞牛身份开通。
		var userCount int64
		if err := db.Model(&database.User{}).Count(&userCount).Error; err != nil {
			response.ErrorInternal(c, "检查应用账号状态失败")
			return
		}
		// 这个飞牛身份是否已经绑定了应用账号（含"跳过建号"自动开的纯飞牛账号）。
		// 登录页据此决定是直接登录、还是先给出绑定/创建入口。
		var boundUser database.User
		bound := db.Where("fn_os_user_id = ?", identity.UserID).First(&boundUser).Error == nil
		canRegister := userCount == 0
		if !canRegister {
			if v, cfgErr := sysconfig.GetConfig(db, "allow_register", 0); cfgErr == nil && v == "true" {
				canRegister = true
			}
		}
		response.Success(c, map[string]interface{}{
			"fnos_username": identity.Username,
			// 是否飞牛管理员：登录页据此在「未绑定」时给出「创建管理员并绑定」入口。
			"fnos_is_admin":        identity.IsAdmin,
			"first_admin_required": userCount == 0,
			"bound":                bound,
			"can_register":         canRegister,
			"has_accounts":         userCount > 0,
			"auto_username":        DeriveFreeFnOSUsername(db, identity.Username),
		})
	}
}

func handleFnOSLogin(db *gorm.DB, gatewayPrefix string) gin.HandlerFunc {
	return func(c *gin.Context) {
		// 飞牛授权流程的会话归本次登录所有：先清掉可能残留的账密会话
		// Cookie，成功后按新令牌重种。
		clearSessionCookie(c, gatewayPrefix)
		identity, ok := fnOSIdentity(c)
		if !ok {
			return
		}
		ticket := c.GetHeader("X-FnOS-Ticket")
		if !acquireFnOSTicketLease(ticket) {
			response.ErrorUnauthorized(c, "飞牛登录凭证无效、已过期或正在使用，请重新点击飞牛一键登录")
			return
		}
		defer releaseFnOSTicketLease(ticket)
		result, err := LoginWithFnOS(db, identity, getJWTSecret(db))
		if errors.Is(err, ErrFirstAdminRequired) {
			// 不是失败：告诉登录页「先建超级管理员」，前端直接切到建号表单。
			response.Success(c, map[string]interface{}{
				"first_admin_required": true,
				"fnos_username":        identity.Username,
				"fnos_is_admin":        identity.IsAdmin,
			})
			return
		}
		if errors.Is(err, ErrRegisterDisabled) {
			response.Error(c, http.StatusForbidden, response.CodeRegisterDisabled, err.Error())
			return
		}
		if errors.Is(err, ErrFnOSNotBound) {
			var accountCount int64
			if countErr := db.Model(&database.User{}).Count(&accountCount).Error; countErr != nil {
				response.ErrorInternal(c, "检查应用账号状态失败")
				return
			}
			var matchingAccounts int64
			if countErr := db.Model(&database.User{}).Where("username = ?", identity.Username).Count(&matchingAccounts).Error; countErr != nil {
				response.ErrorInternal(c, "检查飞牛账号绑定状态失败")
				return
			}
			suggestedMode := "register"
			if accountCount > 0 {
				suggestedMode = "bind"
			}
			suggestedUsername := ""
			if matchingAccounts > 0 {
				suggestedUsername = identity.Username
			}
			// 同名冲突（飞牛用户名已被应用账号占用）才会走到这里：给出一个
			// 空闲用户名，供「跳过绑定、创建纯飞牛账号直接登录」使用。
			autoUsername := DeriveFreeFnOSUsername(db, identity.Username)
			response.Success(c, map[string]interface{}{
				"binding_required":   true,
				"fnos_username":      identity.Username,
				"fnos_is_admin":      identity.IsAdmin,
				"has_accounts":       accountCount > 0,
				"suggested_mode":     suggestedMode,
				"suggested_username": suggestedUsername,
				"auto_username":      autoUsername,
			})
			return
		}
		if err != nil {
			if errors.Is(err, ErrUsernameLength) || errors.Is(err, ErrUsernameCharset) {
				response.ErrorBadRequest(c, err.Error())
				return
			}
			if errors.Is(err, ErrSetupInProgress) {
				response.Error(c, http.StatusConflict, response.CodeConflict, err.Error())
				return
			}
			response.Error(c, http.StatusUnauthorized, response.CodeInvalidCredentials, "飞牛一键登录失败")
			return
		}
		consumeFnOSTicket(ticket)
		setLoginAuditContext(c, result)
		audit.Log(db, c, "fnos_login", "user", c.GetUint("userID"), "飞牛 NAS 一键登录")
		issueSessionCookie(c, db, gatewayPrefix, result)
		response.Success(c, result)
	}
}

func handleFnOSBind(db *gorm.DB, gatewayPrefix string) gin.HandlerFunc {
	return func(c *gin.Context) {
		// 飞牛授权流程的会话归本次绑定所有：先清残留 Cookie，成功后按新令牌重种。
		clearSessionCookie(c, gatewayPrefix)
		identity, ok := fnOSIdentity(c)
		if !ok {
			return
		}
		var req struct {
			Mode string `json:"mode" binding:"required"`
			// Password 允许为空：空密码 = 创建纯飞牛账号（不设密码，只能飞牛授权登录）。
			Username string `json:"username"`
			// Account 是「账号」输入框的统一写法：邮箱 / 手机号 / 普通用户名自动识别。
			Account  string `json:"account"`
			Password string `json:"password"`
			Email    string `json:"email"`
			Phone    string `json:"phone"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请输入应用账号和密码")
			return
		}
		ticket := c.GetHeader("X-FnOS-Ticket")
		if !acquireFnOSTicketLease(ticket) {
			response.ErrorUnauthorized(c, "飞牛登录凭证无效、已过期或正在使用，请重新点击飞牛一键登录")
			return
		}
		defer releaseFnOSTicketLease(ticket)
		if req.Mode == "register" && strings.TrimSpace(req.Account) != "" {
			req.Username, req.Email, req.Phone = resolveLoginAccount(db, req.Account)
		}
		result, err := BindFnOSAccountWithGuardContact(db, identity, req.Username, req.Password, req.Email, req.Phone, req.Mode, getJWTSecret(db), c.ClientIP())
		if err != nil {
			var locked *LoginLockedError
			if errors.As(err, &locked) {
				retry := int(locked.RetryAfter.Seconds())
				if retry < 1 {
					retry = 1
				}
				c.Header("Retry-After", strconv.Itoa(retry))
				audit.Log(db, c, "fnos_bind_locked", "user", 0, "飞牛绑定校验失败次数过多，已临时锁定")
				response.Error(c, http.StatusTooManyRequests, response.CodeTooManyRequests, locked.Error())
				return
			}
			switch {
			case errors.Is(err, ErrRegisterDisabled):
				response.Error(c, http.StatusForbidden, response.CodeRegisterDisabled, err.Error())
			case errors.Is(err, ErrUserExists), errors.Is(err, ErrFnOSAlreadyBound):
				response.Error(c, http.StatusConflict, response.CodeUserExists, err.Error())
			case errors.Is(err, ErrContactTaken):
				response.Error(c, http.StatusConflict, response.CodeUserExists, err.Error())
			case errors.Is(err, ErrSetupInProgress):
				response.Error(c, http.StatusConflict, response.CodeConflict, err.Error())
			case errors.Is(err, ErrPasswordTooShort), errors.Is(err, ErrPasswordTooLong):
				response.ErrorBadRequest(c, err.Error())
			default:
				response.ErrorBadRequest(c, err.Error())
			}
			return
		}
		consumeFnOSTicket(ticket)
		setLoginAuditContext(c, result)
		audit.Log(db, c, "fnos_bind", "user", c.GetUint("userID"), "绑定飞牛 NAS 账号")
		issueSessionCookie(c, db, gatewayPrefix, result)
		response.Success(c, result)
	}
}

// handleFnOSBindSelf 「后期绑定」：把当前登录的应用账号绑定到当前飞牛 NAS
// 账号（个人资料里的绑定入口）。身份仍走显式正门（网关 socket 或一次性票据），
// 会话归当前应用账号所有，不动会话 Cookie。
func handleFnOSBindSelf(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		identity, ok := fnOSIdentity(c)
		if !ok {
			return
		}
		ticket := c.GetHeader("X-FnOS-Ticket")
		if !acquireFnOSTicketLease(ticket) {
			response.ErrorUnauthorized(c, "飞牛登录凭证无效、已过期或正在使用，请重新点击飞牛一键登录")
			return
		}
		defer releaseFnOSTicketLease(ticket)
		userID := c.GetUint("userID")
		result, err := BindFnOSAccountSelf(db, identity, userID)
		if err != nil {
			switch {
			case errors.Is(err, ErrFnOSAlreadyBound):
				response.Error(c, http.StatusConflict, response.CodeUserExists, err.Error())
			case errors.Is(err, ErrUserNotFound):
				response.Error(c, http.StatusNotFound, response.CodeNotFound, err.Error())
			default:
				response.ErrorBadRequest(c, err.Error())
			}
			return
		}
		consumeFnOSTicket(ticket)
		audit.Log(db, c, "fnos_bind_self", "user", userID, "绑定飞牛 NAS 账号")
		response.Success(c, result)
	}
}

// handleFnOSSetAccount 给纯飞牛账号补上本地登录方式：用户名（可留空沿用）、
// 新密码、可选邮箱/手机号。已经设过密码的账号会被拒绝，走修改密码接口。
func handleFnOSSetAccount(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Username string `json:"username"`
			Password string `json:"password" binding:"required"`
			Email    string `json:"email"`
			Phone    string `json:"phone"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请输入新密码")
			return
		}
		userID := c.GetUint("userID")
		if userID == 0 {
			response.ErrorUnauthorized(c, "请先登录")
			return
		}
		result, err := SetLocalAccount(db, userID, req.Username, req.Password, req.Email, req.Phone)
		if err != nil {
			switch {
			case errors.Is(err, ErrUserNotFound):
				response.Error(c, http.StatusNotFound, response.CodeNotFound, err.Error())
			case errors.Is(err, ErrUserExists), errors.Is(err, ErrContactTaken):
				response.Error(c, http.StatusConflict, response.CodeUserExists, err.Error())
			case errors.Is(err, ErrPasswordTooShort), errors.Is(err, ErrPasswordTooLong),
				errors.Is(err, ErrUsernameLength), errors.Is(err, ErrUsernameCharset):
				response.ErrorBadRequest(c, err.Error())
			default:
				response.ErrorBadRequest(c, err.Error())
			}
			return
		}
		audit.Log(db, c, "fnos_set_account", "user", userID, "飞牛账号设置本地登录方式")
		response.Success(c, result)
	}
}

func handleCheckAuth(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		requireLogin, _ := sysconfig.GetConfig(db, "require_login", 0)

		userID, _ := c.Get("userID")
		uid, _ := userID.(uint)

		result := CheckAuth(db, uid, requireLogin)
		response.Success(c, result)
	}
}

func handleGetCurrentUser(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID, _ := c.Get("userID")
		uid, _ := userID.(uint)

		result, err := GetCurrentUser(db, uid)
		if err != nil {
			response.ErrorInternal(c, "获取用户信息失败")
			return
		}

		response.Success(c, result)
	}
}

func handleChangePassword(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			// OldPassword 允许为空：纯飞牛账号（未设密码）首次设置密码无需旧密码，
			// 是否校验旧密码由 service 按账号是否有密码决定。
			OldPassword    string `json:"old_password"`
			OldPasswordMd5 string `json:"old_password_md5"`
			NewPassword    string `json:"new_password" binding:"required"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请输入旧密码和新密码")
			return
		}

		userID, _ := c.Get("userID")
		uid, _ := userID.(uint)

		if err := ChangePassword(db, uid, req.OldPassword, req.OldPasswordMd5, req.NewPassword); err != nil {
			response.ErrorBadRequest(c, err.Error())
			return
		}

		response.Success(c, nil)
	}
}

func handleRegenerateAPIKey(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID, _ := c.Get("userID")
		uid, _ := userID.(uint)

		newKey, err := RegenerateAPIKey(db, uid)
		if err != nil {
			response.ErrorInternal(c, "重新生成 API Key 失败")
			return
		}

		response.Success(c, map[string]string{"api_key": newKey})
	}
}

func handleGetAllUsers(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		page := utils.Atoi(c.Query("page"), 1)
		pageSize := utils.Atoi(c.Query("pageSize"), utils.DefaultPageSize)
		search := c.Query("search")

		users, total, err := GetAllUsers(db, page, pageSize, search)
		if err != nil {
			response.ErrorInternal(c, "获取用户列表失败")
			return
		}

		page, pageSize = utils.NormalizePage(page, pageSize)
		response.SuccessPage(c, users, total, page, pageSize)
	}
}

func handleUpdateUser(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Role   *string `json:"role"`
			Status *int    `json:"status"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请求无效")
			return
		}

		userID, ok := parseUserID(c)
		if !ok {
			return
		}

		if err := UpdateUser(db, userID, req.Role, req.Status); err != nil {
			switch {
			case errors.Is(err, ErrUserNotFound):
				response.Error(c, http.StatusNotFound, response.CodeNotFound, err.Error())
			case errors.Is(err, ErrSuperAdminExists):
				response.Error(c, http.StatusConflict, response.CodeConflict, err.Error())
			default:
				response.ErrorBadRequest(c, err.Error())
			}
			return
		}

		audit.Log(db, c, "user_update", "user", userID, "管理员修改用户信息")
		response.Success(c, nil)
	}
}

// handleTransferSuperAdmin 把超级管理员移交给目标账号；原管理员自动降为普通用户。
func handleTransferSuperAdmin(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		targetID, ok := parseUserID(c)
		if !ok {
			return
		}
		if err := TransferSuperAdmin(db, c.GetUint("userID"), targetID); err != nil {
			switch {
			case errors.Is(err, ErrUserNotFound):
				response.Error(c, http.StatusNotFound, response.CodeNotFound, err.Error())
			case errors.Is(err, ErrSuperAdminExists):
				response.Error(c, http.StatusConflict, response.CodeConflict, err.Error())
			default:
				response.ErrorBadRequest(c, err.Error())
			}
			return
		}
		audit.Log(db, c, "user_super_transfer", "user", targetID, "移交超级管理员")
		response.Success(c, nil)
	}
}

func handleDeleteUser(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID, ok := parseUserID(c)
		if !ok {
			return
		}
		if userID == c.GetUint("userID") {
			response.ErrorBadRequest(c, "不能删除自己的账号")
			return
		}
		if err := DeleteUser(db, userID); err != nil {
			switch {
			case errors.Is(err, ErrUserNotFound):
				response.Error(c, http.StatusNotFound, response.CodeNotFound, err.Error())
			case errors.Is(err, ErrLastAdmin), errors.Is(err, ErrUserDeleteBlocked):
				response.ErrorBadRequest(c, err.Error())
			default:
				response.ErrorInternal(c, "删除用户失败")
			}
			return
		}

		audit.Log(db, c, "user_delete", "user", userID, "管理员删除用户")
		response.Success(c, nil)
	}
}

func handleToggleStatus(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID, ok := parseUserID(c)
		if !ok {
			return
		}

		if err := ToggleUserStatus(db, userID); err != nil {
			switch {
			case errors.Is(err, ErrUserNotFound):
				response.Error(c, http.StatusNotFound, response.CodeNotFound, err.Error())
			case errors.Is(err, ErrLastAdmin):
				response.ErrorBadRequest(c, err.Error())
			default:
				response.ErrorInternal(c, "切换用户状态失败")
			}
			return
		}

		audit.Log(db, c, "user_status", "user", userID, "管理员切换用户状态")
		response.Success(c, nil)
	}
}

func handleResetPassword(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			NewPassword string `json:"new_password" binding:"required"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请输入新密码")
			return
		}

		userID, ok := parseUserID(c)
		if !ok {
			return
		}
		if err := ResetPassword(db, userID, req.NewPassword); err != nil {
			if errors.Is(err, ErrPasswordTooShort) || errors.Is(err, ErrPasswordTooLong) {
				response.ErrorBadRequest(c, err.Error())
			} else if errors.Is(err, ErrUserNotFound) {
				response.Error(c, http.StatusNotFound, response.CodeNotFound, err.Error())
			} else {
				response.ErrorInternal(c, "重置密码失败")
			}
			return
		}

		audit.Log(db, c, "password_reset", "user", userID, "管理员重置用户密码")
		response.Success(c, nil)
	}
}

// handleLogout 退出登录：飞牛登录只是身份来源，应用会话必须能独立结束。
// 会话 Cookie 不分端口（同主机名共享），所以无论请求来自网关还是直连端口
// 都要清，防止网关域上的会话残留把人认回去。
func handleLogout(db *gorm.DB, gatewayPrefix string) gin.HandlerFunc {
	return func(c *gin.Context) {
		clearSessionCookie(c, gatewayPrefix)
		audit.Log(db, c, "logout", "user", c.GetUint("userID"), "退出登录")
		response.Success(c, map[string]interface{}{"ok": true})
	}
}

// handleCreateUserByAdmin 是管理端建号（问答 Q2）：一次性明文初始密码只出现在
// 本次响应里，审计只记动作不记密钥。
func handleCreateUserByAdmin(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Username string `json:"username"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || req.Username == "" {
			response.ErrorBadRequest(c, "请提供 username")
			return
		}
		user, initial, err := CreateUserByAdmin(db, req.Username)
		if err != nil {
			if errors.Is(err, ErrUserExists) {
				response.Error(c, http.StatusConflict, response.CodeUserExists, err.Error())
				return
			}
			response.ErrorBadRequest(c, err.Error())
			return
		}
		response.Success(c, map[string]interface{}{
			"id":               user.ID,
			"username":         user.Username,
			"initial_password": initial,
		})
	}
}

// RegisterRoutes wires user and authentication routes.
func RegisterRoutes(publicGroup *gin.RouterGroup, optionalAuthGroup *gin.RouterGroup, authGroup *gin.RouterGroup, adminGroup *gin.RouterGroup, db *gorm.DB, fnOSApp bool, gatewayPrefix string) {
	publicGroup.GET("/auth/setup-required", handleSetupRequired(db))
	publicGroup.POST("/auth/register", handleRegister(db, gatewayPrefix))
	publicGroup.POST("/auth/login", handleLogin(db, gatewayPrefix))
	if fnOSApp {
		publicGroup.POST("/auth/fnos/ticket", handleFnOSTicket())
		// identity 同时挂 GET 与 POST：只读当前网关身份，两个方法都幂等，
		// 防止前端方法不匹配落进 404 兜底返回 SPA 网页。
		publicGroup.GET("/auth/fnos/identity", handleFnOSIdentity(db, gatewayPrefix))
		publicGroup.POST("/auth/fnos/identity", handleFnOSIdentity(db, gatewayPrefix))
		publicGroup.POST("/auth/fnos/login", handleFnOSLogin(db, gatewayPrefix))
		publicGroup.POST("/auth/fnos/bind", handleFnOSBind(db, gatewayPrefix))
		// 后期绑定：把当前登录的应用账号绑到当前飞牛身份，需要应用会话
		// （网关域走会话 Cookie，直连端口走 JWT），所以挂在 auth 组。
		authGroup.POST("/auth/fnos/bind-self", handleFnOSBindSelf(db))
		// 设置自己的账号：纯飞牛账号登录后补用户名/密码/邮箱/手机号，
		// 之后就能用账号密码登录（2026-12-18 用户定调「后期设置自己的账号」）。
		authGroup.POST("/auth/fnos/account", handleFnOSSetAccount(db))
	}

	optionalAuthGroup.GET("/auth/check", handleCheckAuth(db))

	authGroup.GET("/auth/me", handleGetCurrentUser(db))
	authGroup.PUT("/auth/password", handleChangePassword(db))
	authGroup.POST("/auth/apikey", handleRegenerateAPIKey(db))
	authGroup.POST("/auth/logout", handleLogout(db, gatewayPrefix))

	adminGroup.GET("/users", handleGetAllUsers(db))
	adminGroup.POST("/users", handleCreateUserByAdmin(db))
	adminGroup.PUT("/users/:id", handleUpdateUser(db))
	adminGroup.PUT("/users/:id/super", handleTransferSuperAdmin(db))
	adminGroup.DELETE("/users/:id", handleDeleteUser(db))
	adminGroup.PUT("/users/:id/status", handleToggleStatus(db))
	adminGroup.PUT("/users/:id/password", handleResetPassword(db))
}
