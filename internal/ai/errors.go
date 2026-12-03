package ai

import (
	"errors"
	"fmt"
	"net/http"
)

// 对外错误码统一为 AI_<域>_<序号>。HTTP 状态与业务码分离：
// 平台接口（/api/v1、/admin/v1）返回 {code:<int>, message, errorCode}；
// OpenAI 兼容接口（/v1）返回 {"error":{message,type,code}}。
// 任何响应都不得透传上游原文、SQL、AK/SK 或 Key 明文。
const (
	StatusInvalidParam  = 1001
	StatusUnauthorized  = 1002
	StatusForbidden     = 1003
	StatusNotFound      = 1004
	StatusInternal      = 1005
	StatusTooManyReq    = 1006
	StatusUnavailable   = 1007
	StatusQuotaExceeded = 1008
)

const (
	ErrKeyInvalid      = "AI_AUTH_1001"
	ErrKeyDisabled     = "AI_AUTH_1002"
	ErrKeyExpired      = "AI_AUTH_1003"
	ErrKeyIPDenied     = "AI_AUTH_1004"
	ErrAccountInactive = "AI_AUTH_1005"
	ErrQuotaExceeded   = "AI_QUOTA_2001"
	ErrQuotaSyncFailed = "AI_QUOTA_2002"
	ErrModelDenied     = "AI_PROXY_1001"
	ErrUpstreamDenied  = "AI_PROXY_1002"
	ErrUpstreamTimeout = "AI_PROXY_1003"
	ErrUpstreamFailed  = "AI_PROXY_1004"
	ErrStreamBroken    = "AI_PROXY_1005"
	ErrNotConfigured   = "AI_RELAY_1001"
	ErrBillingFailed   = "AI_BILL_1001"
	ErrProvisionFailed = "AI_PROVISION_1001"
	ErrInvalidParam    = "AI_COMMON_1001"
	ErrConflict        = "AI_COMMON_1009"
	ErrInternal        = "AI_COMMON_1005"
	ErrNotFoundCode    = "AI_COMMON_1004"
	ErrForbiddenCode   = "AI_COMMON_1003"
)

// APIError 业务错误。Message 面向客户，不得包含内部细节。
type APIError struct {
	Status  int
	Code    string
	Message string
	cause   error
}

func (e *APIError) Error() string {
	if e == nil {
		return ""
	}
	if e.cause != nil {
		return e.Code + ": " + e.Message + ": " + e.cause.Error()
	}
	return e.Code + ": " + e.Message
}

func (e *APIError) Unwrap() error { return e.cause }

func newError(status int, code, message string) *APIError {
	if status == 0 {
		status = http.StatusBadRequest
	}
	return &APIError{Status: status, Code: code, Message: message}
}

func wrapError(status int, code, message string, cause error) *APIError {
	return &APIError{Status: status, Code: code, Message: message, cause: cause}
}

var (
	// ErrNotFound 用于记录不存在（404），具体文案由调用方补充。
	ErrNotFound = errors.New("ai: record not found")
	// ErrForbidden 用于跨账户访问（403）。
	ErrForbidden = errors.New("ai: forbidden")
)

// AsAPIError 归一错误；未知错误按 500 且不泄漏内部细节。
func AsAPIError(err error) *APIError {
	if err == nil {
		return nil
	}
	var api *APIError
	if errors.As(err, &api) {
		return api
	}
	switch {
	case errors.Is(err, ErrNotFound):
		return wrapError(http.StatusNotFound, ErrNotFoundCode, "记录不存在", err)
	case errors.Is(err, ErrForbidden):
		return wrapError(http.StatusForbidden, ErrForbiddenCode, "无权访问该资源", err)
	}
	return wrapError(http.StatusInternalServerError, ErrInternal, "服务内部错误，请稍后重试", err)
}

// StatusOf 返回对外 HTTP 状态码。
func StatusOf(err error) int {
	if err == nil {
		return http.StatusOK
	}
	return AsAPIError(err).Status
}

func invalidParam(format string, args ...any) error {
	return newError(http.StatusBadRequest, ErrInvalidParam, fmt.Sprintf(format, args...))
}

func notFound(message string) error {
	return wrapError(http.StatusNotFound, ErrNotFoundCode, message, ErrNotFound)
}

func forbidden(message string) error {
	return wrapError(http.StatusForbidden, ErrForbiddenCode, message, ErrForbidden)
}

func conflict(message string) error {
	return newError(http.StatusConflict, ErrConflict, message)
}

func unavailable(code, message string) error {
	return newError(http.StatusServiceUnavailable, code, message)
}
