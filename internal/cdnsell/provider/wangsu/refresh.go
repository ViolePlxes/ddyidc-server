package wangsu

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"ddyidc/internal/cdnsell/provider"
)

// 缓存刷新/预热。任务书 3.0.1 说 p2_worker 传 file/dir，实际传的是 cdnsell 自己的
// 任务类型（p2_tools.go:123）：url_refresh / dir_refresh / url_purge。
const (
	cdnsellRefreshFile = "url_refresh"
	cdnsellRefreshDir  = "dir_refresh"
	cdnsellRefreshWarm = "url_purge"
)

// SubmitRefresh 提交刷新/预取任务，返回上游任务 ID。
// [wangsu] file 与 dir 用的是不同字段（fileUrls / dirUrls），
// 用错字段上游直接 400 EmptyPurgeUrl（任务书 3.0.1 已踩过）。
func (c *Client) SubmitRefresh(ctx context.Context, account provider.Account, kind string, urls []string) (string, error) {
	cleaned := make([]string, 0, len(urls))
	for _, item := range urls {
		if value := strings.TrimSpace(item); value != "" {
			cleaned = append(cleaned, value)
		}
	}
	if len(cleaned) == 0 {
		return "", fmt.Errorf("%w：请提供至少一个 URL", ErrInvalidArgument)
	}
	var (
		path string
		body map[string]any
	)
	switch kind {
	case cdnsellRefreshFile:
		path = pathPurges
		body = map[string]any{
			"name":     "ddyidc-refresh",
			"target":   targetProduction,
			"action":   "invalidate",
			"fileUrls": toAnyStrings(cleaned),
		}
	case cdnsellRefreshDir:
		if len(cleaned) > 20 {
			return "", fmt.Errorf("%w：目录刷新一次最多 20 条", ErrInvalidArgument)
		}
		path = pathPurges
		body = map[string]any{
			"name":    "ddyidc-refresh-dir",
			"target":  targetProduction,
			"action":  "invalidate",
			"dirUrls": toAnyStrings(cleaned),
		}
	case cdnsellRefreshWarm:
		path = pathPrefetches
		files := make([]any, 0, len(cleaned))
		for _, item := range cleaned {
			files = append(files, map[string]any{"url": item})
		}
		body = map[string]any{"name": "ddyidc-prefetch", "fileList": files}
	default:
		return "", fmt.Errorf("%w：不支持的刷新类型", ErrInvalidArgument)
	}
	var header http.Header
	if err := c.call(ctx, account, callRequest{
		method:  http.MethodPost,
		path:    path,
		body:    body,
		headers: &header,
	}); err != nil {
		return "", fmt.Errorf("上游提交刷新任务失败: %w", err)
	}
	taskID := locationID(header)
	if taskID == "" {
		return "", fmt.Errorf("%w：上游未返回刷新任务 ID", ErrUpstreamUnavailable)
	}
	return taskID, nil
}

// GetRefreshProgress 返回 map{taskId, progress, status}。
// [wangsu] 上游状态是 waiting/inprogress/finished，而 p2_worker 只认
// 包含 success/complete/fail 的字样（p2_worker.go:407），必须在这里翻译。
func (c *Client) GetRefreshProgress(ctx context.Context, account provider.Account, taskID string) (map[string]any, error) {
	if strings.TrimSpace(taskID) == "" {
		return nil, fmt.Errorf("%w：缺少刷新任务 ID", ErrInvalidArgument)
	}
	task, err := c.purgeTask(ctx, account, taskID)
	if errors.Is(err, ErrUpstreamNotFound) {
		// 刷新与预热是两套接口，ID 不互通：purge 查不到就按预取再查一次。
		task, err = c.prefetchTask(ctx, account, taskID)
	}
	if err != nil {
		return nil, fmt.Errorf("查询上游刷新任务失败: %w", err)
	}
	status := "progressing"
	switch strings.ToLower(strings.TrimSpace(task.Status)) {
	case "finished", "succeeded", "success":
		if task.SuccessRate >= 100 {
			status = "success"
		} else {
			// 部分失败按失败上报，前台能看到百分比，不会假装全成功。
			status = "failed"
		}
	case "failed":
		status = "failed"
	}
	progress := task.SuccessRate
	if progress < 0 {
		progress = 0
	}
	return map[string]any{"taskId": taskID, "progress": progress, "status": status}, nil
}

func (c *Client) purgeTask(ctx context.Context, account provider.Account, taskID string) (refreshTaskState, error) {
	var out refreshTaskState
	if err := c.call(ctx, account, callRequest{
		method: http.MethodGet,
		path:   pathPurges + "/" + url.PathEscape(taskID),
		out:    &out,
	}); err != nil {
		return refreshTaskState{}, err
	}
	return out, nil
}

func (c *Client) prefetchTask(ctx context.Context, account provider.Account, taskID string) (refreshTaskState, error) {
	var out refreshTaskState
	if err := c.call(ctx, account, callRequest{
		method: http.MethodGet,
		path:   pathPrefetches + "/" + url.PathEscape(taskID),
		out:    &out,
	}); err != nil {
		return refreshTaskState{}, err
	}
	return out, nil
}
