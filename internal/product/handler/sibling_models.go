package product

import (
	"net/http"
	"sort"
	"strconv"
	"strings"

	"ddyidc/internal/product/modelcategory"
	"ddyidc/pkg/db"

	"github.com/zeromicro/go-zero/rest/pathvar"
)

// === 可拆卸：订购页"机型"选项（仅 kkidc）BEGIN ===
// kkidc 的商品按"一个机型 + 一个规格"对接，机型（上游配置 203）在商品里是固定值，所以订购页
// 原本没有机型可选。这里按"同线路 + 同规格、不同机型"把兄弟商品找出来，前端用它们做机型下拉。
// 卸载：删除本文件、handler.go 里的路由注册、前端 ModelPicker 组件及其调用即可。
type siblingModel struct {
	ModelID      string  `json:"modelId"`
	ProductID    string  `json:"productId"`
	ProductName  string  `json:"productName"`
	CategoryName string  `json:"categoryName"`
	Description  string  `json:"description"`
	BadgeText    string  `json:"badgeText"`
	BadgeVariant string  `json:"badgeVariant"`
	Sort         int     `json:"sort"`
	Price        float64 `json:"price"`
	Current      bool    `json:"current"`
}

func (h *publicHandler) siblingModels(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(pathvar.Vars(r)["id"], 10, 64)
	if err != nil || id <= 0 || db.G == nil {
		writeJSON(w, http.StatusOK, map[string]any{"models": []siblingModel{}})
		return
	}
	ctx := r.Context()

	var base struct {
		SupplierID        string
		UpstreamProductID int64
		PackageKey        string
	}
	err = db.G.WithContext(ctx).Raw(
		"SELECT CAST(u.supplier_id AS CHAR) supplier_id, u.upstream_product_id, s.package_key "+
			"FROM product.upstream_products u JOIN product.product_specs s ON s.product_id=u.product_id "+
			"WHERE u.product_id=? ORDER BY s.id LIMIT 1", id).Scan(&base).Error
	if err != nil || base.PackageKey == "" {
		writeJSON(w, http.StatusOK, map[string]any{"models": []siblingModel{}})
		return
	}
	// 只对 kkidc 供应商启用，其他供应商保持原样。
	var supplierType string
	if e := db.G.WithContext(ctx).Raw("SELECT type FROM common.suppliers WHERE id=?", base.SupplierID).Scan(&supplierType).Error; e != nil || supplierType != "kkidc" {
		writeJSON(w, http.StatusOK, map[string]any{"models": []siblingModel{}})
		return
	}
	parts := strings.SplitN(base.PackageKey, ":", 2)
	if len(parts) != 2 {
		writeJSON(w, http.StatusOK, map[string]any{"models": []siblingModel{}})
		return
	}
	specSuffix := parts[1]
	currentModel := parts[0]

	type row struct {
		ProductID   int64
		ProductName string
		PackageKey  string
		Price       float64
	}
	var rows []row
	if e := db.G.WithContext(ctx).Raw(
		"SELECT s.product_id, p.name product_name, s.package_key, s.price "+
			"FROM product.product_specs s "+
			"JOIN product.upstream_products u ON u.product_id=s.product_id "+
			"JOIN product.products p ON p.id=s.product_id "+
			"WHERE u.supplier_id=? AND u.upstream_product_id=? AND s.package_key LIKE ? "+
			"AND p.status=1 AND p.hidden=0",
		base.SupplierID, base.UpstreamProductID, "%:"+specSuffix).Scan(&rows).Error; e != nil {
		writeJSON(w, http.StatusOK, map[string]any{"models": []siblingModel{}})
		return
	}

	supplierID, _ := strconv.ParseInt(base.SupplierID, 10, 64)
	categories := map[int64]modelcategory.Category{}
	if list, e := modelcategory.List(ctx, supplierID); e == nil {
		for _, item := range list {
			categories[item.CPUModelID] = item
		}
	}

	models := make([]siblingModel, 0, len(rows))
	seen := map[string]bool{}
	for _, item := range rows {
		parts := strings.SplitN(item.PackageKey, ":", 2)
		if len(parts) != 2 || parts[1] != specSuffix {
			continue
		}
		modelID := parts[0]
		if seen[modelID] {
			continue
		}
		seen[modelID] = true
		numeric, _ := strconv.ParseInt(modelID, 10, 64)
		category := categories[numeric]
		models = append(models, siblingModel{
			ModelID:      modelID,
			ProductID:    strconv.FormatInt(item.ProductID, 10),
			ProductName:  item.ProductName,
			CategoryName: category.Name,
			Description:  category.Description,
			BadgeText:    category.BadgeText,
			BadgeVariant: category.BadgeVariant,
			Sort:         category.Sort,
			Price:        item.Price,
			Current:      modelID == currentModel,
		})
	}
	sort.SliceStable(models, func(i, j int) bool {
		if models[i].Sort != models[j].Sort {
			return models[i].Sort < models[j].Sort
		}
		return models[i].ModelID < models[j].ModelID
	})
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}
