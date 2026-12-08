package wangsu

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"ddyidc/internal/cdnsell/provider"
)

// GetUsage 走 POST /cdn/report/vol：报表只支持按 filters.hostnames 过滤，
// 返回的 dataSeries 里没有域名维度，所以必须靠 Domain.Hostname（任务书 3.0）。
func (c *Client) GetUsage(ctx context.Context, account provider.Account, domain provider.Domain, start, end time.Time) ([]provider.UsagePoint, error) {
	hostname := strings.ToLower(strings.TrimSpace(domain.Hostname))
	if hostname == "" {
		return nil, fmt.Errorf("%w：网宿报表只能按域名过滤，缺少加速域名", ErrInvalidArgument)
	}
	if start.IsZero() || end.IsZero() || !end.After(start) {
		return nil, fmt.Errorf("%w：查询时间范围无效", ErrInvalidArgument)
	}
	query := url.Values{
		"startdate": {start.UTC().Format(time.RFC3339)},
		"enddate":   {end.UTC().Format(time.RFC3339)},
		// [wangsu] 坑4：type 只能是 fiveminutes/hourly/daily/monthly，写 minutes 直接 400。
		"type": {"fiveminutes"},
	}
	body := map[string]any{"filters": map[string]any{"hostnames": []string{hostname}}}
	var out volumeReport
	if err := c.call(ctx, account, callRequest{
		method: http.MethodPost,
		path:   pathReportVol,
		query:  query,
		body:   body,
		out:    &out,
	}); err != nil {
		return nil, fmt.Errorf("查询上游用量失败: %w", err)
	}
	scale, err := bytesPerUnit(out.DataUnit)
	if err != nil {
		return nil, err
	}
	points := make([]provider.UsagePoint, 0, len(out.DataSeries))
	for _, item := range out.DataSeries {
		started, parseErr := time.Parse(time.RFC3339, item.Timestamp)
		if parseErr != nil {
			return nil, fmt.Errorf("%w：上游用量时间格式无效", ErrUpstreamUnavailable)
		}
		started = started.UTC()
		if started.Before(start) || !started.Before(end) || item.Data < 0 {
			continue
		}
		points = append(points, provider.UsagePoint{
			Start: started,
			End:   started.Add(5 * time.Minute),
			Bytes: int64(math.Round(item.Data * scale)),
		})
	}
	return fillMissingWindows(points, start, end), nil
}

// bytesPerUnit 把上游的 dataUnit 换算成字节倍率。认不出的单位一律报错，绝不按 1 处理。
func bytesPerUnit(unit string) (float64, error) {
	switch strings.ToLower(strings.TrimSpace(unit)) {
	case "byte", "bytes":
		return 1, nil
	case "kilobyte", "kilobytes":
		return 1024, nil
	case "megabyte", "megabytes":
		return 1024 * 1024, nil
	case "gigabyte", "gigabytes":
		return 1024 * 1024 * 1024, nil
	default:
		return 0, fmt.Errorf("%w：上游用量单位无法识别", ErrUpstreamUnavailable)
	}
}

// fillMissingWindows 补齐没有数据的 5 分钟窗口。
// [wangsu] 实测（2026-12-08）上游会对查询区间补零返回，但窗口缺失会让
// cdnsell 的 validateUsageSeries 直接判"计量窗口缺失"并卡住整条计量游标，
// 所以这里再兜一层：缺的窗口按 0 补，和上游自己的补零语义一致。
func fillMissingWindows(points []provider.UsagePoint, start, end time.Time) []provider.UsagePoint {
	step := 5 * time.Minute
	windowStart := start.UTC().Truncate(step)
	windowEnd := end.UTC().Truncate(step)
	if !windowEnd.After(windowStart) {
		return points
	}
	index := make(map[time.Time]provider.UsagePoint, len(points))
	for _, point := range points {
		index[point.Start.UTC()] = point
	}
	out := make([]provider.UsagePoint, 0, int(windowEnd.Sub(windowStart)/step))
	for current := windowStart; current.Before(windowEnd); current = current.Add(step) {
		if point, ok := index[current]; ok {
			out = append(out, point)
			continue
		}
		out = append(out, provider.UsagePoint{Start: current, End: current.Add(step), Bytes: 0})
	}
	return out
}
