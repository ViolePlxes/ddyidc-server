package ai

import (
	"context"
	"encoding/json"
	"time"

	"ddyidc/internal/shared/snowflake"
)

// RunQuotaSync 重试额度同步队列；每条最多 8 次，退避 2^retry 分钟封顶 2 小时。
func (s *Service) RunQuotaSync(ctx context.Context) error {
	now := s.now()
	var rows []QuotaSync
	if err := s.db.WithContext(ctx).Table(quotaSyncTable).
		Where("status IN (?,?) AND (next_retry_at IS NULL OR next_retry_at <= ?)", "pending", "failed", now).
		Order("id").Limit(50).Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		if row.Retry >= 8 {
			_ = s.db.WithContext(ctx).Table(quotaSyncTable).Where("id=?", row.ID).
				Updates(map[string]any{"status": "failed", "last_error": "重试次数超限，需人工处理"}).Error
			continue
		}
		var key Key
		if err := s.db.WithContext(ctx).Table(keyTable).Where("id=?", row.KeyID).Take(&key).Error; err != nil {
			_ = s.db.WithContext(ctx).Table(quotaSyncTable).Where("id=?", row.ID).
				Updates(map[string]any{"status": "failed", "last_error": "本地 Key 已不存在"}).Error
			continue
		}
		account, err := s.accountByUID(ctx, key.UID)
		if err != nil {
			continue
		}
		if err := s.ensureQuota(ctx, account, key); err != nil {
			next := now.Add(time.Duration(1<<uint(minInt(row.Retry+1, 7))) * time.Minute)
			_ = s.db.WithContext(ctx).Table(quotaSyncTable).Where("id=?", row.ID).Updates(map[string]any{
				"status": "failed", "retry": row.Retry + 1, "last_error": truncate(AsAPIError(err).Message, 480),
				"next_retry_at": next,
			}).Error
			continue
		}
		_ = s.db.WithContext(ctx).Table(quotaSyncTable).Where("id=?", row.ID).
			Updates(map[string]any{"status": "success", "last_error": "", "next_retry_at": nil}).Error
	}
	return nil
}

// ReconcileItem 对账差异项。
type ReconcileItem struct {
	UpstreamKeyID string `json:"upstreamKeyId,omitempty"`
	Name          string `json:"name,omitempty"`
	KeyID         int64  `json:"keyId,omitempty"`
	UID           int64  `json:"uid,omitempty"`
	Managed       bool   `json:"managed"`
}

// ReconcileResult 一次对账的完整结果。
type ReconcileResult struct {
	UpstreamTotal int             `json:"upstreamTotal"`
	LocalTotal    int             `json:"localTotal"`
	UpstreamOnly  []ReconcileItem `json:"upstreamOnly"`
	LocalOnly     []ReconcileItem `json:"localOnly"`
	Status        string          `json:"status"`
}

// RunReconcile 拉全量上游 Key 与本地比对：
//   - 上游有本地无：可能是有人用 AK 私自建 Key，必须告警；
//   - 本地有上游无：Key 已失效，需要客户重建。
func (s *Service) RunReconcile(ctx context.Context, adminID int64, operatorIP string) (ReconcileResult, error) {
	upstream, err := s.collectUpstreamKeys(ctx)
	if err != nil {
		return ReconcileResult{}, err
	}
	var local []Key
	if err := s.db.WithContext(ctx).Table(keyTable).Where("deleted=0").Find(&local).Error; err != nil {
		return ReconcileResult{}, err
	}
	result := compareReconcile(upstream, local)
	record, err := s.saveReconcile(ctx, result)
	if err != nil {
		return result, err
	}
	if adminID > 0 {
		_ = s.audit(ctx, adminID, "reconcile", "", result, operatorIP)
	}
	if len(result.UpstreamOnly) > 0 {
		_ = s.notify(ctx, "ai_reconcile_diff", 0, itoa64(record.ID), map[string]string{
			"upstreamOnly": itoa64(int64(len(result.UpstreamOnly))),
			"localOnly":    itoa64(int64(len(result.LocalOnly))),
		})
	}
	return result, nil
}

// collectUpstreamKeys 分页拉全量上游 Key（最多 2000 个，超出按 2000 处理并告警）。
func (s *Service) collectUpstreamKeys(ctx context.Context) (map[string]UpstreamKey, error) {
	provider, _, err := s.providerFor(ctx)
	if err != nil {
		return nil, err
	}
	upstream := map[string]UpstreamKey{}
	for page := 1; page <= 20; page++ {
		rows, total, listErr := provider.ListKeys(ctx, page, 100)
		if listErr != nil {
			return nil, mapProviderError(listErr, "上游 Key 列表拉取失败")
		}
		for _, row := range rows {
			upstream[row.ID] = row
		}
		if len(rows) == 0 || len(upstream) >= total {
			break
		}
	}
	return upstream, nil
}

// compareReconcile 双向比对，返回差异明细。
func compareReconcile(upstream map[string]UpstreamKey, local []Key) ReconcileResult {
	localIDs := map[string]bool{}
	result := ReconcileResult{UpstreamTotal: len(upstream), LocalTotal: len(local)}
	for _, key := range local {
		if key.UpstreamKeyID == "" {
			continue
		}
		localIDs[key.UpstreamKeyID] = true
		if _, ok := upstream[key.UpstreamKeyID]; !ok {
			result.LocalOnly = append(result.LocalOnly, ReconcileItem{
				KeyID: key.ID, UID: key.UID, UpstreamKeyID: key.UpstreamKeyID, Name: key.Name, Managed: true,
			})
		}
	}
	for id, row := range upstream {
		if localIDs[id] {
			continue
		}
		result.UpstreamOnly = append(result.UpstreamOnly, ReconcileItem{
			UpstreamKeyID: id, Name: row.Name, Managed: isManagedKeyName(row.Name),
		})
	}
	result.Status = "ok"
	if len(result.UpstreamOnly) > 0 || len(result.LocalOnly) > 0 {
		result.Status = "diff"
	}
	return result
}

// saveReconcile 落库对账记录，供管理端回看。
func (s *Service) saveReconcile(ctx context.Context, result ReconcileResult) (ReconcileRecord, error) {
	upstreamJSON, _ := json.Marshal(result.UpstreamOnly)
	localJSON, _ := json.Marshal(result.LocalOnly)
	record := ReconcileRecord{
		ID: snowflake.GenID(), RunAt: s.now(), UpstreamTotal: result.UpstreamTotal, LocalTotal: result.LocalTotal,
		UpstreamOnly: upstreamJSON, LocalOnly: localJSON, Status: result.Status,
	}
	err := s.db.WithContext(ctx).Table(reconcileTable).Create(map[string]any{
		"id": record.ID, "run_at": record.RunAt, "upstream_total": record.UpstreamTotal,
		"local_total": record.LocalTotal, "upstream_only": string(upstreamJSON),
		"local_only": string(localJSON), "status": record.Status,
	}).Error
	return record, err
}

func isManagedKeyName(name string) bool {
	return len(name) > 5 && name[:5] == "ddy-u"
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
