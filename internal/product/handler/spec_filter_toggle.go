package product

import (
	"encoding/json"
	"time"

	"ddyidc/internal/shared/snowflake"
	"net/http"
	"strconv"
	"strings"

	"ddyidc/pkg/auth"
	"ddyidc/pkg/clientip"
	"ddyidc/pkg/db"

	"github.com/zeromicro/go-zero/rest"
	"github.com/zeromicro/go-zero/rest/pathvar"
)

// === 可拆卸：商品分组「展示规格筛选」开关 BEGIN ===
// 只维护 product.product_groups.show_spec_filter 一列，默认 0（关闭）。订购页据此决定是否渲染
// 机型卡片与规格筛选。卸载：删除本文件、RegisterSpecFilterToggle 调用与前端开关即可。
func RegisterSpecFilterToggle(server *rest.Server, manager *auth.Manager) {
	server.AddRoute(rest.Route{Method: http.MethodPut, Path: "/admin/v1/products/groups/:id/spec-filter", Handler: func(w http.ResponseWriter, r *http.Request) {
		c, err := manager.ParseAccessTokenFor(r.Context(), auth.SessionAdmin, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if err != nil || c == nil {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"message": "请先登录"})
			return
		}
		var count int64
		if e := db.G.WithContext(r.Context()).Raw("SELECT COUNT(*) FROM system.admins WHERE id=? AND status=1 AND is_super=1", c.UserID).Scan(&count).Error; e != nil || count == 0 {
			writeJSON(w, http.StatusForbidden, map[string]any{"message": "仅超级管理员可修改分组展示开关"})
			return
		}
		id, e := strconv.ParseInt(pathvar.Vars(r)["id"], 10, 64)
		var in struct {
			Enabled bool `json:"enabled"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if e != nil || id <= 0 || decoder.Decode(&in) != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"message": "参数无效"})
			return
		}
		value := 0
		if in.Enabled {
			value = 1
		}
		res := db.G.WithContext(r.Context()).Exec("UPDATE product.product_groups SET show_spec_filter=?, updated_at=NOW(3) WHERE id=?", value, id)
		if res.Error != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"message": "保存失败"})
			return
		}
		_ = db.G.WithContext(r.Context()).Table("system.todo_audits").Create(map[string]any{
			"id": snowflake.GenID(), "request_id": "GROUP-SPEC-FILTER:" + strconv.FormatInt(id, 10),
			"kind": "products", "source": "group", "object_id": id, "action": "toggle_spec_filter",
			"admin_id": c.UserID, "operator_ip": clientip.FromRequest(r),
			"notes": "展示规格筛选=" + strconv.Itoa(value), "created_at": time.Now().UTC(),
		}).Error
		writeJSON(w, http.StatusOK, map[string]any{"id": strconv.FormatInt(id, 10), "showSpecFilter": value})
	}})
}

// === 可拆卸：商品分组「展示规格筛选」开关 END ===

// specFieldKeys is the ordering-page column set an administrator may switch off per group.
var specFieldKeys = []string{"name", "vcpu", "memory", "processor", "frequency", "defense", "upstream", "downstream", "stock", "system", "price"}

// specFields stores which of those columns the group shows; an empty value shows all of them.
func RegisterSpecFieldsToggle(server *rest.Server, manager *auth.Manager) {
	server.AddRoute(rest.Route{Method: http.MethodPut, Path: "/admin/v1/products/groups/:id/spec-fields", Handler: func(w http.ResponseWriter, r *http.Request) {
		c, err := manager.ParseAccessTokenFor(r.Context(), auth.SessionAdmin, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if err != nil || c == nil {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"message": "请先登录"})
			return
		}
		var count int64
		if e := db.G.WithContext(r.Context()).Raw("SELECT COUNT(*) FROM system.admins WHERE id=? AND status=1 AND is_super=1", c.UserID).Scan(&count).Error; e != nil || count == 0 {
			writeJSON(w, http.StatusForbidden, map[string]any{"message": "仅超级管理员可修改分组字段显隐"})
			return
		}
		id, e := strconv.ParseInt(pathvar.Vars(r)["id"], 10, 64)
		var in struct {
			Fields []string `json:"fields"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
		decoder.DisallowUnknownFields()
		if e != nil || id <= 0 || decoder.Decode(&in) != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"message": "参数无效"})
			return
		}
		allowed := map[string]bool{}
		for _, key := range specFieldKeys {
			allowed[key] = true
		}
		picked := make([]string, 0, len(in.Fields))
		seen := map[string]bool{}
		for _, key := range in.Fields {
			key = strings.TrimSpace(key)
			if key == "" || !allowed[key] || seen[key] {
				continue
			}
			seen[key] = true
			picked = append(picked, key)
		}
		// An empty selection means "show every column", so an all-off choice cannot hide the table.
		value := strings.Join(picked, ",")
		if len(picked) == 0 {
			value = ""
		}
		if res := db.G.WithContext(r.Context()).Exec("UPDATE product.product_groups SET spec_fields=?, updated_at=NOW(3) WHERE id=?", value, id); res.Error != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"message": "保存失败"})
			return
		}
		_ = db.G.WithContext(r.Context()).Table("system.todo_audits").Create(map[string]any{
			"id": snowflake.GenID(), "request_id": "GROUP-SPEC-FIELDS:" + strconv.FormatInt(id, 10),
			"kind": "products", "source": "group", "object_id": id, "action": "set_spec_fields",
			"admin_id": c.UserID, "operator_ip": clientip.FromRequest(r),
			"notes": "字段显隐=" + value, "created_at": time.Now().UTC(),
		}).Error
		writeJSON(w, http.StatusOK, map[string]any{"id": strconv.FormatInt(id, 10), "specFields": value})
	}})
}

// === 可拆卸：商品分组「显示机型卡片」开关 BEGIN ===
// 只维护 product.product_groups.show_model_cards，默认 0（关闭）。
// 与「展示规格筛选（CPU/内存）」互相独立：机型卡片可以单独开或关。
func RegisterModelCardsToggle(server *rest.Server, manager *auth.Manager) {
	server.AddRoute(rest.Route{Method: http.MethodPut, Path: "/admin/v1/products/groups/:id/model-cards", Handler: func(w http.ResponseWriter, r *http.Request) {
		c, err := manager.ParseAccessTokenFor(r.Context(), auth.SessionAdmin, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if err != nil || c == nil {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"message": "请先登录"})
			return
		}
		var count int64
		if e := db.G.WithContext(r.Context()).Raw("SELECT COUNT(*) FROM system.admins WHERE id=? AND status=1 AND is_super=1", c.UserID).Scan(&count).Error; e != nil || count == 0 {
			writeJSON(w, http.StatusForbidden, map[string]any{"message": "仅超级管理员可修改机型开关"})
			return
		}
		id, e := strconv.ParseInt(pathvar.Vars(r)["id"], 10, 64)
		var in struct {
			Enabled bool `json:"enabled"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if e != nil || id <= 0 || decoder.Decode(&in) != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"message": "参数无效"})
			return
		}
		value := 0
		if in.Enabled {
			value = 1
		}
		res := db.G.WithContext(r.Context()).Exec("UPDATE product.product_groups SET show_model_cards=?, updated_at=NOW(3) WHERE id=?", value, id)
		if res.Error != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"message": "保存失败"})
			return
		}
		_ = db.G.WithContext(r.Context()).Table("system.todo_audits").Create(map[string]any{
			"id": snowflake.GenID(), "request_id": "GROUP-MODEL-CARDS:" + strconv.FormatInt(id, 10),
			"kind": "products", "source": "group", "object_id": id, "action": "toggle_model_cards",
			"admin_id": c.UserID, "operator_ip": clientip.FromRequest(r),
			"notes": "显示机型卡片 " + strconv.Itoa(value), "created_at": time.Now().UTC(),
		}).Error
		writeJSON(w, http.StatusOK, map[string]any{"id": strconv.FormatInt(id, 10), "showModelCards": value})
	}})
}

// === 可拆卸：商品分组「显示机型卡片」开关 END ===
