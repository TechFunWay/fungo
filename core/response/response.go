package response

import (
	"net/http"

	"github.com/TechFunWay/fungo/core/codes"

	"github.com/gin-gonic/gin"
)

type Response struct {
	Code    int         `json:"code"`
	Message string      `json:"message"`
	Data    interface{} `json:"data"`
}

// 业务码常量的真源已搬到纯件 core/codes（零第三方依赖）：命令行、单元测试、其它库
// 只想比一个码值时，不必再因为这里 import 了 gin 而背上整个 HTTP 框架。
// 这里保留同名导出，既有应用与 core 包的引用一行都不用改。
const (
	CodeSuccess            = codes.CodeSuccess
	CodeUnauthorized       = codes.CodeUnauthorized
	CodeForbidden          = codes.CodeForbidden
	CodeBadRequest         = codes.CodeBadRequest
	CodeConflict           = codes.CodeConflict
	CodeNotFound           = codes.CodeNotFound
	CodeTooManyRequests    = codes.CodeTooManyRequests
	CodeInternalError      = codes.CodeInternalError
	CodeServiceUnavailable = codes.CodeServiceUnavailable
	CodeUserExists         = codes.CodeUserExists
	CodeInvalidCredentials = codes.CodeInvalidCredentials
	CodeRegisterDisabled   = codes.CodeRegisterDisabled
	CodeModuleDisabled     = codes.CodeModuleDisabled
	CodeLastSpaceAdmin     = codes.CodeLastSpaceAdmin
	CodeAlreadyInSpace     = codes.CodeAlreadyInSpace
	CodeSingleFamilySpace  = codes.CodeSingleFamilySpace
)

// IsBaseCode 报告码值是否落在底座保留区间（1001–1099）；应用自定义码从 2001 起。
func IsBaseCode(code int) bool { return codes.IsBase(code) }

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
