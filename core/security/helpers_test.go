package security

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/TechFunWay/fungo/core/auth"
	"github.com/TechFunWay/fungo/core/database"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// --- 数据库与模型辅助 ---------------------------------------------------

// newTestDB 建一个内存 SQLite，只迁移 core/security 用到的两张表。
// 统一 MaxOpenConns(1)：并发用例里保证所有 goroutine 复用同一个连接，
// 也让 :memory: 库不会被连接池拆成多个空库（写错误已静音，用 Discard）。
func newTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	return openTestDB(t, gormlogger.Discard)
}

// newNoisyTestDB 保留 GORM 告警日志，仅本机排障时替换 newTestDB 使用。
func newNoisyTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	return openTestDB(t, gormlogger.Default)
}

func openTestDB(t *testing.T, lg gormlogger.Interface) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: lg})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("underlying db: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	if err := db.AutoMigrate(&database.User{}, &database.SecurityQuestion{}, &SecurityAnswerAttempt{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

// seedUser 建一个密码为 secret123 的账号并返回其记录。
func seedUser(t *testing.T, db *gorm.DB, username string) database.User {
	t.Helper()
	u := database.User{
		Username:    username,
		Password:    mustBcrypt(t, "secret123"),
		Role:        "user",
		Status:      1,
		AuthVersion: 1,
	}
	if err := db.Create(&u).Error; err != nil {
		t.Fatalf("seed user: %v", err)
	}
	return u
}

// seedQuestions 直接写入指定“存储形态”的答案，构造历史数据。
func seedQuestions(t *testing.T, db *gorm.DB, userID uint, q1, stored1, q2, stored2, q3, stored3 string) database.SecurityQuestion {
	t.Helper()
	sq := database.SecurityQuestion{
		UserID: userID, Question1: q1, Answer1: stored1,
		Question2: q2, Answer2: stored2, Question3: q3, Answer3: stored3,
	}
	if err := db.Create(&sq).Error; err != nil {
		t.Fatalf("seed questions: %v", err)
	}
	return sq
}

// loadUserByUsername 按用户名取用户；不存在时返回零值与 false。
func loadUserByUsername(t *testing.T, db *gorm.DB, username string) (database.User, bool) {
	t.Helper()
	var u database.User
	err := db.Where("username = ?", username).First(&u).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return database.User{}, false
	}
	if err != nil {
		t.Fatalf("load user %q: %v", username, err)
	}
	return u, true
}

func loadQuestions(t *testing.T, db *gorm.DB, userID uint) database.SecurityQuestion {
	t.Helper()
	var sq database.SecurityQuestion
	if err := db.Where("user_id = ?", userID).First(&sq).Error; err != nil {
		t.Fatalf("load questions: %v", err)
	}
	return sq
}

func countQuestionRows(t *testing.T, db *gorm.DB, userID uint) int64 {
	t.Helper()
	var n int64
	if err := db.Model(&database.SecurityQuestion{}).Where("user_id = ?", userID).Count(&n).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

// --- 历史哈希算法复刻（与 core/auth 未导出的 legacyHash 一致） -----------

// legacyHash 复刻 smallgo 时代的双层 MD5：md5(md5(x))。
func legacyHash(x string) string {
	first := md5.Sum([]byte(x))
	second := md5.Sum([]byte(hex.EncodeToString(first[:])))
	return hex.EncodeToString(second[:])
}

// md5Hex 复刻前端旧版对答案做的单层 MD5。
func md5Hex(x string) string {
	sum := md5.Sum([]byte(x))
	return hex.EncodeToString(sum[:])
}

// sha256Hex 复刻新版前端对答案做的单层 SHA-256。
func sha256Hex(x string) string {
	sum := sha256.Sum256([]byte(x))
	return hex.EncodeToString(sum[:])
}

func mustBcrypt(t *testing.T, x string) string {
	t.Helper()
	h, err := auth.HashPassword(x)
	if err != nil {
		t.Fatalf("bcrypt(%q): %v", x, err)
	}
	return h
}

func isBcryptHash(s string) bool {
	return len(s) > 4 && (s[:4] == "$2a$" || s[:4] == "$2b$")
}

// --- HTTP 测试辅助 ------------------------------------------------------

// newTestRouter 复刻 core/server 的挂载方式：public 组直通、auth 组要求
// X-Test-Uid 头（模拟 RequireAuth 注入 userID）；另提供不带鉴权中间件的
// 裸路由，用于验证 handler 自身在“无登录态上下文”下的行为。
type testRouter struct {
	Protected *gin.Engine // 正常挂载：auth 组带模拟鉴权中间件
	Bare      *gin.Engine // 裸挂载：不注入 userID
}

func newTestRouter(t *testing.T, db *gorm.DB) testRouter {
	t.Helper()
	gin.SetMode(gin.TestMode)

	protected := gin.New()
	api := protected.Group("/api")
	authGrp := api.Group("")
	authGrp.Use(func(c *gin.Context) {
		h := c.GetHeader("X-Test-Uid")
		id, err := strconv.ParseUint(h, 10, 64)
		if h == "" || err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"code": 401, "message": "未登录"})
			return
		}
		c.Set("userID", uint(id))
		c.Next()
	})
	RegisterRoutes(api.Group(""), authGrp, db)

	bare := gin.New()
	bapi := bare.Group("/api")
	RegisterRoutes(bapi.Group(""), bapi.Group(""), db)
	return testRouter{Protected: protected, Bare: bare}
}

// jsonBody 是测试里发起 JSON 请求体的便捷别名。
type jsonBody map[string]any

// doJSON 发一个 JSON 请求；uid 为空表示不带登录态头。
func doJSON(r *gin.Engine, method, path, uid string, body any) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			panic(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if uid != "" {
		req.Header.Set("X-Test-Uid", uid)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// doRaw 发送任意原始请求体（绕过结构体，构造非法 JSON 等场景）。
func doRaw(r *gin.Engine, method, path, uid, raw string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewBufferString(raw))
	req.Header.Set("Content-Type", "application/json")
	if uid != "" {
		req.Header.Set("X-Test-Uid", uid)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func decodeBody(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", w.Body.String(), err)
	}
	return out
}
