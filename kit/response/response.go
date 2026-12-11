package response

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

type Response struct {
	Code    int         `json:"code"`
	Message string      `json:"message"`
	Data    interface{} `json:"data"`
}

const (
	CodeSuccess            = 0
	CodeUnauthorized       = 401
	CodeForbidden          = 403
	CodeBadRequest         = 400
	CodeNotFound           = 404
	CodeInternalError      = 500
	CodeUserExists         = 1001
	CodeInvalidCredentials = 1002
	CodeRegisterDisabled   = 1003
)

// 底座业务码集中登记处：1001–1099 归 AppForge，应用自定义码从 2001 起，
// 不要在各 kit 包里再散开新常量（口径见父仓库 .agents/memory/api-error-messages.md）。
const (
	// CodeModuleDisabled 是被禁用模块的响应码（HTTP 404 + 本码，2026-11-29 设计 3.1）。
	CodeModuleDisabled = 1004
	// CodeLastSpaceAdmin 是「最后一个空间管理员不可降级/移除」（HTTP 422）。
	CodeLastSpaceAdmin = 1005
	// CodeAlreadyInSpace 是「该成员已在此空间中」（HTTP 409）。
	CodeAlreadyInSpace = 1006
	// CodeSingleFamilySpace 是「已属于一个家庭空间」（当前版本限一个，HTTP 409）。
	CodeSingleFamilySpace = 1007
)

func Success(c *gin.Context, data interface{}) {
	c.JSON(http.StatusOK, Response{
		Code:    CodeSuccess,
		Message: "success",
		Data:    data,
	})
}

// SuccessPage wraps a paginated list in the standard envelope as
// { items, total, page, pageSize }. Use it for every list endpoint so clients
// can share one pagination helper.
func SuccessPage(c *gin.Context, items interface{}, total int64, page, pageSize int) {
	Success(c, gin.H{
		"items":    items,
		"total":    total,
		"page":     page,
		"pageSize": pageSize,
	})
}

func Error(c *gin.Context, httpCode int, code int, message string) {
	c.JSON(httpCode, Response{
		Code:    code,
		Message: message,
		Data:    nil,
	})
}

func ErrorUnauthorized(c *gin.Context, message string) {
	Error(c, http.StatusUnauthorized, CodeUnauthorized, message)
}

func ErrorForbidden(c *gin.Context, message string) {
	Error(c, http.StatusForbidden, CodeForbidden, message)
}

func ErrorBadRequest(c *gin.Context, message string) {
	Error(c, http.StatusBadRequest, CodeBadRequest, message)
}

func ErrorNotFound(c *gin.Context, message string) {
	Error(c, http.StatusNotFound, CodeNotFound, message)
}

func ErrorInternal(c *gin.Context, message string) {
	Error(c, http.StatusInternalServerError, CodeInternalError, message)
}
