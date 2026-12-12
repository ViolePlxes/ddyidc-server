package modelcategory

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	upstreamstore "ddyidc/internal/upstream/service"
	"ddyidc/pkg/auth"
	"ddyidc/pkg/clientip"

	"github.com/zeromicro/go-zero/rest"
	"github.com/zeromicro/go-zero/rest/pathvar"
	"gorm.io/gorm"
)

func writeEnvelope(w http.ResponseWriter, status int, data any, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	payload := map[string]any{"code": status}
	if message != "" {
		payload["message"] = message
	} else {
		payload["data"] = data
		payload["message"] = ""
	}
	body, _ := json.Marshal(payload)
	_, _ = w.Write(body)
}

func superAdmin(ctx context.Context, db *gorm.DB, id int64) bool {
	if db == nil || id <= 0 {
		return false
	}
	var count int64
	return db.WithContext(ctx).Raw("SELECT COUNT(*) FROM system.admins WHERE id=? AND status=1 AND is_super=1", id).Scan(&count).Error == nil && count > 0
}

// RegisterAdmin exposes the 机型分类 editor. It is a separate registrar so the whole module can be
// dropped by deleting this package and its two call sites (handler decoration + supplier purge).
func RegisterAdmin(server *rest.Server, db *gorm.DB, manager *auth.Manager) {
	authorize := func(w http.ResponseWriter, r *http.Request) (int64, bool) {
		c, err := manager.ParseAccessTokenFor(r.Context(), auth.SessionAdmin, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if err != nil || c == nil {
			writeEnvelope(w, 401, nil, "请先登录")
			return 0, false
		}
		if !superAdmin(r.Context(), db, c.UserID) {
			writeEnvelope(w, 403, nil, "仅超级管理员可维护机型分类")
			return 0, false
		}
		return c.UserID, true
	}

	server.AddRoute(rest.Route{Method: http.MethodGet, Path: "/admin/v1/suppliers/:id/model-categories", Handler: func(w http.ResponseWriter, r *http.Request) {
		admin, ok := authorize(w, r)
		if !ok {
			return
		}
		supplierID, err := strconv.ParseInt(pathvar.Vars(r)["id"], 10, 64)
		if err != nil || supplierID <= 0 {
			writeEnvelope(w, 400, nil, "供应商参数无效")
			return
		}
		// 缺少表授权（1142）时降级为"暂无已保存分类 + 关键字默认值"，页面仍可展示机型。
		items, listErr := List(r.Context(), supplierID)
		if listErr != nil {
			log.Printf("MODEL-CATEGORY list supplier %d: %v", supplierID, listErr)
			items = []Category{}
		}
		// models are the 机型 this supplier actually sells right now, read from the first mapped
		// product's order page. Best effort: an upstream hiccup must not break the editor.
		// groupId 让编辑器只看当前分组在售的机型（同一供应商不同分组机型不同）。
		groupID, _ := strconv.ParseInt(r.URL.Query().Get("groupId"), 10, 64)
		models := discoverModels(r.Context(), db, strconv.FormatInt(supplierID, 10), groupID)
		writeEnvelope(w, 200, map[string]any{"items": items, "models": models, "admin": strconv.FormatInt(admin, 10)}, "")
	}})

	server.AddRoute(rest.Route{Method: http.MethodPut, Path: "/admin/v1/suppliers/:id/model-categories", Handler: func(w http.ResponseWriter, r *http.Request) {
		admin, ok := authorize(w, r)
		if !ok {
			return
		}
		supplierID, err := strconv.ParseInt(pathvar.Vars(r)["id"], 10, 64)
		var in struct {
			Items []Category `json:"items"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		decoder.DisallowUnknownFields()
		if err != nil || supplierID <= 0 || decoder.Decode(&in) != nil || len(in.Items) == 0 || len(in.Items) > 200 {
			writeEnvelope(w, 400, nil, "机型分类内容无效")
			return
		}
		if err := Save(r.Context(), supplierID, in.Items); err != nil {
			if err == ErrInvalidCategory {
				writeEnvelope(w, 400, nil, err.Error())
				return
			}
			log.Printf("MODEL-CATEGORY save supplier %d: %v", supplierID, err)
			writeEnvelope(w, 503, nil, "机型分类保存失败，请检查数据库授权后重试")
			return
		}
		audit := map[string]any{
			"id":          time.Now().UnixNano(),
			"request_id":  "MODEL-CATEGORY:" + strconv.FormatInt(supplierID, 10) + ":" + strconv.Itoa(len(in.Items)),
			"kind":        "products",
			"source":      "supplier",
			"object_id":   supplierID,
			"action":      "save_model_categories",
			"admin_id":    admin,
			"operator_ip": clientip.FromRequest(r),
			"notes":       "保存机型分类 " + strconv.Itoa(len(in.Items)) + " 条",
			"created_at":  time.Now().UTC(),
		}
		_ = db.WithContext(r.Context()).Table("system.todo_audits").Create(audit).Error
		items, _ := List(r.Context(), supplierID)
		writeEnvelope(w, 200, map[string]any{"items": items}, "")
	}})
}

// discoverModels reads the supplier's current 机型 list from the first mapped product.
// 可拆卸：随本模块删除。
// discoverModels 返回该供应商当前在售的机型清单。
// 先按已落库的规格快照聚合（upstream_config 里的 "203" 就是机型选项 id），
// 这样能拿到该供应商所有分组/所有商品的机型，而不是某一个商品的机型下拉。
// 快照为空时再退回「读第一个商品的订单页」的老办法。
func discoverModels(ctx context.Context, db *gorm.DB, supplierKey string, groupID int64) []map[string]any {
	out := []map[string]any{}
	if db == nil {
		return out
	}
	var rows []struct {
		CPUModelID int64  `gorm:"column:cpu_model_id"`
		Name       string `gorm:"column:name"`
	}
	scope := ""
	args := []any{supplierKey}
	if groupID > 0 {
		scope = " AND (p.group_id = ? OR p.group_id IN (SELECT child.id FROM product.product_groups child WHERE child.parent_id = ?))"
		args = append(args, groupID, groupID)
	}
	if err := db.WithContext(ctx).Raw(`
		SELECT CAST(JSON_UNQUOTE(JSON_EXTRACT(s.upstream_config, '$."203"')) AS UNSIGNED) AS cpu_model_id,
		       MAX(NULLIF(s.processor_model, '')) AS name
		FROM product.product_specs s
		JOIN product.products p ON p.id = s.product_id
		JOIN product.upstream_products up ON up.product_id = p.id
		WHERE up.supplier_id = ? AND COALESCE(s.upstream_config, '') <> ''`+scope+`
		GROUP BY cpu_model_id
		HAVING cpu_model_id > 0
		ORDER BY cpu_model_id`, args...).Scan(&rows).Error; err == nil {
		for _, row := range rows {
			name := strings.TrimSpace(row.Name)
			if name == "" {
				name = "机型 " + strconv.FormatInt(row.CPUModelID, 10)
			}
			out = append(out, map[string]any{"cpuModelId": row.CPUModelID, "name": name})
		}
	}
	if len(out) > 0 {
		return out
	}
	if upstreamstore.Default == nil {
		return out
	}
	var mapping struct{ UpstreamProductID int64 }
	if err := db.WithContext(ctx).Raw(
		"SELECT upstream_product_id FROM product.upstream_products WHERE supplier_id=? ORDER BY product_id LIMIT 1",
		supplierKey,
	).Scan(&mapping).Error; err != nil || mapping.UpstreamProductID <= 0 {
		return out
	}
	page, err := upstreamstore.Default.GetOrderPage(supplierKey, int(mapping.UpstreamProductID))
	if err != nil || page == nil {
		return out
	}
	for _, option := range page.ConfigOptions {
		if option.Field != modelField {
			continue
		}
		for _, value := range option.Options {
			out = append(out, map[string]any{"cpuModelId": value.ID, "name": value.Name})
		}
		break
	}
	return out
}
