package wangsu

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"ddyidc/internal/cdnsell/provider"
)

// 内部错误分类：上层用 errors.Is 判别，不要比对字符串（任务书 6.5）。
var (
	// ErrUpstreamConfig 上游配置/鉴权问题（431 路径错、433 未开程序化访问、462 签名错、401/403）。出现即告警，不重试。
	ErrUpstreamConfig = errors.New("上游配置错误")
	// ErrUpstreamUnavailable 上游故障或限频，可退避重试。
	ErrUpstreamUnavailable = errors.New("上游服务不可用")
	// ErrInvalidArgument 请求参数被上游拒绝。
	ErrInvalidArgument = errors.New("参数不合法")
	// ErrUpstreamNotFound 上游资源不存在；由各方法翻译成 provider.ErrDomainNotFound 等语义。
	ErrUpstreamNotFound = errors.New("上游资源不存在")
	// ErrAlreadyUndeployed 卸载请求打到了未部署的项目（可视为幂等成功）。
	ErrAlreadyUndeployed = errors.New("上游项目未部署")
	// ErrNameConflict 项目名已存在（AddDomain 靠它做幂等复用）。
	ErrNameConflict = errors.New("上游项目名称已存在")
	// ErrPropertyInUse 项目仍处于部署状态，必须先卸载（409 PropertyInUse）。
	ErrPropertyInUse = errors.New("上游项目仍在使用")
	// ErrDeploymentInFlight 该项目已有部署/卸载任务在排队，需等它结束（409 DuplicateDeployment）。
	ErrDeploymentInFlight = errors.New("上游部署任务进行中")
)

// codeSentinels 把需要分支处理的业务码翻译成可判别错误，其余业务码保持 ErrInvalidArgument。
var codeSentinels = []struct {
	needle string
	err    error
}{
	{"PropertyNotDeployed", ErrAlreadyUndeployed},
	{"DuplicatePropertyName", ErrNameConflict},
	{"PropertyInUse", ErrPropertyInUse},
	{"DuplicateDeployment", ErrDeploymentInFlight},
}

func sentinelFor(code string) error {
	for _, item := range codeSentinels {
		if strings.Contains(code, item.needle) {
			return item.err
		}
	}
	return nil
}

// upstreamErrorBody 只取 code。上游 message 原文可能带内部信息，
// 禁止进入错误串、日志与前端（任务书 8.3）。
type upstreamErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func upstreamCode(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var body upstreamErrorBody
	if json.Unmarshal(raw, &body) != nil {
		return ""
	}
	return sanitizeCode(body.Code)
}

// sanitizeCode 只放行短标识符形态的错误码，其余一律丢弃，防止上游文本进入错误串。
func sanitizeCode(code string) string {
	code = strings.TrimSpace(code)
	if code == "" || len(code) > 40 {
		return ""
	}
	for _, r := range code {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-', r == '.':
		default:
			return ""
		}
	}
	return code
}

func hasCode(code, needle string) bool {
	return code != "" && strings.Contains(code, needle)
}

// isThrottled 频次类错误：请求未被处理，任何方法都可以立即重试。
func isThrottled(status int) bool {
	switch status {
	case 429, 435, 436, 438, 446:
		return true
	default:
		return false
	}
}

// mapHTTPError 把上游状态码映射成内部错误，且绝不把上游 message 带进错误串。
func mapHTTPError(status int, raw []byte) error {
	code := upstreamCode(raw)
	suffix := ""
	if code != "" {
		suffix = "，" + code
	}
	if code != "" {
		if sentinel := sentinelFor(code); sentinel != nil {
			return fmt.Errorf("%w（HTTP %d%s）", sentinel, status, suffix)
		}
	}
	switch {
	case status == 404:
		return fmt.Errorf("%w（HTTP 404%s）", ErrUpstreamNotFound, suffix)
	case status == 431 || hasCode(code, "MatchApiNone"):
		return fmt.Errorf("%w：上游接口路径不存在（HTTP 431%s），请核对接口清单", ErrUpstreamConfig, suffix)
	case status == 432 || hasCode(code, "ApiPrivilegeError"):
		return fmt.Errorf("%w：该账号未开放此接口（HTTP 432%s）", provider.ErrCapabilityNotOpen, suffix)
	case status == 433 || hasCode(code, "NoProgrammaticAccess"):
		return fmt.Errorf("%w：上游账号未开启程序化访问（HTTP 433%s）", ErrUpstreamConfig, suffix)
	case status == 462 || hasCode(code, "AuthorizationError"):
		// [wangsu] 462 一定是自己签名算错，属于 P1 缺陷：不重试、不清除，直接暴露告警。
		return fmt.Errorf("%w：上游签名校验失败（HTTP 462%s）", ErrUpstreamConfig, suffix)
	case status == 401 || status == 403:
		return fmt.Errorf("%w：上游鉴权失败（HTTP %d%s）", ErrUpstreamConfig, status, suffix)
	case isThrottled(status):
		return fmt.Errorf("%w：上游调用超过频次限制（HTTP %d%s）", ErrUpstreamUnavailable, status, suffix)
	case status >= 500:
		return fmt.Errorf("%w：上游返回 HTTP %d%s", ErrUpstreamUnavailable, status, suffix)
	case status >= 400:
		return fmt.Errorf("%w：上游业务校验失败（HTTP %d%s）", ErrInvalidArgument, status, suffix)
	default:
		return fmt.Errorf("%w：上游返回 HTTP %d%s", ErrUpstreamUnavailable, status, suffix)
	}
}
