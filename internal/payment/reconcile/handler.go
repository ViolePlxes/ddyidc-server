package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"ddyidc/pkg/auth"
	"ddyidc/pkg/clientip"

	"github.com/zeromicro/go-zero/rest"
	"github.com/zeromicro/go-zero/rest/pathvar"
	"gorm.io/gorm"
)

// maxStatementLines bounds one imported statement: a day of channel trades never approaches it,
// and the cap keeps a malformed upload from holding a transaction open.
const maxStatementLines = 5000

func replyJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	payload, _ := json.Marshal(map[string]any{"code": status, "data": data, "message": ""})
	_, _ = w.Write(payload)
}

func replyError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	payload, _ := json.Marshal(map[string]any{"code": status, "message": message})
	_, _ = w.Write(payload)
}

func isSuperAdmin(ctx context.Context, db *gorm.DB, adminID int64) bool {
	if db == nil || adminID <= 0 {
		return false
	}
	var count int64
	err := db.WithContext(ctx).Raw("SELECT COUNT(*) FROM admin.admins WHERE id=? AND is_super=1", adminID).Scan(&count).Error
	return err == nil && count > 0
}

func adminOf(manager *auth.Manager, w http.ResponseWriter, r *http.Request) (int64, bool) {
	c, e := manager.ParseAccessTokenFor(r.Context(), auth.SessionAdmin, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	if e != nil || c == nil {
		replyError(w, 401, "请先登录")
		return 0, false
	}
	return c.UserID, true
}

// Register exposes the reconciliation queue to the admin console. Every route is super-admin only:
// the pool moves money metadata, so an ordinary operator must not close a difference.
func Register(server *rest.Server, db *gorm.DB, manager *auth.Manager) {
	server.AddRoute(rest.Route{Method: http.MethodGet, Path: "/admin/v1/finance/reconcile/exceptions", Handler: func(w http.ResponseWriter, r *http.Request) {
		admin, ok := adminOf(manager, w, r)
		if !ok {
			return
		}
		if !isSuperAdmin(r.Context(), db, admin) {
			replyError(w, 403, "仅超级管理员可核对对账差错")
			return
		}
		runID := strings.TrimSpace(r.URL.Query().Get("runId"))
		status := strings.TrimSpace(r.URL.Query().Get("status"))
		if status == "" {
			status = "open"
		}
		if status != "open" && status != "resolved" {
			replyError(w, 400, "状态参数无效")
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page <= 0 {
			page = 1
		}
		pageSize, _ := strconv.Atoi(r.URL.Query().Get("pageSize"))
		if pageSize <= 0 || pageSize > 200 {
			pageSize = 50
		}
		type row struct {
			ID             string    `json:"id"`
			RunID          string    `json:"runId"`
			Channel        string    `json:"channel"`
			Kind           string    `json:"kind"`
			OutTradeNo     string    `json:"outTradeNo"`
			ChannelTradeNo string    `json:"channelTradeNo"`
			LocalAmount    int64     `json:"localAmount"`
			ChannelAmount  int64     `json:"channelAmount"`
			LocalStatus    string    `json:"localStatus"`
			ChannelStatus  string    `json:"channelStatus"`
			Status         string    `json:"status"`
			Note           string    `json:"note"`
			CreatedAt      time.Time `json:"createdAt"`
		}
		where := "status=?"
		args := []any{status}
		if runID != "" {
			where += " AND run_id=?"
			args = append(args, runID)
		}
		var total int64
		if e := db.WithContext(r.Context()).Raw("SELECT COUNT(*) FROM payment.reconcile_exceptions WHERE "+where, args...).Scan(&total).Error; e != nil {
			replyError(w, 503, "对账差错查询暂不可用")
			return
		}
		var rows []row
		offset := (page - 1) * pageSize
		if e := db.WithContext(r.Context()).Raw(
			"SELECT CAST(id AS CHAR) id,run_id,channel,kind,out_trade_no,COALESCE(channel_trade_no,'') channel_trade_no,"+
				"local_amount,channel_amount,local_status,channel_status,status,note,created_at "+
				"FROM payment.reconcile_exceptions WHERE "+where+" ORDER BY created_at DESC,id DESC LIMIT ? OFFSET ?",
			append(args, pageSize, offset)...,
		).Scan(&rows).Error; e != nil {
			replyError(w, 503, "对账差错查询暂不可用")
			return
		}
		replyJSON(w, 200, map[string]any{"items": rows, "total": total, "page": page, "pageSize": pageSize})
	}})

	server.AddRoute(rest.Route{Method: http.MethodPost, Path: "/admin/v1/finance/reconcile/exceptions/:id/resolve", Handler: func(w http.ResponseWriter, r *http.Request) {
		admin, ok := adminOf(manager, w, r)
		if !ok {
			return
		}
		if !isSuperAdmin(r.Context(), db, admin) {
			replyError(w, 403, "仅超级管理员可核对对账差错")
			return
		}
		id, e := strconv.ParseInt(pathvar.Vars(r)["id"], 10, 64)
		var in struct {
			Note string `json:"note"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if e != nil || id <= 0 || decoder.Decode(&in) != nil || strings.TrimSpace(in.Note) == "" {
			replyError(w, 400, "处理说明无效")
			return
		}
		at := time.Now().UTC()
		changed, err := Resolve(r.Context(), db, id, admin, strings.TrimSpace(in.Note), at)
		if err != nil {
			replyError(w, 503, "对账差错处理暂不可用")
			return
		}
		if !changed {
			replyError(w, 409, "该差错已被处理或不存在")
			return
		}
		audit := map[string]any{
			"id":          time.Now().UnixNano(),
			"request_id":  "RECONCILE:" + strconv.FormatInt(id, 10) + ":" + at.Format("20060102150405"),
			"kind":        "reconcile",
			"source":      "payment",
			"object_id":   id,
			"action":      "resolve_exception",
			"admin_id":    admin,
			"operator_ip": clientip.FromRequest(r),
			"notes":       strings.TrimSpace(in.Note),
			"created_at":  at,
		}
		if err := db.WithContext(r.Context()).Table("system.todo_audits").Create(audit).Error; err != nil {
			replyError(w, 503, "对账差错已处理但审计写入失败，请联系管理员")
			return
		}
		replyJSON(w, 200, map[string]any{"id": strconv.FormatInt(id, 10), "status": "resolved"})
	}})

	server.AddRoute(rest.Route{Method: http.MethodPost, Path: "/admin/v1/finance/reconcile/runs", Handler: func(w http.ResponseWriter, r *http.Request) {
		admin, ok := adminOf(manager, w, r)
		if !ok {
			return
		}
		if !isSuperAdmin(r.Context(), db, admin) {
			replyError(w, 403, "仅超级管理员可执行对账")
			return
		}
		var in struct {
			Channel string `json:"channel"`
			RunID   string `json:"runId"`
			Lines   []struct {
				OutTradeNo     string `json:"outTradeNo"`
				ChannelTradeNo string `json:"channelTradeNo"`
				AmountCents    int64  `json:"amountCents"`
				Status         string `json:"status"`
			} `json:"lines"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
		decoder.DisallowUnknownFields()
		if decodeErr := decoder.Decode(&in); decodeErr != nil {
			replyError(w, 400, "对账单内容无效")
			return
		}
		if (in.Channel != "wechat" && in.Channel != "alipay") || strings.TrimSpace(in.RunID) == "" || len(in.Lines) > maxStatementLines {
			replyError(w, 400, "对账参数无效")
			return
		}
		lines := make([]Line, 0, len(in.Lines))
		for _, item := range in.Lines {
			if strings.TrimSpace(item.OutTradeNo) == "" {
				replyError(w, 400, "对账单缺少交易号")
				return
			}
			lines = append(lines, Line{
				OutTradeNo:     strings.TrimSpace(item.OutTradeNo),
				ChannelTradeNo: strings.TrimSpace(item.ChannelTradeNo),
				AmountCents:    item.AmountCents,
				Status:         strings.TrimSpace(item.Status),
			})
		}
		result, err := Run(r.Context(), db, in.Channel, strings.TrimSpace(in.RunID), lines, time.Now().UTC())
		if err != nil {
			if errors.Is(err, ErrInvalidLine) || errors.Is(err, ErrInvalidRun) {
				replyError(w, 400, err.Error())
				return
			}
			replyError(w, 503, "对账执行暂不可用")
			return
		}
		replyJSON(w, 200, result)
	}})
}
