package instance

import (
	svc "ddyidc/internal/instance/service"
	"encoding/json"
	"net/http"
	"strconv"
)

func (h *handler) importOptions(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.claims(w, r); !ok {
		return
	}
	rows, e := h.service.ImportProducts(r.Context())
	if e != nil {
		writeServiceError(w, e)
		return
	}
	writeJSON(w, map[string]any{"items": rows})
}
func (h *handler) importInstance(w http.ResponseWriter, r *http.Request) {
	customerID, ok := h.claims(w, r)
	if !ok {
		return
	}
	var in svc.ImportInput
	if e := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); e != nil {
		writeError(w, 400, "请求参数错误")
		return
	}
	product, e := strconv.ParseInt(in.ProductID, 10, 64)
	// The instance id is validated by the service: suppliers are free to print either a
	// number or a prefixed identifier, so the handler must not assume digits.
	if e != nil || product <= 0 {
		writeError(w, 400, "商品 ID 无效")
		return
	}
	result, e := h.service.Import(r.Context(), customerID, in)
	if e != nil {
		writeServiceError(w, e)
		return
	}
	writeJSON(w, map[string]any{"id": strconv.FormatInt(result.ID, 10), "upstreamInstanceId": result.UpstreamInstanceID})
}
