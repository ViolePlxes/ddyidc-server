package api

import (
	"ddyidc/internal/product/modelcategory"
	"ddyidc/internal/upstream/service"
	"net/http"
	"strconv"
	"strings"
)

func (h *Handler) listSuppliers(w http.ResponseWriter, r *http.Request) {
	respond(w, h.Store.ListSuppliers(), nil)
}
func (h *Handler) createSupplier(w http.ResponseWriter, r *http.Request) {
	var in service.SupplierInput
	if e := decode(r, &in); e != nil {
		respond(w, nil, e)
		return
	}
	v, e := h.Store.CreateSupplier(in)
	v.Token = ""
	v.Secret = ""
	respond(w, v, e)
}
func (h *Handler) updateSupplier(w http.ResponseWriter, r *http.Request) {
	var in service.SupplierInput
	if e := decode(r, &in); e != nil {
		respond(w, nil, e)
		return
	}
	key := strings.Split(id(r), "/")[0]
	v, e := h.Store.UpdateSupplier(key, in)
	respond(w, v, e)
}
func (h *Handler) deleteSupplier(w http.ResponseWriter, r *http.Request) {
	key := strings.Split(id(r), "/")[0]
	err := h.Store.DeleteSupplier(key)
	// === 可拆卸：机型分类展示层 BEGIN（卸载供应商时清空它的机型分类）===
	if err == nil {
		_ = modelcategory.PurgeSupplier(r.Context(), modelCategorySupplierID(key))
	}
	// === 可拆卸：机型分类展示层 END ===
	respond(w, map[string]bool{"deleted": true}, err)
}

// 可拆卸：机型分类展示层辅助函数，随该模块删除。
func modelCategorySupplierID(key string) int64 {
	id, e := strconv.ParseInt(strings.TrimSpace(key), 10, 64)
	if e != nil {
		return 0
	}
	return id
}
func (h *Handler) testSupplier(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSuffix(id(r), "/test")
	respond(w, map[string]string{"status": "connected"}, h.Store.TestSupplier(key))
}
