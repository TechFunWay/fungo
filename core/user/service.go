package user

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TechFunWay/fungo/core/auth"
	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/sysconfig"
	"github.com/TechFunWay/fungo/core/utils"

	"gorm.io/gorm"
)

// Sentinel errors — handlers map these to the documented API error codes
// (1001 / 1003 in AGENTS.md). The error message IS the user-facing text.
var (
	ErrRegisterDisabled = errors.New("注册功能已关闭")
	ErrUserExists       = errors.New("用户名已存在")
	ErrPasswordTooShort = errors.New("密码长度不能少于6位")
	ErrPasswordTooLong  = errors.New("密码长度不能超过72字节")
	// ErrInvalidCredentials 是登录凭据错误。统一成哨兵，登录失败计数与
	// HTTP 映射都靠 errors.Is 判断，不再比字符串。
	ErrInvalidCredentials = errors.New("用户名或密码错误")
	ErrLastAdmin          = errors.New("不能降级、禁用或删除最后一个管理员")
	ErrUserNotFound       = errors.New("用户不存在")
	// ErrSuperAdminExists 是「超级管理员只能有一个」：不能再提升第二个，
	// 需要走移交接口（原管理员自动降为普通用户）。
	ErrSuperAdminExists = errors.New("超级管理员只能有一个；请把现有超级管理员移交给该用户")
	// ErrSetupInProgress 是并发初始化（两个「第一个用户」同时注册）的冲突。
	ErrSetupInProgress = errors.New("系统正在初始化超级管理员，请稍后重试")
	// ErrUserDeleteBlocked is returned when a registered app guard wants to
	// keep the user (its business data still references the account).
	ErrUserDeleteBlocked = errors.New("该用户在应用中已有数据，不能删除；可改为禁用账号")
	ErrFnOSNotBound      = errors.New("此飞牛 NAS 账号尚未绑定应用账号")
	ErrFnOSAlreadyBound  = errors.New("此飞牛 NAS 账号已绑定其他应用账号")
	ErrUsernameLength    = errors.New("用户名长度需在 2 到 32 之间")
	ErrUsernameCharset   = errors.New("用户名只能包含字母、数字、下划线、连字符与点")
	// ErrFirstAdminRequired 是「库里一个账号都没有」时的飞牛登录结果：
	// 第一个账号必须是显式创建的超级管理员（用户定调：首次必须创建应用账号），
	// 不能靠飞牛身份悄悄开通，否则安装向导和审核都无法确认管理员是谁。
	ErrFirstAdminRequired = errors.New("首次使用请先创建超级管理员账号")
	// ErrContactTaken 是邮箱/手机号已被别的账号占用（登录名全局唯一）。
	ErrContactTaken = errors.New("该邮箱或手机号已被其他账号使用")
)

// FnOSIdentity is the trusted identity context added by the fnOS unified
// gateway. It deliberately has no token field: gateway API tokens must never
// be persisted or passed to the browser.
type FnOSIdentity struct {
	UserID   uint
	Username string
	IsAdmin  bool
}

func validatePassword(password string) error {
	if utf8.RuneCountInString(password) < 6 {
		return ErrPasswordTooShort
	}
	if len(password) > 72 {
		return ErrPasswordTooLong
	}
	return nil
}

func sha256Hex(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// verifyStoredPassword accepts both the current plaintext-over-TLS protocol
// and the previous browser-side SHA-256 protocol. A successful legacy match is
// migrated to bcrypt(raw) by callers that can safely update the row.
func verifyStoredPassword(stored, raw, legacyMD5 string) (bool, bool) {
	if auth.VerifyPassword(stored, raw) {
		return true, auth.IsLegacyHash(stored)
	}
	for _, candidate := range []string{sha256Hex(raw), legacyMD5} {
		if candidate != "" && candidate != raw && auth.VerifyPassword(stored, candidate) {
			return true, true
		}
	}
	return false, false
}

// loginTokenTTL resolves the configured login lifetime. The login_expiry_days
// sysconfig (1-365 days, default 7) lets the admin control how often users
// must re-authenticate.
func loginTokenTTL(db *gorm.DB) time.Duration {
	days := 7
	if value, err := sysconfig.GetConfig(db, "login_expiry_days", 0); err == nil {
		if parsed, parseErr := strconv.Atoi(value); parseErr == nil && parsed >= 1 && parsed <= 365 {
			days = parsed
		}
	}
	return time.Duration(days) * 24 * time.Hour
}

// NormalizeUsername 是 database.NormalizeUsername 的转发（保留本包入口方便既有调用）。
//
// 规则一句话：登录名去首尾空白并统一小写后入库与查询——MySQL 默认大小写不敏感、
// PostgreSQL 敏感、SQLite 只对 ASCII 不敏感，2026-12-12 真机实测同一条注册三家结果不同，
// 不在写入侧统一，「换库不改代码」就是空话。原因与口径详见 database 包的注释。
func NormalizeUsername(s string) string {
	return database.NormalizeUsername(s)
}

// ValidateUsername 是所有开户入口统一的用户名校验：先归一（去空白+小写），
// 再校验非空、长度与列宽一致（2-32，User.Username 列宽 64 足够容纳）以及
// 字符集白名单。返回归一后的用户名。
func ValidateUsername(username string) (string, error) {
	username = NormalizeUsername(username)
	if len(username) < 2 || len(username) > 32 {
		return "", ErrUsernameLength
	}
	for _, r := range username {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.') {
			return "", ErrUsernameCharset
		}
	}
	return username, nil
}

func Register(db *gorm.DB, username string, password string, jwtSecret string) (map[string]interface{}, error) {
	return RegisterWithContact(db, username, password, "", "", jwtSecret)
}

// RegisterWithContact 是带邮箱/手机号的注册入口：邮箱与手机号只作为登录名，
// 不做验证码验证（当前没有短信/邮件通道），填了就要求全局唯一。
func RegisterWithContact(db *gorm.DB, username string, password string, email string, phone string, jwtSecret string) (map[string]interface{}, error) {
	var result map[string]interface{}
	username, err := ValidateUsername(username)
	if err != nil {
		return nil, err
	}
	emailPtr, phonePtr, err := normalizeContact(email, phone)
	if err != nil {
		return nil, err
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		var userCount int64
		if err := tx.Model(&database.User{}).Count(&userCount).Error; err != nil {
			return err
		}

		if userCount > 0 {
			allowRegister, err := sysconfig.GetConfig(tx, "allow_register", 0)
			if err != nil {
				return err
			}
			if allowRegister != "true" {
				return ErrRegisterDisabled
			}
		}

		var existing database.User
		if err := tx.Where("username = ?", username).First(&existing).Error; err == nil {
			return ErrUserExists
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}

		if err := validatePassword(password); err != nil {
			return err
		}
		if err := ensureContactFree(tx, 0, emailPtr, phonePtr); err != nil {
			return err
		}
		hashedPassword, err := auth.HashPassword(password)
		if err != nil {
			return err
		}

		role := "user"
		if userCount == 0 {
			role = "admin"
		}
		var slot *int
		if role == "admin" {
			slot = superAdminSlot()
		}

		user := database.User{
			Username:       username,
			Password:       hashedPassword,
			Role:           role,
			Status:         1,
			APIKey:         auth.GenerateAPIKey(),
			AuthVersion:    1,
			SuperAdminSlot: slot,
			Email:          emailPtr,
			Phone:          phonePtr,
		}
		if err := tx.Create(&user).Error; err != nil {
			if isSuperAdminSlotViolation(err) {
				return ErrSetupInProgress
			}
			if isUsernameUniqueViolation(err) {
				return ErrUserExists
			}
			return err
		}

		token, err := auth.GenerateTokenWithTTL(user.ID, user.Username, user.Role, user.AuthVersion, jwtSecret, loginTokenTTL(tx))
		if err != nil {
			return err
		}

		result = map[string]interface{}{
			"token": token,
			"user": map[string]interface{}{
				"id":       user.ID,
				"username": user.Username,
				"role":     user.Role,
			},
		}
		return nil
	})
	return result, err
}

// hasSuperAdmin 判断库里是否已有超级管理员：飞牛管理员开通账号时，只有
// 还没有超管才占用唯一槽位，否则按普通管理员创建（槽位为 NULL）。
func hasSuperAdmin(db *gorm.DB) bool {
	var n int64
	if err := db.Model(&database.User{}).Where("super_admin_slot IS NOT NULL").Count(&n).Error; err != nil {
		return true // 查不清就当已有超管，宁可创建普通管理员也不撞唯一槽位
	}
	return n > 0
}

// superAdminSlot 返回唯一槽位值 1。用指针是为了让数据库存 NULL 而不是 0，
// 这样唯一索引允许多个普通用户、只允许一个超级管理员。
func superAdminSlot() *int {
	value := 1
	return &value
}

// isSuperAdminSlotViolation 判断错误是否来自超级管理员唯一槽位。
// 三种驱动的报错里都会带列名或索引名。
func isSuperAdminSlotViolation(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "super_admin_slot") || strings.Contains(message, "idx_users_super_admin_slot")
}

// isUsernameUniqueViolation 判断错误是否来自 users.username 唯一索引。
func isUsernameUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "users.username") ||
		strings.Contains(message, "idx_users_username")
}

// normalizeContact 把可选的邮箱/手机号规范化成指针：空串落 NULL，保证唯一索引
// 只约束真正填过的值。格式只做最低限度校验（邮箱必须有 @，手机号至少 6 位数字），
// 因为这两个字段是登录名而不是联系方式，真正的归属验证留给以后的验证码通道。
func normalizeContact(email, phone string) (*string, *string, error) {
	var emailPtr, phonePtr *string
	if e := database.NormalizeEmail(email); e != "" {
		if !strings.Contains(e, "@") || strings.HasPrefix(e, "@") || strings.HasSuffix(e, "@") {
			return nil, nil, fmt.Errorf("邮箱格式不正确")
		}
		if len(e) > 128 {
			return nil, nil, fmt.Errorf("邮箱长度不能超过 128 个字符")
		}
		emailPtr = &e
	}
	if p := database.NormalizePhone(phone); p != "" {
		if len(p) < 6 || len(p) > 20 {
			return nil, nil, fmt.Errorf("手机号格式不正确")
		}
		phonePtr = &p
	}
	return emailPtr, phonePtr, nil
}

// ensureContactFree 校验邮箱/手机号没有被其他账号占用（excludeID 为当前账号）。
func ensureContactFree(db *gorm.DB, excludeID uint, email, phone *string) error {
	if email != nil {
		var n int64
		q := db.Model(&database.User{}).Where("email = ?", *email)
		if excludeID > 0 {
			q = q.Where("id <> ?", excludeID)
		}
		if err := q.Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrContactTaken
		}
	}
	if phone != nil {
		var n int64
		q := db.Model(&database.User{}).Where("phone = ?", *phone)
		if excludeID > 0 {
			q = q.Where("id <> ?", excludeID)
		}
		if err := q.Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			return ErrContactTaken
		}
	}
	return nil
}

// Login 校验用户名密码并签发令牌。
func Login(db *gorm.DB, username string, password string, passwordMd5 string, jwtSecret string) (map[string]interface{}, error) {
	username = NormalizeUsername(username)
	// 账号框同时接受 用户名 / 邮箱 / 手机号：三者都是登录名，查询顺序在
	// database.FindUserByLogin 里固定，避免各处各写一套匹配规则。
	user, err := database.FindUserByLogin(db, username)
	if err != nil {
		return nil, ErrInvalidCredentials
	}

	if user.Status != 1 {
		// Generic error — masking disabled accounts as "wrong credentials"
		// prevents username enumeration via response inspection.
		return nil, ErrInvalidCredentials
	}

	if user.Password == "" {
		// 纯飞牛账号（未设置密码）：只能走飞牛授权登录。
		return nil, fmt.Errorf("该账号为纯飞牛登录账号，请使用飞牛 NAS 登录")
	}

	verified, needsRehash := verifyStoredPassword(user.Password, password, passwordMd5)
	if !verified {
		return nil, ErrInvalidCredentials
	}
	if user.AuthVersion == 0 {
		user.AuthVersion = 1
		if err := db.Model(&user).Update("auth_version", user.AuthVersion).Error; err != nil {
			return nil, err
		}
	}
	if needsRehash {
		if len(password) > 72 {
			// bcrypt 上限 72 字节：存量超长密码验证通过后跳过升级，不能因此拒绝登录。
			logger.Warn("user: 历史密码超过 72 字节，跳过 bcrypt 升级 user=%q", username)
		} else {
			hashedPassword, err := auth.HashPassword(password)
			if err != nil {
				return nil, err
			}
			if err := db.Model(&user).Update("password", hashedPassword).Error; err != nil {
				return nil, err
			}
		}
	}

	token, err := auth.GenerateTokenWithTTL(user.ID, user.Username, user.Role, user.AuthVersion, jwtSecret, loginTokenTTL(db))
	if err != nil {
		return nil, err
	}

	return map[string]interface{}{
		"token": token,
		"user": map[string]interface{}{
			"id":                   user.ID,
			"username":             user.Username,
			"role":                 user.Role,
			"must_change_password": user.MustChangePassword,
		},
	}, nil
}

// LoginWithFnOS signs in the application account bound to the gateway's
// NAS-local UID. The identity must only come from the fnOS Unix-socket gateway.
//
// 未绑定时分两种情况（2026-12-18 用户定调）：
//   - 库里一个账号都没有：返回 ErrFirstAdminRequired，第一个账号必须显式创建为
//     超级管理员，不能靠飞牛身份悄悄开通；
//   - 已有账号：自动开通「纯飞牛账号」（只有飞牛 UID 与昵称、没有密码），直接登录。
//     跳过创建应用账号是用户的默认选择，注册开关关闭也照常进入，只附一条提示。
func LoginWithFnOS(db *gorm.DB, identity FnOSIdentity, jwtSecret string) (map[string]interface{}, error) {
	identity.Username = NormalizeUsername(identity.Username)
	var user database.User
	if err := db.Where("fn_os_user_id = ?", identity.UserID).First(&user).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		return provisionFnOSAccount(db, identity, jwtSecret)
	}
	if user.Status != 1 {
		return nil, fmt.Errorf("账号已停用")
	}
	if user.AuthVersion == 0 {
		user.AuthVersion = 1
		if err := db.Model(&user).Update("auth_version", user.AuthVersion).Error; err != nil {
			return nil, err
		}
	}
	if user.FnOSUsername != identity.Username {
		if err := db.Model(&user).Update("fn_os_username", identity.Username).Error; err != nil {
			return nil, err
		}
	}
	return loginResult(db, user, jwtSecret)
}

// provisionFnOSAccount 为未绑定的飞牛身份开通「纯飞牛账号」并登录：账号记录里
// 只有飞牛 UID 与昵称，密码为空（密码登录不可用，只能飞牛授权登录），角色是普通
// 成员。用户不需要填任何东西，后期可在账号设置里补用户名/邮箱/手机号/密码。
//
// 用户名优先用飞牛昵称；昵称不合法或已被占用时派生一个空闲名（xxx_fnos）。
func provisionFnOSAccount(db *gorm.DB, identity FnOSIdentity, jwtSecret string) (map[string]interface{}, error) {
	identity.Username = NormalizeUsername(identity.Username)
	var userCount int64
	if err := db.Model(&database.User{}).Count(&userCount).Error; err != nil {
		return nil, err
	}
	if userCount == 0 {
		return nil, ErrFirstAdminRequired
	}
	username := identity.Username
	if valid, err := ValidateUsername(username); err != nil {
		username = "fnos" + strconv.Itoa(int(identity.UserID))
	} else {
		username = valid
		var sameName int64
		if err := db.Model(&database.User{}).Where("username = ?", username).Count(&sameName).Error; err != nil {
			return nil, err
		}
		if sameName > 0 {
			username = DeriveFreeFnOSUsername(db, username)
		}
	}

	var (
		result map[string]interface{}
		rerr   error
	)
	rerr = db.Transaction(func(tx *gorm.DB) error {
		// 飞牛管理员（NAS 所有者）跳过建号时仍是管理员：上一轮审核修复的口径
		// （网关身份带管理者标记，可直接开通管理员账号）。普通飞牛账号是普通成员。
		role := "user"
		if identity.IsAdmin {
			role = "admin"
		}
		// 已经有超级管理员时，新开的管理员不占唯一槽位（槽位为 NULL），否则撞
		// 「系统正在初始化超级管理员」。
		var slot *int
		if role == "admin" && !hasSuperAdmin(tx) {
			slot = superAdminSlot()
		}
		user := database.User{
			Username:       username,
			Password:       "",
			Role:           role,
			Status:         1,
			APIKey:         auth.GenerateAPIKey(),
			AuthVersion:    1,
			FnOSUserID:     &identity.UserID,
			FnOSUsername:   identity.Username,
			SuperAdminSlot: slot,
		}
		if err := tx.Create(&user).Error; err != nil {
			if isUsernameUniqueViolation(err) {
				return ErrFnOSNotBound
			}
			return err
		}
		result, rerr = loginResult(tx, user, jwtSecret)
		if rerr != nil {
			return rerr
		}
		result["provisioned"] = true
		// 注册开关关闭时不再拒绝登录（用户定调：跳过建号也要能进），只带一条
		// 说明，前端据此提示「可以进，但账号密码登录需要自己设置」。
		if allowRegister, cfgErr := sysconfig.GetConfig(tx, "allow_register", 0); cfgErr == nil && allowRegister != "true" {
			result["register_disabled"] = true
			result["notice"] = "本站未开放注册，已用飞牛身份登录；如需账号密码登录，请在账号设置里设置自己的账号。"
		}
		return nil
	})
	if rerr != nil {
		return nil, rerr
	}
	return result, nil
}

// DeriveFreeFnOSUsername 为同名冲突时的「跳过绑定」路径派生一个空闲用户名：
// 原名 → 原名_fnos → 原名_fnos2 …
func DeriveFreeFnOSUsername(db *gorm.DB, base string) string {
	base = NormalizeUsername(base)
	candidate := base
	for i := 1; ; i++ {
		var count int64
		if err := db.Model(&database.User{}).Where("username = ?", candidate).Count(&count).Error; err != nil || count == 0 {
			return candidate
		}
		if i == 1 {
			candidate = base + "_fnos"
		} else {
			candidate = base + "_fnos" + strconv.Itoa(i)
		}
	}
}

// BindFnOSAccount either creates a new application account or verifies an
// existing account, then atomically binds it to the current fnOS UID.
func BindFnOSAccount(db *gorm.DB, identity FnOSIdentity, username, password, mode, jwtSecret string) (map[string]interface{}, error) {
	return BindFnOSAccountWithContact(db, identity, username, password, "", "", mode, jwtSecret)
}

// BindFnOSAccountWithContact 在 BindFnOSAccount 之上带邮箱/手机号：
// 创建应用账号时一并写入登录名，绑定已有账号时忽略这两个字段（不能改别人的登录名）。
func BindFnOSAccountWithContact(db *gorm.DB, identity FnOSIdentity, username, password, email, phone, mode, jwtSecret string) (map[string]interface{}, error) {
	identity.Username = NormalizeUsername(identity.Username)
	username = NormalizeUsername(username)
	if identity.UserID == 0 || identity.Username == "" {
		return nil, fmt.Errorf("飞牛登录信息无效")
	}
	if mode == "register" {
		valid, err := ValidateUsername(username)
		if err != nil {
			return nil, err
		}
		username = valid
	}
	emailPtr, phonePtr, err := normalizeContact(email, phone)
	if err != nil {
		return nil, err
	}

	var result map[string]interface{}
	err = db.Transaction(func(tx *gorm.DB) error {
		var linked database.User
		if err := tx.Where("fn_os_user_id = ?", identity.UserID).First(&linked).Error; err == nil {
			return ErrFnOSAlreadyBound
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}

		var user database.User
		switch mode {
		case "register":
			var userCount int64
			if err := tx.Model(&database.User{}).Count(&userCount).Error; err != nil {
				return err
			}
			if userCount > 0 {
				allowRegister, err := sysconfig.GetConfig(tx, "allow_register", 0)
				if err != nil {
					return err
				}
				// 注册开关关闭时，未绑定的飞牛身份也不允许新建账号（2026-12-18 用户定调：
				// 「飞牛 id 没绑定账号就不允许注册，提示未开放注册功能」）。
				// 飞牛管理员不再例外；仍可走「绑定已有应用账号」。
				if allowRegister != "true" {
					return ErrRegisterDisabled
				}
			}
			// password 为空 = 创建纯飞牛账号（密码登录不可用，走飞牛授权即用），
			// 供「跳过绑定、不设密码直接登录」路径使用。
			hashedPassword := ""
			if password != "" {
				if err := validatePassword(password); err != nil {
					return err
				}
				hash, err := auth.HashPassword(password)
				if err != nil {
					return err
				}
				hashedPassword = hash
			}
			if err := tx.Where("username = ?", username).First(&user).Error; err == nil {
				return ErrUserExists
			} else if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			if err := ensureContactFree(tx, 0, emailPtr, phonePtr); err != nil {
				return err
			}
			role := "user"
			if userCount == 0 || identity.IsAdmin {
				role = "admin"
			}
			var slot *int
			if role == "admin" && !hasSuperAdmin(tx) {
				slot = superAdminSlot()
			}
			user = database.User{Username: username, Password: hashedPassword, Role: role, Status: 1, APIKey: auth.GenerateAPIKey(), AuthVersion: 1, SuperAdminSlot: slot, Email: emailPtr, Phone: phonePtr}
			if err := tx.Create(&user).Error; err != nil {
				if isSuperAdminSlotViolation(err) {
					return ErrSetupInProgress
				}
				if isUsernameUniqueViolation(err) {
					return ErrUserExists
				}
				return err
			}
		case "bind":
			// 账号可以是用户名、邮箱或手机号（与登录入口同一口径）。
			found, ferr := database.FindUserByLogin(tx, username)
			if ferr != nil || found.Status != 1 {
				return ErrInvalidCredentials
			}
			user = found
			verified, needsRehash := verifyStoredPassword(user.Password, password, "")
			if !verified {
				return ErrInvalidCredentials
			}
			if needsRehash {
				if len(password) > 72 {
					logger.Warn("user: 历史密码超过 72 字节，绑定流程跳过 bcrypt 升级 user=%q", username)
				} else {
					hashedPassword, err := auth.HashPassword(password)
					if err != nil {
						return err
					}
					if err := tx.Model(&user).Update("password", hashedPassword).Error; err != nil {
						return err
					}
				}
			}
		default:
			return fmt.Errorf("无效的绑定方式")
		}

		if user.FnOSUserID != nil && *user.FnOSUserID != identity.UserID {
			return fmt.Errorf("该应用账号已绑定其他飞牛 NAS 账号")
		}
		updates := map[string]interface{}{
			"fn_os_user_id":  identity.UserID,
			"fn_os_username": identity.Username,
		}
		if user.AuthVersion == 0 {
			user.AuthVersion = 1
			updates["auth_version"] = user.AuthVersion
		}
		if err := tx.Model(&user).Updates(updates).Error; err != nil {
			return err
		}
		user.FnOSUserID = &identity.UserID
		user.FnOSUsername = identity.Username
		var err error
		result, err = loginResult(tx, user, jwtSecret)
		return err
	})
	return result, err
}

func loginResult(db *gorm.DB, user database.User, jwtSecret string) (map[string]interface{}, error) {
	token, err := auth.GenerateTokenWithTTL(user.ID, user.Username, user.Role, user.AuthVersion, jwtSecret, loginTokenTTL(db))
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"token": token,
		"user": map[string]interface{}{
			"id":       user.ID,
			"username": user.Username,
			"role":     user.Role,
			"email":    user.Email,
			"phone":    user.Phone,
			// has_password=false 表示这是纯飞牛账号，前端可引导「设置账号」。
			"has_password": user.Password != "",
			// 管理端建号的账号首登强制改密（问答 Q2）：前端据此弹改密页，
			// 硬拦截与否由应用决定。
			"must_change_password": user.MustChangePassword,
		},
	}, nil
}

// CreateUserByAdmin 是管理端建号（问答 Q2，M0 0.8）：一次性明文初始密码
// SetLocalAccount 给「纯飞牛账号」补上本地登录方式：用户名、密码、邮箱、手机号。
//
// 只有密码为空的飞牛账号能走这里（已设置过密码的账号走修改密码），因为它的语义
// 是「把飞牛身份升级成可账号密码登录的账号」，不是重置别人的凭据。
func SetLocalAccount(db *gorm.DB, userID uint, username, password, email, phone string) (map[string]interface{}, error) {
	var user database.User
	if err := db.First(&user, userID).Error; err != nil {
		return nil, ErrUserNotFound
	}
	if user.FnOSUserID == nil {
		return nil, fmt.Errorf("该账号不是飞牛账号，不能这样设置")
	}
	if user.Password != "" {
		return nil, fmt.Errorf("该账号已设置密码，请使用修改密码")
	}
	if err := validatePassword(password); err != nil {
		return nil, err
	}
	newName := user.Username
	if strings.TrimSpace(username) != "" {
		valid, err := ValidateUsername(username)
		if err != nil {
			return nil, err
		}
		if valid != user.Username {
			var n int64
			if err := db.Model(&database.User{}).Where("username = ? AND id <> ?", valid, user.ID).Count(&n).Error; err != nil {
				return nil, err
			}
			if n > 0 {
				return nil, ErrUserExists
			}
			newName = valid
		}
	}
	emailPtr, phonePtr, err := normalizeContact(email, phone)
	if err != nil {
		return nil, err
	}
	if err := ensureContactFree(db, user.ID, emailPtr, phonePtr); err != nil {
		return nil, err
	}
	hashed, err := auth.HashPassword(password)
	if err != nil {
		return nil, err
	}
	updates := map[string]interface{}{
		"username": newName,
		"password": hashed,
		"email":    nil,
		"phone":    nil,
	}
	if emailPtr != nil {
		updates["email"] = *emailPtr
	}
	if phonePtr != nil {
		updates["phone"] = *phonePtr
	}
	if err := db.Model(&user).Updates(updates).Error; err != nil {
		if isUsernameUniqueViolation(err) {
			return nil, ErrUserExists
		}
		return nil, err
	}
	user.Username = newName
	user.Email = emailPtr
	user.Phone = phonePtr
	return map[string]interface{}{
		"user": map[string]interface{}{
			"id":       user.ID,
			"username": user.Username,
			"role":     user.Role,
			"email":    user.Email,
			"phone":    user.Phone,
		},
	}, nil
}

// CreateUserByAdmin 是管理端建号（问答 Q2，M0 0.8）：一次性明文初始密码
// 返回给管理员转交，库内存 bcrypt 哈希 + must_change_password=true 首登
// 强制改密。
//
// 注意：**有意不受 allow_register 开关限制**——该开关的语义是「自助注册」
// （Register 里已有账号才检查），管理员建号是管理面的合法操作，这里不走
// Register。下一个维护者不要把它当成漏判。
func CreateUserByAdmin(db *gorm.DB, username string) (database.User, string, error) {
	username, err := ValidateUsername(username)
	if err != nil {
		return database.User{}, "", err
	}

	initial := generateInitialPassword()
	hashedPassword, err := auth.HashPassword(initial)
	if err != nil {
		return database.User{}, "", err
	}

	user := database.User{
		Username:           username,
		Password:           hashedPassword,
		Role:               "user",
		Status:             1,
		APIKey:             auth.GenerateAPIKey(),
		AuthVersion:        1,
		MustChangePassword: true,
	}
	// 先查重再落库：把唯一键冲突翻译成人话（与 Register 的 1001 口径一致）。
	var existing database.User
	if err := db.Where("username = ?", username).First(&existing).Error; err == nil {
		return database.User{}, "", ErrUserExists
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return database.User{}, "", err
	}
	if err := db.Create(&user).Error; err != nil {
		if isUsernameUniqueViolation(err) {
			return database.User{}, "", ErrUserExists
		}
		return database.User{}, "", err
	}
	return user, initial, nil
}

// generateInitialPassword 生成 14 位无歧义字符集的初始密码（去掉 0/O/1/l/I），
// 保证四类字符至少各一。
func generateInitialPassword() string {
	const upper = "ABCDEFGHJKLMNPQRSTUVWXYZ"
	const lower = "abcdefghijkmnpqrstuvwxyz"
	const digits = "23456789"
	const symbols = "!@#$%^&*-_=+"
	all := upper + lower + digits + symbols
	pick := func(src string) byte {
		b := make([]byte, 1)
		if _, err := rand.Read(b); err != nil {
			return src[0]
		}
		return src[int(b[0])%len(src)]
	}
	out := []byte{pick(upper), pick(lower), pick(digits), pick(symbols)}
	for len(out) < 14 {
		out = append(out, pick(all))
	}
	// 洗牌，避免固定前缀模式。
	for i := len(out) - 1; i > 0; i-- {
		b := make([]byte, 1)
		if _, err := rand.Read(b); err != nil {
			break
		}
		j := int(b[0]) % (i + 1)
		out[i], out[j] = out[j], out[i]
	}
	return string(out)
}

func ChangePassword(db *gorm.DB, userID uint, oldPassword string, oldPasswordMd5 string, newPassword string) error {
	if err := validatePassword(newPassword); err != nil {
		return err
	}

	var user database.User
	if err := db.First(&user, userID).Error; err != nil {
		return fmt.Errorf("用户不存在")
	}

	// 纯飞牛账号（Password 为空）首次设置密码不需要旧密码。
	if user.Password != "" {
		verified, _ := verifyStoredPassword(user.Password, oldPassword, oldPasswordMd5)
		if !verified {
			return fmt.Errorf("原密码不正确")
		}
	}
	hashedPassword, err := auth.HashPassword(newPassword)
	if err != nil {
		return err
	}
	nextVersion := user.AuthVersion + 1
	updates := map[string]interface{}{
		"password":     hashedPassword,
		"auth_version": nextVersion,
		// 改密后旧的 API Key 也必须立即失效（与旧 JWT 一样吊销），否则曾泄露的 Key 仍可访问。
		"api_key": auth.GenerateAPIKey(),
	}
	if user.MustChangePassword {
		// 首登改密完成后清掉强制标记。
		updates["must_change_password"] = false
	}
	return db.Model(&user).Updates(updates).Error
}

// UserResponse is the admin user-list payload. APIKey is intentionally
// omitted — bearer tokens must not be enumerable via the list endpoint.
// Owners read their own key via GET /api/auth/me.
type UserResponse struct {
	ID        uint   `json:"id"`
	Username  string `json:"username"`
	Role      string `json:"role"`
	Status    int    `json:"status"`
	CreatedAt string `json:"created_at"`
}

func GetAllUsers(db *gorm.DB, page int, pageSize int, search string) ([]UserResponse, int64, error) {
	page, pageSize = utils.NormalizePage(page, pageSize)

	query := db.Model(&database.User{})
	if search != "" {
		query = query.Where("username LIKE ?", "%"+search+"%")
	}

	var total int64
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}

	var users []database.User
	if err := query.Order("id ASC").Offset(utils.Offset(page, pageSize)).Limit(pageSize).Find(&users).Error; err != nil {
		return nil, 0, err
	}

	userResponses := make([]UserResponse, 0, len(users))
	for _, u := range users {
		userResponses = append(userResponses, UserResponse{
			ID:        u.ID,
			Username:  u.Username,
			Role:      u.Role,
			Status:    u.Status,
			CreatedAt: u.CreatedAt.Format("2006-01-02 15:04:05"),
		})
	}

	return userResponses, total, nil
}

// UpdateUser updates only the fields an admin is allowed to change (role and
// status). Sensitive columns (password, api_key, username) are intentionally
// not updatable here to avoid mass-assignment; use the dedicated endpoints.
func UpdateUser(db *gorm.DB, userID uint, role *string, status *int) error {
	updates := map[string]interface{}{}
	if role != nil {
		if *role != "admin" && *role != "user" {
			return fmt.Errorf("无效的角色")
		}
		updates["role"] = *role
	}
	if status != nil {
		if *status != 0 && *status != 1 {
			return fmt.Errorf("无效的状态")
		}
		updates["status"] = *status
	}
	if len(updates) == 0 {
		return fmt.Errorf("请提供要更新的角色或状态")
	}
	return db.Transaction(func(tx *gorm.DB) error {
		var target database.User
		if err := tx.First(&target, userID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrUserNotFound
			}
			return err
		}
		if err := ensureAdminRemains(tx, target, role, status); err != nil {
			return err
		}
		if role != nil && *role == "admin" && target.Role != "admin" {
			if target.Status != 1 && (status == nil || *status != 1) {
				return fmt.Errorf("目标账号已被禁用，先启用再设为超级管理员")
			}
			if err := ensureNoOtherSuperAdmin(tx, target.ID); err != nil {
				return err
			}
		}
		// 重新启用一个被禁用的管理员，同样会造出第二个超级管理员。
		if target.Role == "admin" && target.Status != 1 && status != nil && *status == 1 {
			if err := ensureNoOtherSuperAdmin(tx, target.ID); err != nil {
				return err
			}
		}
		// 最终角色/状态决定唯一槽位：在册管理员占 1，其余一律 NULL。
		finalRole := target.Role
		if role != nil {
			finalRole = *role
		}
		finalStatus := target.Status
		if status != nil {
			finalStatus = *status
		}
		if finalRole == "admin" && finalStatus == 1 {
			updates["super_admin_slot"] = 1
		} else {
			updates["super_admin_slot"] = nil
		}
		res := tx.Model(&target).Updates(updates)
		if res.Error != nil {
			if isSuperAdminSlotViolation(res.Error) {
				return ErrSuperAdminExists
			}
			return res.Error
		}
		return nil
	})
}

func ensureAdminRemains(db *gorm.DB, target database.User, newRole *string, newStatus *int) error {
	wasActiveAdmin := target.Role == "admin" && target.Status == 1
	if !wasActiveAdmin {
		return nil
	}
	stillAdmin := newRole == nil || *newRole == "admin"
	stillActive := newStatus == nil || *newStatus == 1
	if stillAdmin && stillActive {
		return nil
	}
	var count int64
	if err := db.Model(&database.User{}).Where("role = ? AND status = ?", "admin", 1).Count(&count).Error; err != nil {
		return err
	}
	if count <= 1 {
		return ErrLastAdmin
	}
	return nil
}

// TransferSuperAdmin 把超级管理员从 fromID 移交给 toID：原管理员降为普通用户，
// 目标用户升为管理员，同一事务内完成，保证任何时刻只有一个超级管理员。
func TransferSuperAdmin(db *gorm.DB, fromID, toID uint) error {
	if fromID == 0 || toID == 0 {
		return ErrUserNotFound
	}
	if fromID == toID {
		return nil
	}
	return db.Transaction(func(tx *gorm.DB) error {
		var from, to database.User
		if err := tx.First(&from, fromID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrUserNotFound
			}
			return err
		}
		if err := tx.First(&to, toID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrUserNotFound
			}
			return err
		}
		if from.Role != "admin" || from.Status != 1 {
			return ErrSuperAdminExists
		}
		if to.Status != 1 {
			return fmt.Errorf("目标账号已被禁用，不能接管超级管理员")
		}
		if err := tx.Model(&database.User{}).Where("id = ?", from.ID).
			Updates(map[string]interface{}{"role": "user", "super_admin_slot": nil}).Error; err != nil {
			return err
		}
		if err := tx.Model(&database.User{}).Where("id = ?", to.ID).
			Updates(map[string]interface{}{"role": "admin", "super_admin_slot": 1}).Error; err != nil {
			if isSuperAdminSlotViolation(err) {
				return ErrSuperAdminExists
			}
			return err
		}
		return nil
	})
}

// NormalizeSuperAdmin 是启动期的旧数据归一：只保留一个在册管理员
// （ID 最小者），其余降为普通用户；一个都没有时把最早的在册用户提升为管理员，
// 避免升级后没有人能进管理面。返回错误只记日志，不阻断启动。
func NormalizeSuperAdmin(db *gorm.DB) error {
	return db.Transaction(func(tx *gorm.DB) error {
		// 旧数据可能有多个 role=admin、也可能有多个槽位为 1：先全部清空，
		// 再按规则只给一个人写回 1，避免升级时撞唯一索引。
		if err := tx.Model(&database.User{}).
			Where("super_admin_slot IS NOT NULL").
			Update("super_admin_slot", nil).Error; err != nil {
			return err
		}
		var admins []database.User
		if err := tx.Where("role = ? AND status = ?", "admin", 1).Order("id ASC").Find(&admins).Error; err != nil {
			return err
		}
		var keeper *database.User
		switch {
		case len(admins) > 0:
			keeper = &admins[0]
			if len(admins) > 1 {
				ids := make([]uint, 0, len(admins)-1)
				for _, admin := range admins[1:] {
					ids = append(ids, admin.ID)
				}
				if err := tx.Model(&database.User{}).Where("id IN ?", ids).Update("role", "user").Error; err != nil {
					return err
				}
				logger.Warn("user: 发现 %d 个管理员，已保留 #%d 为超级管理员，其余降为普通用户", len(admins), keeper.ID)
			}
		default:
			var first database.User
			err := tx.Where("status = ?", 1).Order("id ASC").First(&first).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if err := tx.Model(&database.User{}).Where("id = ?", first.ID).Update("role", "admin").Error; err != nil {
				return err
			}
			keeper = &first
			logger.Warn("user: 没有管理员，已把最早的用户 #%d 提升为超级管理员", first.ID)
		}
		if keeper == nil {
			return nil
		}
		return tx.Model(&database.User{}).Where("id = ?", keeper.ID).Update("super_admin_slot", 1).Error
	})
}

// ensureNoOtherSuperAdmin 确认除 targetID 外没有在册管理员；有则拒绝再造一个。
func ensureNoOtherSuperAdmin(db *gorm.DB, targetID uint) error {
	var count int64
	if err := db.Model(&database.User{}).
		Where("role = ? AND status = ? AND id <> ?", "admin", 1, targetID).
		Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return ErrSuperAdminExists
	}
	return nil
}

func ToggleUserStatus(db *gorm.DB, userID uint) error {
	return db.Transaction(func(tx *gorm.DB) error {
		var target database.User
		if err := tx.First(&target, userID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrUserNotFound
			}
			return err
		}
		newStatus := 1
		if target.Status == 1 {
			newStatus = 0
		}
		if err := ensureAdminRemains(tx, target, nil, &newStatus); err != nil {
			return err
		}
		if target.Role == "admin" && target.Status == 0 && newStatus == 1 {
			if err := ensureNoOtherSuperAdmin(tx, target.ID); err != nil {
				return err
			}
		}
		updates := map[string]interface{}{"status": newStatus}
		if target.Role == "admin" && newStatus == 1 {
			updates["super_admin_slot"] = 1
		} else {
			// 非管理员、或把管理员停用：都必须释放唯一槽位。
			updates["super_admin_slot"] = nil
		}
		res := tx.Model(&target).Updates(updates)
		if res.Error != nil {
			if isSuperAdminSlotViolation(res.Error) {
				return ErrSuperAdminExists
			}
			return res.Error
		}
		return nil
	})
}

func DeleteUser(db *gorm.DB, userID uint) error {
	return db.Transaction(func(tx *gorm.DB) error {
		var target database.User
		if err := tx.First(&target, userID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrUserNotFound
			}
			return err
		}
		disabled := 0
		if err := ensureAdminRemains(tx, target, nil, &disabled); err != nil {
			return err
		}
		// App guards may retain users their own business data still references.
		if blocked, err := database.UserDeletionBlocked(tx, userID); err != nil {
			return err
		} else if blocked {
			return ErrUserDeleteBlocked
		}
		if err := tx.Where("user_id = ?", userID).Delete(&database.SecurityQuestion{}).Error; err != nil {
			return err
		}
		if err := tx.Where("user_id = ?", userID).Delete(&database.SystemConfig{}).Error; err != nil {
			return err
		}
		// Let apps drop their per-user metadata before the user row goes away.
		if err := database.CleanupUserAppData(tx, userID); err != nil {
			return err
		}
		return tx.Delete(&target).Error
	})
}

func ResetPassword(db *gorm.DB, userID uint, newPassword string) error {
	if err := validatePassword(newPassword); err != nil {
		return err
	}
	hashedPassword, err := auth.HashPassword(newPassword)
	if err != nil {
		return err
	}
	result := db.Model(&database.User{}).Where("id = ?", userID).Updates(map[string]interface{}{
		"password":     hashedPassword,
		"auth_version": gorm.Expr("auth_version + 1"),
		"api_key":      auth.GenerateAPIKey(),
	})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrUserNotFound
	}
	return nil
}

func ResetAdminPassword(db *gorm.DB) error {
	var user database.User
	if err := db.Where("role = ?", "admin").First(&user).Error; err != nil {
		return fmt.Errorf("未找到管理员账号")
	}

	defaultPassword := "admin123"
	hashedPassword, err := auth.HashPassword(defaultPassword)
	if err != nil {
		return err
	}
	if err := db.Model(&user).Updates(map[string]interface{}{
		"password":     hashedPassword,
		"auth_version": gorm.Expr("auth_version + 1"),
		"api_key":      auth.GenerateAPIKey(),
	}).Error; err != nil {
		return err
	}

	fmt.Printf("Admin password has been reset to: %s\n", defaultPassword)
	return nil
}

func CheckAuth(db *gorm.DB, userID uint, requireLogin string) map[string]interface{} {
	result := map[string]interface{}{
		"authenticated": false,
		"require_login": requireLogin,
		"user":          nil,
	}

	if userID > 0 {
		var user database.User
		if err := db.First(&user, userID).Error; err == nil && user.Status == 1 {
			result["authenticated"] = true
			result["user"] = map[string]interface{}{
				"id":       user.ID,
				"username": user.Username,
				"role":     user.Role,
			}
		}
	}

	return result
}

func GetCurrentUser(db *gorm.DB, userID uint) (map[string]interface{}, error) {
	var user database.User
	if err := db.First(&user, userID).Error; err != nil {
		return nil, err
	}

	var sq database.SecurityQuestion
	hasQuestions := db.Where("user_id = ?", userID).First(&sq).Error == nil

	return map[string]interface{}{
		"id":                     user.ID,
		"username":               user.Username,
		"role":                   user.Role,
		"api_key":                user.APIKey,
		"has_password":           user.Password != "",
		"has_security_questions": hasQuestions,
		"fnos_bound":             user.FnOSUserID != nil,
		"fnos_username":          user.FnOSUsername,
	}, nil
}

// BindFnOSAccountSelf 把当前登录的应用账号绑定到网关身份所在的飞牛 NAS
// 账号——即「先用账号密码使用，后期再绑定」的路径。绑定关系仍只经飞牛授权
// 正门建立：身份必须来自网关 socket 或一次性票据，绝不静默读取 X-Trim-*。
// 已绑定同一飞牛账号时幂等成功（只刷新飞牛用户名），绑定冲突沿用
// ErrFnOSAlreadyBound 让 handler 映射 409。
func BindFnOSAccountSelf(db *gorm.DB, identity FnOSIdentity, userID uint) (map[string]interface{}, error) {
	identity.Username = NormalizeUsername(identity.Username)
	if identity.UserID == 0 || identity.Username == "" {
		return nil, fmt.Errorf("飞牛登录信息无效")
	}
	var result map[string]interface{}
	err := db.Transaction(func(tx *gorm.DB) error {
		var target database.User
		if err := tx.First(&target, userID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrUserNotFound
			}
			return err
		}
		var linked database.User
		if err := tx.Where("fn_os_user_id = ?", identity.UserID).First(&linked).Error; err == nil {
			if linked.ID != target.ID {
				return ErrFnOSAlreadyBound
			}
			// 幂等：同一飞牛账号重复绑定只刷新用户名。
			if target.FnOSUsername != identity.Username {
				if err := tx.Model(&target).Update("fn_os_username", identity.Username).Error; err != nil {
					return err
				}
				target.FnOSUsername = identity.Username
			}
			result = selfBindResult(target)
			return nil
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if target.FnOSUserID != nil && *target.FnOSUserID != identity.UserID {
			return fmt.Errorf("当前账号已绑定其他飞牛 NAS 账号")
		}
		updates := map[string]interface{}{
			"fn_os_user_id":  identity.UserID,
			"fn_os_username": identity.Username,
		}
		if target.AuthVersion == 0 {
			target.AuthVersion = 1
			updates["auth_version"] = target.AuthVersion
		}
		if err := tx.Model(&target).Updates(updates).Error; err != nil {
			return err
		}
		target.FnOSUserID = &identity.UserID
		target.FnOSUsername = identity.Username
		result = selfBindResult(target)
		return nil
	})
	return result, err
}

func selfBindResult(user database.User) map[string]interface{} {
	return map[string]interface{}{
		"id":            user.ID,
		"username":      user.Username,
		"fnos_bound":    true,
		"fnos_username": user.FnOSUsername,
	}
}

func RegenerateAPIKey(db *gorm.DB, userID uint) (string, error) {
	newKey := auth.GenerateAPIKey()
	if err := db.Model(&database.User{}).Where("id = ?", userID).Update("api_key", newKey).Error; err != nil {
		return "", err
	}
	return newKey, nil
}

func getJWTSecret(db *gorm.DB) string {
	var config database.SystemConfig
	if err := db.Where(map[string]interface{}{"user_id": 0, "key": "jwt_secret"}).First(&config).Error; err != nil {
		return ""
	}
	return config.Value
}
