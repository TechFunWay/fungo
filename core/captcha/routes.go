package captcha

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/TechFunWay/fungo/core/response"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// RegisterRoutes 挂验证码的创建接口（公开组）：
//
//	POST /api/captcha/image  {scene}            → {id, image, expires_in}
//	POST /api/captcha/otp    {scene, target}    → {expires_in}
//
// 校验不单独开公开接口：业务提交时在自己的 handler 里调 Verify / VerifyOTP，
// 避免多一个可被用来刷次数的入口。
func RegisterRoutes(public *gin.RouterGroup, db *gorm.DB, opts Options) {
	public.POST("/captcha/image", handleImage(db, opts))
	public.POST("/captcha/otp", handleOTP(db, opts))
}

func handleImage(db *gorm.DB, opts Options) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Scene string `json:"scene"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			response.ErrorBadRequest(c, "请求体不对：scene 必填")
			return
		}
		challenge, err := CreateImage(db, opts, req.Scene, c.ClientIP())
		if err != nil {
			writeError(c, err)
			return
		}
		image := "data:image/png;base64," + base64.StdEncoding.EncodeToString(challenge.PNG)
		response.Success(c, gin.H{
			"id":         challenge.ID,
			"image":      image,
			"expires_in": int(time.Until(challenge.ExpiresAt).Seconds()),
		})
	}
}

func handleOTP(db *gorm.DB, opts Options) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Scene  string `json:"scene"`
			Target string `json:"target"`
		}
		if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Scene) == "" || strings.TrimSpace(req.Target) == "" {
			response.ErrorBadRequest(c, "请求体不对：scene 与 target 必填")
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), defaultSendTimeout)
		defer cancel()
		challenge, err := CreateOTPContext(ctx, db, opts, req.Scene, req.Target, c.ClientIP())
		if err != nil {
			writeError(c, err)
			return
		}
		response.Success(c, gin.H{"expires_in": int(time.Until(challenge.ExpiresAt).Seconds())})
	}
}

func writeError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrInvalidScene), errors.Is(err, ErrInvalidTarget):
		response.ErrorBadRequest(c, err.Error())
	case errors.Is(err, ErrTooManyRequests):
		response.Error(c, http.StatusTooManyRequests, response.CodeTooManyRequests, err.Error())
	case errors.Is(err, ErrSenderMissing):
		response.Error(c, http.StatusServiceUnavailable, response.CodeServiceUnavailable, err.Error())
	default:
		// 发送失败或数据库错误都不把内部细节回给前端。
		response.ErrorInternal(c, "验证码生成失败，请稍后重试")
	}
}
