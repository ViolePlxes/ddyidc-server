package ai

import (
	"context"
	"encoding/json"
	"time"

	"ddyidc/internal/shared/snowflake"
)

const (
	catalogConfigKey  = "ai.model_catalog"
	catalogConfigDesc = "AI 模型目录缓存（网宿 OpenAPI）"
)

type storedModel struct {
	ModelID     string `json:"modelId"`
	Name        string `json:"name"`
	Application string `json:"application"`
	Trial       bool   `json:"trial"`
}

type storedCatalog struct {
	SyncedAt time.Time     `json:"syncedAt"`
	Models   []storedModel `json:"models"`
}

// SyncModelCatalog 从网宿拉取一次模型目录并落到 system.system_configs。
func (s *Service) SyncModelCatalog(ctx context.Context) (int, time.Time, error) {
	provider, _, err := s.providerFor(ctx)
	if err != nil {
		return 0, time.Time{}, err
	}
	options, err := provider.Models(ctx)
	if err != nil {
		return 0, time.Time{}, mapProviderError(err, "上游模型列表读取失败")
	}
	models := make([]storedModel, 0, len(options))
	for _, option := range options {
		models = append(models, storedModel{
			ModelID: option.ModelID, Name: option.Name,
			Application: option.Application, Trial: option.Trial,
		})
	}
	payload, err := json.Marshal(storedCatalog{SyncedAt: s.now(), Models: models})
	if err != nil {
		return 0, time.Time{}, err
	}
	if err := s.db.WithContext(ctx).Exec(
		"INSERT INTO system.system_configs (id,`key`,value,description) VALUES (?,?,?,?) "+
			"ON DUPLICATE KEY UPDATE value=VALUES(value), description=VALUES(description)",
		snowflake.GenID(), catalogConfigKey, string(payload), catalogConfigDesc,
	).Error; err != nil {
		return 0, time.Time{}, err
	}
	return len(models), s.now(), nil
}

// RunCatalogSync 是定时任务入口。
func (s *Service) RunCatalogSync(ctx context.Context) error {
	_, _, err := s.SyncModelCatalog(ctx)
	return err
}

func (s *Service) loadStoredCatalog(ctx context.Context) (storedCatalog, error) {
	var row struct {
		Value string
	}
	if err := s.db.WithContext(ctx).Table("system.system_configs").
		Select("value AS value").Where("`key` = ?", catalogConfigKey).
		Limit(1).Scan(&row).Error; err != nil {
		return storedCatalog{}, err
	}
	if row.Value == "" {
		return storedCatalog{}, nil
	}
	var stored storedCatalog
	if err := json.Unmarshal([]byte(row.Value), &stored); err != nil {
		return storedCatalog{}, nil
	}
	return stored, nil
}

// CatalogSyncedAt 返回本地缓存时间，供管理端展示。
func (s *Service) CatalogSyncedAt(ctx context.Context) (time.Time, int, error) {
	stored, err := s.loadStoredCatalog(ctx)
	if err != nil {
		return time.Time{}, 0, err
	}
	return stored.SyncedAt, len(stored.Models), nil
}
