package ai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"ddyidc/internal/shared/logger"
	"ddyidc/pkg/auth"
	"github.com/zeromicro/go-zero/core/logx"
	"github.com/zeromicro/go-zero/rest"
	"github.com/zeromicro/go-zero/rest/pathvar"
)

// tokenParser 只暴露 JWT 解析能力，便于测试注入；生产实现是 *auth.Manager。
type tokenParser interface {
	ParseAccessTokenFor(ctx context.Context, kind auth.SessionKind, tokenStr string) (*auth.Claims, error)
}

// Handler 暴露三类入口：/api/v1/ai（客户）、/admin/v1/ai（管理）、/v1（OpenAI 兼容）。
type Handler struct {
	service *Service
	jwt     tokenParser
}

// RegisterHandlers 是模块对外的唯一挂载点；删除模块时只要去掉调用即可。
func RegisterHandlers(server *rest.Server, service *Service, jwt *auth.Manager) {
	h := &Handler{service: service, jwt: jwt}
	h.register(server)
}

// register 注册全部路由；测试可以注入假的 tokenParser 后直接复用。
func (h *Handler) register(server *rest.Server) {
	server.AddRoutes([]rest.Route{
		// 客户侧
		{Method: http.MethodGet, Path: "/api/v1/ai/status", Handler: h.status},
		{Method: http.MethodGet, Path: "/api/v1/ai/account", Handler: h.account},
		{Method: http.MethodGet, Path: "/api/v1/ai/keys", Handler: h.keys},
		{Method: http.MethodPost, Path: "/api/v1/ai/keys", Handler: h.createKey},
		{Method: http.MethodPut, Path: "/api/v1/ai/keys/:id", Handler: h.updateKey},
		{Method: http.MethodDelete, Path: "/api/v1/ai/keys/:id", Handler: h.deleteKey},
		{Method: http.MethodGet, Path: "/api/v1/ai/usage", Handler: h.usage},
		{Method: http.MethodGet, Path: "/api/v1/ai/logs", Handler: h.logs},
		{Method: http.MethodGet, Path: "/api/v1/ai/bills", Handler: h.bills},
		{Method: http.MethodGet, Path: "/api/v1/ai/models", Handler: h.models},
		{Method: http.MethodGet, Path: "/api/v1/ai/catalog", Handler: h.catalog},
		{Method: http.MethodGet, Path: "/api/v1/ai/plans", Handler: h.clientPlans},

		// 管理侧
		{Method: http.MethodGet, Path: "/admin/v1/ai/status", Handler: h.adminStatus},
		{Method: http.MethodGet, Path: "/admin/v1/ai/overview", Handler: h.adminOverview},
		{Method: http.MethodGet, Path: "/admin/v1/ai/models", Handler: h.adminModels},
		{Method: http.MethodPost, Path: "/admin/v1/ai/models/sync", Handler: h.adminSyncModels},
		{Method: http.MethodPut, Path: "/admin/v1/ai/models/published", Handler: h.adminPublishModels},
		{Method: http.MethodPut, Path: "/admin/v1/ai/models/:id/meta", Handler: h.adminModelMeta},
		{Method: http.MethodGet, Path: "/admin/v1/ai/model-config", Handler: h.adminModelConfig},
		{Method: http.MethodGet, Path: "/admin/v1/ai/logs", Handler: h.adminLogs},
		{Method: http.MethodGet, Path: "/admin/v1/ai/usage", Handler: h.adminUsage},
		{Method: http.MethodPost, Path: "/admin/v1/ai/keys", Handler: h.adminCreateKey},
		{Method: http.MethodPut, Path: "/admin/v1/ai/keys/:id", Handler: h.adminUpdateKey},
		{Method: http.MethodDelete, Path: "/admin/v1/ai/keys/:id", Handler: h.adminDeleteKey},
		{Method: http.MethodGet, Path: "/admin/v1/ai/settings", Handler: h.adminSettings},
		{Method: http.MethodPut, Path: "/admin/v1/ai/settings", Handler: h.saveSettings},
		{Method: http.MethodGet, Path: "/admin/v1/ai/accounts", Handler: h.adminAccounts},
		{Method: http.MethodPost, Path: "/admin/v1/ai/accounts", Handler: h.openAccount},
		{Method: http.MethodPut, Path: "/admin/v1/ai/accounts/:uid", Handler: h.updateAccount},
		{Method: http.MethodPost, Path: "/admin/v1/ai/accounts/:uid/reset", Handler: h.resetAccount},
		{Method: http.MethodDelete, Path: "/admin/v1/ai/accounts/:uid", Handler: h.closeAccount},
		{Method: http.MethodGet, Path: "/admin/v1/ai/keys", Handler: h.adminKeys},
		{Method: http.MethodGet, Path: "/admin/v1/ai/plans", Handler: h.adminPlans},
		{Method: http.MethodPost, Path: "/admin/v1/ai/plans", Handler: h.savePlan},
		{Method: http.MethodPut, Path: "/admin/v1/ai/plans/:id", Handler: h.savePlan},
		{Method: http.MethodDelete, Path: "/admin/v1/ai/plans/:id", Handler: h.deletePlan},
		{Method: http.MethodGet, Path: "/admin/v1/ai/bills", Handler: h.adminBills},
		{Method: http.MethodPost, Path: "/admin/v1/ai/bills/:id/charge", Handler: h.chargeBill},
		{Method: http.MethodGet, Path: "/admin/v1/ai/reconcile", Handler: h.reconcile},
		{Method: http.MethodPost, Path: "/admin/v1/ai/reconcile", Handler: h.reconcile},
		{Method: http.MethodPost, Path: "/admin/v1/ai/quota-sync", Handler: h.runQuotaSync},

		// OpenAI 兼容入口
		{Method: http.MethodPost, Path: "/v1/chat/completions", Handler: h.v1Chat},
		{Method: http.MethodPost, Path: "/v1/embeddings", Handler: h.v1Embeddings},
		{Method: http.MethodGet, Path: "/v1/models", Handler: h.v1Models},
	})
}

// claims 校验 JWT 并返回主体 ID；role 取 customer / admin。
func (h *Handler) claims(w http.ResponseWriter, r *http.Request, role string) (auth.Claims, bool) {
	head := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(head, "Bearer ") {
		platformError(w, http.StatusUnauthorized, StatusUnauthorized, "请先登录", "AI_COMMON_1002")
		return auth.Claims{}, false
	}
	kind := auth.SessionUser
	if role == "admin" {
		kind = auth.SessionAdmin
	}
	claims, err := h.jwt.ParseAccessTokenFor(r.Context(), kind, strings.TrimPrefix(head, "Bearer "))
	if err != nil || claims == nil {
		platformError(w, http.StatusUnauthorized, StatusUnauthorized, "登录已失效", "AI_COMMON_1002")
		return auth.Claims{}, false
	}
	if role == "admin" && claims.Role != "admin" {
		platformError(w, http.StatusForbidden, StatusForbidden, "权限不足", ErrForbiddenCode)
		return auth.Claims{}, false
	}
	return *claims, true
}

func (h *Handler) user(w http.ResponseWriter, r *http.Request) (int64, bool) {
	claims, ok := h.claims(w, r, "customer")
	return claims.UserID, ok
}

func (h *Handler) admin(w http.ResponseWriter, r *http.Request) (int64, bool) {
	claims, ok := h.claims(w, r, "admin")
	return claims.UserID, ok
}

func (h *Handler) status(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.user(w, r); !ok {
		return
	}
	value, err := h.service.Readiness(r.Context())
	platformResult(w, value, err)
}

func (h *Handler) account(w http.ResponseWriter, r *http.Request) {
	uid, ok := h.user(w, r)
	if !ok {
		return
	}
	value, err := h.service.ClientOverview(r.Context(), uid)
	platformResult(w, value, err)
}

func (h *Handler) keys(w http.ResponseWriter, r *http.Request) {
	uid, ok := h.user(w, r)
	if !ok {
		return
	}
	value, err := h.service.ClientKeys(r.Context(), uid)
	platformResult(w, value, err)
}

func (h *Handler) createKey(w http.ResponseWriter, r *http.Request) {
	uid, ok := h.user(w, r)
	if !ok {
		return
	}
	var in CreateKeyInput
	if !decodeBody(w, r, &in) {
		return
	}
	value, err := h.service.CreateKey(r.Context(), uid, in)
	platformResult(w, value, err)
}

func (h *Handler) updateKey(w http.ResponseWriter, r *http.Request) {
	uid, ok := h.user(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	var in UpdateKeyInput
	if !decodeBody(w, r, &in) {
		return
	}
	value, err := h.service.UpdateKey(r.Context(), uid, id, in)
	platformResult(w, value, err)
}

func (h *Handler) deleteKey(w http.ResponseWriter, r *http.Request) {
	uid, ok := h.user(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	platformResult(w, map[string]bool{"deleted": true}, h.service.DeleteKey(r.Context(), uid, id))
}

func (h *Handler) usage(w http.ResponseWriter, r *http.Request) {
	uid, ok := h.user(w, r)
	if !ok {
		return
	}
	query := UsageQuery{From: r.URL.Query().Get("from"), To: r.URL.Query().Get("to")}
	query.KeyID = atoi64(r.URL.Query().Get("keyId"))
	value, err := h.service.ClientUsage(r.Context(), uid, query)
	platformResult(w, value, err)
}

func (h *Handler) logs(w http.ResponseWriter, r *http.Request) {
	uid, ok := h.user(w, r)
	if !ok {
		return
	}
	page := atoiOr(r.URL.Query().Get("page"), 1)
	keyID := atoi64(r.URL.Query().Get("keyId"))
	value, err := h.service.ClientLogs(r.Context(), uid, keyID, page, 20)
	platformResult(w, value, err)
}

func (h *Handler) bills(w http.ResponseWriter, r *http.Request) {
	uid, ok := h.user(w, r)
	if !ok {
		return
	}
	value, err := h.service.ClientBills(r.Context(), uid)
	platformResult(w, value, err)
}

func (h *Handler) models(w http.ResponseWriter, r *http.Request) {
	uid, ok := h.user(w, r)
	if !ok {
		return
	}
	value, err := h.service.ClientModels(r.Context(), uid)
	platformResult(w, value, err)
}

// catalog 是客户侧「模型广场」：套餐范围内、已映射的模型。
func (h *Handler) catalog(w http.ResponseWriter, r *http.Request) {
	uid, ok := h.user(w, r)
	if !ok {
		return
	}
	value, err := h.service.Catalog(r.Context(), uid)
	platformResult(w, value, err)
}

func (h *Handler) adminOverview(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.admin(w, r); !ok {
		return
	}
	value, err := h.service.AdminOverview(r.Context())
	platformResult(w, value, err)
}

func (h *Handler) adminModels(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.admin(w, r); !ok {
		return
	}
	value, err := h.service.UpstreamModels(r.Context())
	if err != nil {
		platformResult(w, nil, err)
		return
	}
	syncedAt, total, _ := h.service.CatalogSyncedAt(r.Context())
	published, _ := h.service.PublishedModels(r.Context())
	platformResult(w, map[string]any{"list": value, "total": total, "syncedAt": syncedAt, "published": published}, nil)
}

// adminPublishModels 设置客户端模型广场展示的模型名单。
func (h *Handler) adminPublishModels(w http.ResponseWriter, r *http.Request) {
	adminID, ok := h.admin(w, r)
	if !ok {
		return
	}
	var in struct {
		Models []string `json:"models"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if err := h.service.UpdatePublishedModels(r.Context(), in.Models); err != nil {
		platformResult(w, nil, err)
		return
	}
	_ = h.service.audit(r.Context(), adminID, "model_publish", "catalog", map[string]any{"count": len(in.Models)}, requestIP(r))
	platformResult(w, map[string]any{"published": in.Models}, nil)
}

// adminSyncModels 主动刷新本地模型目录（从网宿 OpenAPI 拉一次并落库）。
func (h *Handler) adminSyncModels(w http.ResponseWriter, r *http.Request) {
	adminID, ok := h.admin(w, r)
	if !ok {
		return
	}
	count, syncedAt, err := h.service.SyncModelCatalog(r.Context())
	if err != nil {
		platformResult(w, nil, err)
		return
	}
	_ = h.service.audit(r.Context(), adminID, "model_sync", "catalog", map[string]any{"count": count}, requestIP(r))
	platformResult(w, map[string]any{"count": count, "syncedAt": syncedAt}, nil)
}

func (h *Handler) adminModelConfig(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.admin(w, r); !ok {
		return
	}
	value, err := h.service.ModelConfig(r.Context())
	platformResult(w, value, err)
}

// adminModelMeta 覆盖单个模型的上下文/最大输出，覆盖后不再被同步刷新。
func (h *Handler) adminModelMeta(w http.ResponseWriter, r *http.Request) {
	adminID, ok := h.admin(w, r)
	if !ok {
		return
	}
	modelID := strings.TrimSpace(pathvar.Vars(r)["id"])
	if modelID == "" {
		platformError(w, http.StatusBadRequest, StatusInvalidParam, "模型标识无效", ErrInvalidParam)
		return
	}
	var in struct {
		ContextWindow string `json:"contextWindow"`
		MaxOutput     string `json:"maxOutput"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if len(in.ContextWindow) > 16 || len(in.MaxOutput) > 16 {
		platformError(w, http.StatusBadRequest, StatusInvalidParam, "规格字段过长", ErrInvalidParam)
		return
	}
	if err := h.service.UpdateModelMeta(r.Context(), modelID, in.ContextWindow, in.MaxOutput); err != nil {
		platformResult(w, nil, err)
		return
	}
	_ = h.service.audit(r.Context(), adminID, "model_meta_update", modelID,
		map[string]any{"contextWindow": in.ContextWindow, "maxOutput": in.MaxOutput}, requestIP(r))
	platformResult(w, map[string]any{"modelId": modelID}, nil)
}

func (h *Handler) adminLogs(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.admin(w, r); !ok {
		return
	}
	query := AdminLogQuery{
		UID:      atoi64(r.URL.Query().Get("uid")),
		Model:    r.URL.Query().Get("model"),
		Status:   atoiOr(r.URL.Query().Get("status"), 0),
		Page:     atoiOr(r.URL.Query().Get("page"), 1),
		PageSize: atoiOr(r.URL.Query().Get("pageSize"), 20),
	}
	value, err := h.service.AdminLogs(r.Context(), query)
	platformResult(w, value, err)
}

func (h *Handler) adminUsage(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.admin(w, r); !ok {
		return
	}
	value, err := h.service.AdminUsage(r.Context(), atoi64(r.URL.Query().Get("uid")),
		r.URL.Query().Get("from"), r.URL.Query().Get("to"))
	platformResult(w, value, err)
}

func (h *Handler) adminCreateKey(w http.ResponseWriter, r *http.Request) {
	adminID, ok := h.admin(w, r)
	if !ok {
		return
	}
	var in struct {
		UID         int64      `json:"uid"`
		Name        string     `json:"name"`
		ExpiresAt   *time.Time `json:"expiresAt"`
		IPAllowlist []string   `json:"ipAllowlist"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	if in.UID <= 0 {
		platformError(w, http.StatusBadRequest, StatusInvalidParam, "缺少客户 ID", ErrInvalidParam)
		return
	}
	value, err := h.service.AdminCreateKey(r.Context(), adminID, requestIP(r), in.UID, CreateKeyInput{
		Name: in.Name, ExpiresAt: in.ExpiresAt, IPAllowlist: in.IPAllowlist,
	})
	platformResult(w, value, err)
}

func (h *Handler) adminUpdateKey(w http.ResponseWriter, r *http.Request) {
	adminID, ok := h.admin(w, r)
	if !ok {
		return
	}
	uid := atoi64(r.URL.Query().Get("uid"))
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	if uid <= 0 {
		platformError(w, http.StatusBadRequest, StatusInvalidParam, "缺少客户 ID", ErrInvalidParam)
		return
	}
	var in UpdateKeyInput
	if !decodeBody(w, r, &in) {
		return
	}
	value, err := h.service.AdminUpdateKey(r.Context(), adminID, requestIP(r), uid, id, in)
	platformResult(w, value, err)
}

func (h *Handler) adminDeleteKey(w http.ResponseWriter, r *http.Request) {
	adminID, ok := h.admin(w, r)
	if !ok {
		return
	}
	uid := atoi64(r.URL.Query().Get("uid"))
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	if uid <= 0 {
		platformError(w, http.StatusBadRequest, StatusInvalidParam, "缺少客户 ID", ErrInvalidParam)
		return
	}
	platformResult(w, map[string]bool{"deleted": true},
		h.service.AdminDeleteKey(r.Context(), adminID, requestIP(r), uid, id))
}

func (h *Handler) clientPlans(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.user(w, r); !ok {
		return
	}
	value, err := h.service.Plans(r.Context(), false)
	platformResult(w, value, err)
}

func (h *Handler) adminStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.admin(w, r); !ok {
		return
	}
	value, err := h.service.Readiness(r.Context())
	platformResult(w, value, err)
}

func (h *Handler) adminSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.admin(w, r); !ok {
		return
	}
	value, err := h.service.LoadSettings(r.Context())
	platformResult(w, value, err)
}

func (h *Handler) saveSettings(w http.ResponseWriter, r *http.Request) {
	adminID, ok := h.admin(w, r)
	if !ok {
		return
	}
	var patch SettingsPatch
	if !decodeBody(w, r, &patch) {
		return
	}
	value, err := h.service.SaveSettings(r.Context(), patch)
	if err == nil {
		_ = h.service.audit(r.Context(), adminID, "settings", "", patch, requestIP(r))
	}
	platformResult(w, value, err)
}

func (h *Handler) adminAccounts(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.admin(w, r); !ok {
		return
	}
	page := atoiOr(r.URL.Query().Get("page"), 1)
	rows, total, err := h.service.AdminAccounts(r.Context(), page, 20)
	platformResult(w, map[string]any{"list": rows, "total": total, "page": page}, err)
}

func (h *Handler) openAccount(w http.ResponseWriter, r *http.Request) {
	adminID, ok := h.admin(w, r)
	if !ok {
		return
	}
	var in struct {
		UID         int64      `json:"uid"`
		PlanID      int64      `json:"planId"`
		QuotaMonth  *int64     `json:"quotaMonth"`
		Note        string     `json:"note"`
		KeyName     string     `json:"keyName"`
		ExpiresAt   *time.Time `json:"expiresAt"`
		IPAllowlist []string   `json:"ipAllowlist"`
	}
	if !decodeBody(w, r, &in) {
		return
	}
	account, key, err := h.service.OpenAccount(r.Context(), adminID, requestIP(r), OpenAccountInput{
		UID: in.UID, PlanID: in.PlanID, QuotaMonth: in.QuotaMonth, Note: in.Note,
		KeyName: in.KeyName, ExpiresAt: in.ExpiresAt, IPAllowlist: in.IPAllowlist,
	})
	platformResult(w, map[string]any{"account": account, "key": key}, err)
}

func (h *Handler) updateAccount(w http.ResponseWriter, r *http.Request) {
	adminID, ok := h.admin(w, r)
	if !ok {
		return
	}
	uid, ok := pathID(w, r, "uid")
	if !ok {
		return
	}
	var in UpdateAccountInput
	if !decodeBody(w, r, &in) {
		return
	}
	value, err := h.service.UpdateAccount(r.Context(), adminID, requestIP(r), uid, in)
	platformResult(w, value, err)
}

func (h *Handler) resetAccount(w http.ResponseWriter, r *http.Request) {
	adminID, ok := h.admin(w, r)
	if !ok {
		return
	}
	uid, ok := pathID(w, r, "uid")
	if !ok {
		return
	}
	value, err := h.service.ResetAccountQuota(r.Context(), adminID, requestIP(r), uid)
	platformResult(w, value, err)
}

func (h *Handler) closeAccount(w http.ResponseWriter, r *http.Request) {
	adminID, ok := h.admin(w, r)
	if !ok {
		return
	}
	uid, ok := pathID(w, r, "uid")
	if !ok {
		return
	}
	platformResult(w, map[string]bool{"closed": true}, h.service.CloseAccount(r.Context(), adminID, requestIP(r), uid))
}

func (h *Handler) adminKeys(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.admin(w, r); !ok {
		return
	}
	uid := atoi64(r.URL.Query().Get("uid"))
	if uid <= 0 {
		platformError(w, http.StatusBadRequest, StatusInvalidParam, "缺少 uid", ErrInvalidParam)
		return
	}
	value, err := h.service.AdminKeys(r.Context(), uid)
	platformResult(w, value, err)
}

func (h *Handler) adminPlans(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.admin(w, r); !ok {
		return
	}
	value, err := h.service.Plans(r.Context(), true)
	platformResult(w, value, err)
}

func (h *Handler) savePlan(w http.ResponseWriter, r *http.Request) {
	adminID, ok := h.admin(w, r)
	if !ok {
		return
	}
	var in PlanInput
	if !decodeBody(w, r, &in) {
		return
	}
	if id, ok := optionalPathID(r, "id"); ok {
		in.ID = id
	}
	value, err := h.service.SavePlan(r.Context(), adminID, requestIP(r), in)
	platformResult(w, value, err)
}

func (h *Handler) deletePlan(w http.ResponseWriter, r *http.Request) {
	adminID, ok := h.admin(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	platformResult(w, map[string]bool{"deleted": true}, h.service.DeletePlan(r.Context(), adminID, requestIP(r), id))
}

func (h *Handler) adminBills(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.admin(w, r); !ok {
		return
	}
	uid := atoi64(r.URL.Query().Get("uid"))
	period := r.URL.Query().Get("period")
	value, err := h.service.AdminBills(r.Context(), uid, period)
	platformResult(w, value, err)
}

func (h *Handler) chargeBill(w http.ResponseWriter, r *http.Request) {
	adminID, ok := h.admin(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	value, err := h.service.ChargeBill(r.Context(), adminID, requestIP(r), id)
	platformResult(w, value, err)
}

func (h *Handler) reconcile(w http.ResponseWriter, r *http.Request) {
	adminID, ok := h.admin(w, r)
	if !ok {
		return
	}
	value, err := h.service.RunReconcile(r.Context(), adminID, requestIP(r))
	platformResult(w, value, err)
}

func (h *Handler) runQuotaSync(w http.ResponseWriter, r *http.Request) {
	adminID, ok := h.admin(w, r)
	if !ok {
		return
	}
	err := h.service.RunQuotaSync(r.Context())
	if err == nil {
		_ = h.service.audit(r.Context(), adminID, "quota_sync", "", map[string]any{}, requestIP(r))
	}
	platformResult(w, map[string]bool{"triggered": err == nil}, err)
}

// platformResult 输出平台统一 envelope：{code, message, data}。
func platformResult(w http.ResponseWriter, data any, err error) {
	if err == nil {
		writeJSON(w, http.StatusOK, map[string]any{"code": 0, "message": "success", "data": data})
		return
	}
	apiErr := AsAPIError(err)
	if apiErr.Status >= http.StatusInternalServerError {
		// 内部错误必须留一条服务端日志（不含凭据），否则线上只能看到 500。
		logger.Error("ai request failed",
			logx.Field("code", apiErr.Code),
			logx.Field("cause", truncate(apiErr.Error(), 240)),
		)
	}
	platformError(w, apiErr.Status, statusCodeFor(apiErr), apiErr.Message, apiErr.Code)
}

func platformError(w http.ResponseWriter, status, code int, message, errorCode string) {
	writeJSON(w, status, map[string]any{"code": code, "message": message, "errorCode": errorCode})
}

// statusCodeFor 把 HTTP 状态映射为平台业务码。
func statusCodeFor(err *APIError) int {
	switch err.Status {
	case http.StatusUnauthorized:
		return StatusUnauthorized
	case http.StatusForbidden:
		return StatusForbidden
	case http.StatusNotFound:
		return StatusNotFound
	case http.StatusTooManyRequests:
		return StatusTooManyReq
	case http.StatusServiceUnavailable, http.StatusBadGateway, http.StatusGatewayTimeout:
		return StatusUnavailable
	case http.StatusBadRequest, http.StatusConflict, http.StatusRequestEntityTooLarge:
		return StatusInvalidParam
	default:
		return StatusInternal
	}
}

func decodeBody(w http.ResponseWriter, r *http.Request, target any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(target); err != nil {
		if err == io.EOF {
			platformError(w, http.StatusBadRequest, StatusInvalidParam, "请求体不能为空", ErrInvalidParam)
			return false
		}
		platformError(w, http.StatusBadRequest, StatusInvalidParam, "请求参数格式错误", ErrInvalidParam)
		return false
	}
	return true
}

func pathID(w http.ResponseWriter, r *http.Request, name string) (int64, bool) {
	id := atoi64(pathvar.Vars(r)[name])
	if id <= 0 {
		platformError(w, http.StatusBadRequest, StatusInvalidParam, "ID 无效", ErrInvalidParam)
		return 0, false
	}
	return id, true
}

func optionalPathID(r *http.Request, name string) (int64, bool) {
	raw := pathvar.Vars(r)[name]
	if raw == "" {
		return 0, false
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	return id, err == nil && id > 0
}

func atoi64(raw string) int64 {
	value, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return 0
	}
	return value
}
