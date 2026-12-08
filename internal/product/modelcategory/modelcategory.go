// Package modelcategory is a removable display layer: it labels the kkidc "机型" options with a
// local category (name, one-line description, badge) so the order page can group them the way the
// supplier's own console does. The supplier API publishes no such field (verified against
// /api/v1/config/plan_list and /api/v1/region/inventory), so this is configuration, not data.
//
// 可拆卸：本包只被 internal/product/handler/handler.go 的一处调用引用；设置
// DDYIDC_CPU_MODEL_CATEGORY=off 立即失效，删除本包与该调用、删除迁移 080 即完全回到旧行为。
package modelcategory

import (
	"context"
	"os"
	"sort"
	"strings"
	"time"

	"ddyidc/internal/upstream/provider/contracts"

	"gorm.io/gorm"
)

// FeatureEnv switches the whole module off without a release.
const FeatureEnv = "DDYIDC_CPU_MODEL_CATEGORY"

// modelField is the only option this layer touches; every other provider uses cpu/memory/image.
const modelField = "cpu_model"

// Category is one local label for a supplier cpu model.
type Category struct {
	SupplierID   int64  `json:"supplierId"`
	CPUModelID   int64  `json:"cpuModelId"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	BadgeText    string `json:"badgeText"`
	BadgeVariant string `json:"badgeVariant"`
	Sort         int    `json:"sort"`
}

// Enabled reports whether the display layer is switched on.
func Enabled() bool {
	return !strings.EqualFold(strings.TrimSpace(os.Getenv(FeatureEnv)), "off")
}

// defaultCategories maps a supplier model name to a local category. Anything unmatched falls back
// to 标准型 so a new model never renders without a label.
func defaultCategories(modelNames map[int64]string) map[int64]Category {
	out := make(map[int64]Category, len(modelNames))
	for id, name := range modelNames {
		lower := strings.ToLower(name)
		switch {
		case strings.Contains(lower, "platinum"):
			out[id] = Category{CPUModelID: id, Name: "企业型", Description: "新一代 Intel® 铂金系列，性能均衡稳定", BadgeText: "hot", BadgeVariant: "error", Sort: 10}
		case strings.Contains(lower, "gold"):
			out[id] = Category{CPUModelID: id, Name: "轻量性价比型", Description: "上一代金牌 Gold 系列，极致性价比", BadgeText: "hot", BadgeVariant: "error", Sort: 20}
		default:
			out[id] = Category{CPUModelID: id, Name: "标准型", Description: "", BadgeText: "", BadgeVariant: "", Sort: 50}
		}
	}
	return out
}

// boundDB is the single handle the handler layer hands to this display module. Keeping it here
// means the shared product handler does not have to grow a database field for a removable feature.
var boundDB *gorm.DB

// Bind wires the platform database once at startup.
func Bind(db *gorm.DB) { boundDB = db }

// Load reads the configured categories for one supplier, falling back to the keyword defaults and
// persisting them once so an administrator can edit them later.
func Load(ctx context.Context, supplierID int64, modelNames map[int64]string) map[int64]Category {
	db := boundDB
	if !Enabled() || supplierID <= 0 {
		return nil
	}
	categories := defaultCategories(modelNames)
	if db == nil {
		return categories
	}
	var rows []Category
	if err := db.WithContext(ctx).Raw(
		"SELECT cpu_model_id,name,description,badge_text,badge_variant,sort FROM product.cpu_model_categories WHERE supplier_id=? AND status=1",
		supplierID,
	).Scan(&rows).Error; err != nil {
		// A missing table must never break the order page: fall back to the defaults.
		return categories
	}
	for _, item := range rows {
		categories[item.CPUModelID] = Category{
			SupplierID: supplierID, CPUModelID: item.CPUModelID, Name: item.Name,
			Description: item.Description, BadgeText: item.BadgeText,
			BadgeVariant: item.BadgeVariant, Sort: item.Sort,
		}
	}
	seedDefaults(ctx, db, supplierID, categories, rows)
	return categories
}

// seedDefaults inserts the keyword defaults that are not configured yet. It is best effort: the
// page must render even when the write fails.
func seedDefaults(ctx context.Context, db *gorm.DB, supplierID int64, categories map[int64]Category, existing []Category) {
	known := make(map[int64]bool, len(existing))
	for _, item := range existing {
		known[item.CPUModelID] = true
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	for id, category := range categories {
		if known[id] {
			continue
		}
		_ = db.WithContext(ctx).Exec(
			"INSERT IGNORE INTO product.cpu_model_categories(supplier_id,cpu_model_id,name,description,badge_text,badge_variant,sort,status,updated_at) VALUES(?,?,?,?,?,?,?,1,?)",
			supplierID, id, category.Name, category.Description, category.BadgeText, category.BadgeVariant, category.Sort, now,
		).Error
	}
}

// Apply labels the 机型 picker. It is a no-op for every other option and for any provider without
// a cpu_model field, which is why it can sit in the shared detail path.
func Apply(options []contracts.ConfigOption, categories map[int64]Category) []contracts.ConfigOption {
	if len(options) == 0 || len(categories) == 0 {
		return options
	}
	for index := range options {
		if options[index].Field != modelField {
			continue
		}
		for valueIndex := range options[index].Options {
			id := int64(options[index].Options[valueIndex].ID)
			category, ok := categories[id]
			if !ok {
				continue
			}
			options[index].Options[valueIndex].GroupName = category.Name
			options[index].Options[valueIndex].GroupDescription = category.Description
			options[index].Options[valueIndex].BadgeText = category.BadgeText
			options[index].Options[valueIndex].BadgeVariant = category.BadgeVariant
			options[index].Options[valueIndex].GroupSort = category.Sort
		}
		sort.SliceStable(options[index].Options, func(a, b int) bool {
			left, right := options[index].Options[a], options[index].Options[b]
			if left.GroupSort != right.GroupSort {
				return left.GroupSort < right.GroupSort
			}
			return left.ID < right.ID
		})
	}
	return options
}

// ModelNames collects the model id → name pairs of the 机型 option, which is what the defaults key
// on. It returns nil when the option is absent.
func ModelNames(options []contracts.ConfigOption) map[int64]string {
	for _, option := range options {
		if option.Field != modelField {
			continue
		}
		names := make(map[int64]string, len(option.Options))
		for _, value := range option.Options {
			names[int64(value.ID)] = value.Name
		}
		return names
	}
	return nil
}
