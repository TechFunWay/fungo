package middleware

import (
	"net/http"
	"strings"
	"time"

	"github.com/TechFunWay/fungo/core/auth"
	"github.com/TechFunWay/fungo/core/database"
	"github.com/TechFunWay/fungo/core/logger"
	"github.com/TechFunWay/fungo/core/response"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func LimitJSONBody(maxBytes int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		// JSON endpoints must not become unlimited merely because a caller omits
		// Content-Type or labels the same body as text/plain. Multipart uploads
		// have their own, much larger endpoint-specific limit.
		contentType := strings.ToLower(strings.TrimSpace(c.GetHeader("Content-Type")))
		if !strings.HasPrefix(contentType, "multipart/form-data") {
			c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes)
		}
		c.Next()
	}
}

func CORS(origin string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Access-Control-Allow-Origin", origin)
		c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		c.Header("Access-Control-Allow-Headers", "Origin, Content-Type, Authorization, X-API-Key, X-App-Token")
		if c.Request.Method == "OPTIONS" {
			c.AbortWithStatus(204)
			return
		}
		c.Next()
	}
}

func RequireAuth(jwtSecret string, db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		if user, ok := authenticate(c, jwtSecret, db); ok {
			setUserContext(c, user)
			c.Next()
			return
		}

		response.ErrorUnauthorized(c, "未授权")
		c.Abort()
	}
}

func OptionalAuth(jwtSecret string, db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		if user, ok := authenticate(c, jwtSecret, db); ok {
			setUserContext(c, user)
		}
		c.Next()
	}
}

func authenticate(c *gin.Context, jwtSecret string, db *gorm.DB) (database.User, bool) {
	if apiKey := c.GetHeader("X-API-Key"); apiKey != "" {
		var user database.User
		if err := db.Where("api_key = ? AND status = ?", apiKey, 1).First(&user).Error; err == nil {
			return user, true
		}
	}

	// 取令牌顺序（2026-12-14 定，全应用一致）：Authorization → X-App-Token → token Cookie。
	// 中间那条是给飞牛统一网关留的：网关接入层把 Authorization 当成**它自己的**会话凭证，
	// 应用 JWT 到那儿直接被判 invalid token，请求根本进不了应用；所以网关域前端改带
	// X-App-Token，同时服务端种的 HttpOnly Cookie 作为主通道（WebView 可能两者只成其一）。
	// 与家族参考实现同源：notepad 1.5.2、rental f0df3f0。
	tokenString := ""
	if authHeader := c.GetHeader("Authorization"); strings.HasPrefix(authHeader, "Bearer ") {
		tokenString = strings.TrimPrefix(authHeader, "Bearer ")
	} else if appToken := strings.TrimSpace(c.GetHeader("X-App-Token")); appToken != "" {
		tokenString = appToken
	} else if cookie, err := c.Cookie("token"); err == nil {
		tokenString = cookie
	}
	if tokenString == "" {
		return database.User{}, false
	}

	userID, _, _, authVersion, err := auth.ParseToken(tokenString, jwtSecret)
	if err != nil {
		return database.User{}, false
	}
	var user database.User
	if err := db.Where("id = ? AND status = ?", userID, 1).First(&user).Error; err != nil {
		return database.User{}, false
	}
	return user, user.AuthVersion == authVersion
}

func setUserContext(c *gin.Context, user database.User) {
	c.Set("userID", user.ID)
	c.Set("username", user.Username)
	c.Set("role", user.Role)
}

func RequireAdmin() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.GetString("role") != "admin" {
			response.ErrorForbidden(c, "禁止访问")
			c.Abort()
			return
		}
		c.Next()
	}
}

func Logger() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		path := c.Request.URL.Path
		method := c.Request.Method

		c.Next()

		latency := time.Since(start)
		status := c.Writer.Status()
		ip := c.ClientIP()

		logger.Info("%3d | %13v | %15s | %-7s %s", status, latency, ip, method, path)
	}
}
