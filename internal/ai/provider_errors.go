package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
)

// mapProviderError 把上游错误翻译成对客户的统一错误：上游原文、错误码与内部
// 字段都不外泄，只保留"可重试/不可重试"的语义差异。
func mapProviderError(err error, action string) error {
	if err == nil {
		return nil
	}
	var pe *ProviderError
	if !errors.As(err, &pe) {
		return wrapError(http.StatusBadGateway, ErrUpstreamFailed, action, err)
	}
	switch {
	case pe.HTTPStatus == http.StatusTooManyRequests:
		return wrapError(http.StatusTooManyRequests, ErrUpstreamFailed, "上游调用过于频繁，请稍后重试", err)
	case pe.Code == "35711301":
		return conflict("上游已存在同名 Key，请更换名称后重试")
	case pe.Code == "35711325" || pe.Code == "35719077":
		return invalidParam("IP 白名单不被上游接受，请检查格式与数量")
	case pe.Code == "35711321":
		return invalidParam("上游 Key 分组不存在")
	case pe.Code == "35711327":
		return invalidParam("上游模型配置不存在，请联系管理员")
	case pe.Code == "35712002":
		return conflict("上游限额配置已存在")
	case pe.Code == "35712009":
		return invalidParam("同一周期的限额规则只能有一条")
	case pe.HTTPStatus == http.StatusNotFound:
		return notFound(action)
	case pe.HTTPStatus == http.StatusForbidden:
		return wrapError(http.StatusBadGateway, ErrUpstreamFailed, action, err)
	case pe.HTTPStatus >= 500:
		return wrapError(http.StatusBadGateway, ErrUpstreamFailed, action+"，请稍后重试", err)
	default:
		return wrapError(http.StatusBadGateway, ErrUpstreamFailed, action, err)
	}
}

// notify 可选通知：没有注入实现或场景被关闭时静默跳过，不影响主流程。
func (s *Service) notify(ctx context.Context, scene string, uid int64, businessID string, params map[string]string) error {
	if s.notifier == nil {
		return nil
	}
	settings, err := s.LoadSettings(ctx)
	if err != nil {
		return err
	}
	if len(settings.NotifyChannels) > 0 && string(settings.NotifyChannels) != "{}" {
		var channels map[string]bool
		if err := json.Unmarshal(settings.NotifyChannels, &channels); err == nil {
			if enabled, ok := channels[scene]; ok && !enabled {
				return nil
			}
		}
	}
	return s.notifier.NotifyCustomer(ctx, scene, uid, businessID, params)
}
