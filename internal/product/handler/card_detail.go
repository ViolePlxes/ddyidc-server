package product

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"ddyidc/internal/shared/snowflake"
	"ddyidc/pkg/auth"
	"ddyidc/pkg/clientip"
	"ddyidc/pkg/db"

	"github.com/zeromicro/go-zero/rest"
	"github.com/zeromicro/go-zero/rest/pathvar"
)

// === 可拆卸：商品分组「线路卡片详情」配置 BEGIN ===
// 维护 product.product_groups.card_tags（最多 3 条、逗号分隔），用于订购页线路卡片
// 的说明标签；空字符串表示未配置，前端回退到内置文案。
// 卸载：删除本文件、迁移 085_group_card_detail.sql 与 RegisterCardDetail 调用即可。
func RegisterCardDetail(server *rest.Server, manager *auth.Manager) {
	server.AddRoute(rest.Route{Method: http.MethodPut, Path: "/admin/v1/products/groups/:id/card-detail", Handler: func(w http.ResponseWriter, r *http.Request) {
		c, err := manager.ParseAccessTokenFor(r.Context(), auth.SessionAdmin, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		if err != nil || c == nil {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"message": "请先登录"})
			return
		}
		var count int64
		if e := db.G.WithContext(r.Context()).Raw("SELECT COUNT(*) FROM system.admins WHERE id=? AND status=1 AND is_super=1", c.UserID).Scan(&count).Error; e != nil || count == 0 {
			writeJSON(w, http.StatusForbidden, map[string]any{"message": "仅超级管理员可修改卡片详情"})
			return
		}
		id, e := strconv.ParseInt(pathvar.Vars(r)["id"], 10, 64)
		var in struct {
			Tags []string `json:"tags"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
		decoder.DisallowUnknownFields()
		if e != nil || id <= 0 || decoder.Decode(&in) != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"message": "参数无效"})
			return
		}
		if len(in.Tags) > 3 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"message": "最多 3 条标签"})
			return
		}
		cleaned := make([]string, 0, len(in.Tags))
		for _, tag := range in.Tags {
			text := strings.TrimSpace(strings.ReplaceAll(tag, ",", "，"))
			if text == "" {
				continue
			}
			if utf8.RuneCountInString(text) > 20 {
				writeJSON(w, http.StatusBadRequest, map[string]any{"message": "单条标签不超过 20 个字"})
				return
			}
			cleaned = append(cleaned, text)
		}
		value := strings.Join(cleaned, ",")
		if utf8.RuneCountInString(value) > 200 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"message": "标签总长度超出限制"})
			return
		}
		res := db.G.WithContext(r.Context()).Exec("UPDATE product.product_groups SET card_tags=?, updated_at=NOW(3) WHERE id=?", value, id)
		if res.Error != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"message": "保存失败"})
			return
		}
		_ = db.G.WithContext(r.Context()).Table("system.todo_audits").Create(map[string]any{
			"id": snowflake.GenID(), "request_id": "GROUP-CARD-DETAIL:" + strconv.FormatInt(id, 10),
			"kind": "products", "source": "group", "object_id": id, "action": "update_card_detail",
			"admin_id": c.UserID, "operator_ip": clientip.FromRequest(r),
			"notes": "卡片详情：" + value, "created_at": time.Now().UTC(),
		}).Error
		writeJSON(w, http.StatusOK, map[string]any{"id": strconv.FormatInt(id, 10), "cardTags": cleaned})
	}})
}
