package core

// ErrorCode 是跨协议映射的错误分类。
type ErrorCode string

const (
	CodeInvalidRequest      ErrorCode = "invalid_request"
	CodeUnsupported         ErrorCode = "unsupported"
	CodeNotFound            ErrorCode = "not_found"
	CodeProviderDisabled    ErrorCode = "provider_disabled"
	CodeNeedsLogin          ErrorCode = "needs_login"
	CodePermission          ErrorCode = "permission"
	CodeRateLimited         ErrorCode = "rate_limited"
	CodeUpstreamUnavailable ErrorCode = "upstream_unavailable"
	CodeInternal            ErrorCode = "internal"
)

// Error 是数据面返回的结构化错误。
type Error struct {
	Code    ErrorCode
	Message string
	Cause   error
}

// Error 实现 error 接口。
func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }

// Unwrap 暴露底层原因供 errors.Is / errors.As 检查。
func (e *Error) Unwrap() error { return e.Cause }

// NewError 创建一个不含底层原因的结构化错误。
func NewError(code ErrorCode, message string) error {
	return &Error{Code: code, Message: message}
}
