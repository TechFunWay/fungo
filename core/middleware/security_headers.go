package middleware

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// SecurityHeaders 给所有响应补一组不依赖页面结构的基础安全头：
//   - nosniff：禁止浏览器猜 MIME，避免把上传的文本当脚本执行；
//   - X-Frame-Options: SAMEORIGIN：只允许同源嵌套，降低点击劫持；
//   - Referrer-Policy：跨站跳转不泄漏应用内地址；
//   - Permissions-Policy：只保留拍照类功能需要的相机权限；
//   - HSTS：仅在 HTTPS（含可信反代 X-Forwarded-Proto=https）时下发。
//
// 这里刻意不下发 CSP：各应用 frontend 的 index.html 普遍带首帧主题内联脚本，
// 统一收紧 script-src 会把它们打掉。需要 CSP 的应用在自己的路由上单独加，
// 按自己的资源清单写白名单。
func SecurityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.Writer.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Permissions-Policy", "camera=(self), microphone=(), geolocation=()")
		if isSecureRequest(c.Request) {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		c.Next()
	}
}

func isSecureRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}
