package modelcategory

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
)

// ErrInvalidCategory reports a category the administrator form cannot store.
var ErrInvalidCategory = errors.New("机型分类内容无效")

// List returns the stored categories for one supplier ordered for display.
func List(ctx context.Context, supplierID int64) ([]Category, error) {
	if supplierID <= 0 || boundDB == nil {
		return nil, ErrInvalidCategory
	}
	var rows []Category
	err := boundDB.WithContext(ctx).Raw(
		"SELECT supplier_id,cpu_model_id,name,description,badge_text,badge_variant,sort FROM product.cpu_model_categories WHERE supplier_id=? ORDER BY sort,cpu_model_id",
		supplierID,
	).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// Save replaces the categories of one supplier. An empty name deletes that model's row, which is
// how the form removes a label without leaving a half-filled record behind.
func Save(ctx context.Context, supplierID int64, categories []Category) error {
	if supplierID <= 0 || boundDB == nil || len(categories) == 0 {
		return ErrInvalidCategory
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	return boundDB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, category := range categories {
			name := strings.TrimSpace(category.Name)
			if category.CPUModelID <= 0 {
				return ErrInvalidCategory
			}
			if name == "" {
				if err := tx.Exec("DELETE FROM product.cpu_model_categories WHERE supplier_id=? AND cpu_model_id=?", supplierID, category.CPUModelID).Error; err != nil {
					return err
				}
				continue
			}
			if len([]rune(name)) > 16 || len([]rune(category.Description)) > 128 || len([]rune(category.BadgeText)) > 16 || len([]rune(category.BadgeVariant)) > 16 {
				return ErrInvalidCategory
			}
			if err := tx.Exec(
				"INSERT INTO product.cpu_model_categories(supplier_id,cpu_model_id,name,description,badge_text,badge_variant,sort,status,updated_at) "+
					"VALUES(?,?,?,?,?,?,?,1,?) ON DUPLICATE KEY UPDATE name=VALUES(name),description=VALUES(description),"+
					"badge_text=VALUES(badge_text),badge_variant=VALUES(badge_variant),sort=VALUES(sort),status=1,updated_at=VALUES(updated_at)",
				supplierID, category.CPUModelID, name, strings.TrimSpace(category.Description),
				strings.TrimSpace(category.BadgeText), strings.TrimSpace(category.BadgeVariant), category.Sort, now,
			).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// PurgeSupplier removes every category of one supplier. It runs when the supplier module is
// deleted, so uninstalling kkidc leaves nothing behind.
func PurgeSupplier(ctx context.Context, supplierID int64) error {
	if boundDB == nil || supplierID <= 0 {
		return nil
	}
	return boundDB.WithContext(ctx).Exec("DELETE FROM product.cpu_model_categories WHERE supplier_id=?", supplierID).Error
}
