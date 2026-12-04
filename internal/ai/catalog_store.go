package ai

import (
	"context"
	"encoding/json"
	"strings"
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
	Context     string `json:"contextWindow,omitempty"`
	MaxOutput   string `json:"maxOutput,omitempty"`
	MetaSource  string `json:"metaSource,omitempty"`
	MetaUpdated string `json:"metaUpdatedAt,omitempty"`
}

type storedCatalog struct {
	SyncedAt time.Time     `json:"syncedAt"`
	Models   []storedModel `json:"models"`
}

// SyncModelCatalog 从网宿拉取一次模型目录并落到 system.system_configs。
// 官方规格按种子补齐；管理端手动值优先，不会被同步覆盖。
func (s *Service) SyncModelCatalog(ctx context.Context) (int, time.Time, error) {
	provider, _, err := s.providerFor(ctx)
	if err != nil {
		return 0, time.Time{}, err
	}
	options, err := provider.Models(ctx)
	if err != nil {
		return 0, time.Time{}, mapProviderError(err, "上游模型列表读取失败")
	}
	existing, _ := s.loadStoredCatalog(ctx)
	manual := map[string]storedModel{}
	for _, model := range existing.Models {
		if model.MetaSource == "manual" {
			manual[model.ModelID] = model
		}
	}
	now := s.now()
	models := make([]storedModel, 0, len(options))
	for _, option := range options {
		item := storedModel{
			ModelID: option.ModelID, Name: option.Name,
			Application: option.Application, Trial: option.Trial,
		}
		if seed, ok := officialModelMeta[option.ModelID]; ok {
			item.Context = seed.Context
			item.MaxOutput = seed.Output
			item.MetaSource = "official"
			item.MetaUpdated = now.Format("2006-01-02")
		}
		if kept, ok := manual[option.ModelID]; ok {
			item.Context = kept.Context
			item.MaxOutput = kept.MaxOutput
			item.MetaSource = "manual"
			item.MetaUpdated = kept.MetaUpdated
		}
		models = append(models, item)
	}
	stored := storedCatalog{SyncedAt: now, Models: models}
	if err := s.saveStoredCatalog(ctx, stored); err != nil {
		return 0, time.Time{}, err
	}
	return len(models), now, nil
}

// UpdateModelMeta 由管理端覆盖单个模型的上下文/最大输出，标记为手动值。
func (s *Service) UpdateModelMeta(ctx context.Context, modelID, contextWindow, maxOutput string) error {
	stored, err := s.loadStoredCatalog(ctx)
	if err != nil {
		return err
	}
	found := false
	for index := range stored.Models {
		if stored.Models[index].ModelID != modelID {
			continue
		}
		stored.Models[index].Context = strings.TrimSpace(contextWindow)
		stored.Models[index].MaxOutput = strings.TrimSpace(maxOutput)
		stored.Models[index].MetaSource = "manual"
		stored.Models[index].MetaUpdated = s.now().Format("2006-01-02")
		found = true
		break
	}
	if !found {
		return newError(404, ErrNotFoundCode, "模型不存在，请先同步模型目录")
	}
	return s.saveStoredCatalog(ctx, stored)
}

func (s *Service) saveStoredCatalog(ctx context.Context, stored storedCatalog) error {
	payload, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	return s.db.WithContext(ctx).Exec(
		"INSERT INTO system.system_configs (id,`key`,value,description) VALUES (?,?,?,?) "+
			"ON DUPLICATE KEY UPDATE value=VALUES(value), description=VALUES(description)",
		snowflake.GenID(), catalogConfigKey, string(payload), catalogConfigDesc,
	).Error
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
