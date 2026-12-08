// Package product exposes public catalogue endpoints backed by MySQL.
package product

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	domain "ddyidc/internal/product/domain"
	"ddyidc/internal/product/modelcategory"
	repository "ddyidc/internal/product/repository"
	upstreamcontracts "ddyidc/internal/upstream/provider/contracts"
	upstream "ddyidc/internal/upstream/service"
	"ddyidc/pkg/outbound"
	"github.com/zeromicro/go-zero/rest"
	"github.com/zeromicro/go-zero/rest/pathvar"
	"gorm.io/gorm"
)

type publicHandler struct {
	products repository.Repository
	upstream *upstream.Store
}

func RegisterPublicHandlers(server *rest.Server, products repository.Repository, upstreamStore *upstream.Store) {
	h := &publicHandler{products: products, upstream: upstreamStore}
	server.AddRoutes([]rest.Route{
		{Method: http.MethodGet, Path: "/api/v1/products", Handler: h.list},
		{Method: http.MethodGet, Path: "/api/v1/products/:id", Handler: h.detail},
		{Method: http.MethodGet, Path: "/api/v1/products/:id/sibling-models", Handler: h.siblingModels}, // 可拆卸：机型选项
		{Method: http.MethodGet, Path: "/admin/v1/products", Handler: h.adminList},
		{Method: http.MethodPut, Path: "/admin/v1/products/sort", Handler: h.sortProducts},
		{Method: http.MethodPut, Path: "/admin/v1/products/move-group", Handler: h.moveProducts},
		{Method: http.MethodGet, Path: "/admin/v1/products/:id/specs", Handler: h.adminSpecs},
		{Method: http.MethodPut, Path: "/admin/v1/products/:id/specs", Handler: h.replaceSpecs},
		{Method: http.MethodGet, Path: "/admin/v1/product-groups", Handler: h.adminGroups},
		{Method: http.MethodPost, Path: "/admin/v1/product-groups", Handler: h.createGroup},
		{Method: http.MethodPut, Path: "/admin/v1/product-groups/sort", Handler: h.sortGroups},
		{Method: http.MethodPut, Path: "/admin/v1/product-groups/move", Handler: h.moveGroup},
		{Method: http.MethodPut, Path: "/admin/v1/product-groups/:id/hidden", Handler: h.setGroupHidden},
		{Method: http.MethodPut, Path: "/admin/v1/product-groups/:id", Handler: h.updateGroup},
		{Method: http.MethodDelete, Path: "/admin/v1/product-groups/:id", Handler: h.deleteGroup},
	})
}

func (h *publicHandler) detail(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/api/v1/products/"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "商品 ID 无效")
		return
	}
	product, err := h.products.FindPublicByID(r.Context(), id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		writeError(w, http.StatusNotFound, "该商品不存在或已下架")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取商品详情失败")
		return
	}
	config := map[string]string{}
	// Classify the real provider resource choices without changing SKU count.
	configMode := "fixed"
	configOptions := []upstreamcontracts.ConfigOption(nil)
	specs, specsErr := h.products.ListSpecs(r.Context(), id)
	if specsErr != nil {
		writeError(w, http.StatusInternalServerError, "读取商品规格失败")
		return
	}
	view, viewErr := h.products.Specification(r.Context(), id)
	if viewErr != nil {
		writeError(w, 500, "读取规格快照失败")
		return
	}
	stock, cycle := product.Stock, product.Cycle
	warning := ""
	if product.SupplierID != "" && product.UpstreamProductID > 0 && h.upstream != nil {
		warning = "实时商品信息暂时不可用，当前显示已保存的信息"
		if detail, upstreamErr := h.upstream.GetProductDetail(product.SupplierID, product.UpstreamProductID); upstreamErr == nil && detail != nil && detail.ID == product.UpstreamProductID {
			warning = ""
			for key, value := range detail.Config {
				config[key] = value
			}
			if detail.Stock >= 0 {
				stockValue := detail.Stock
				stock = &stockValue
			}
			if cycle == "" {
				cycle = detail.Cycle
			}
			configOptions = detail.ConfigOptions
			configMode = productConfigMode(detail.ConfigOptions)
		}
		// Finance product-detail responses frequently omit configoptions even
		// though cart/set_config is authoritative and complete. Use the existing
		// cloud-to-legacy fallback to classify and expose the real purchase form.
		if page, pageErr := h.upstream.GetOrderPage(product.SupplierID, product.UpstreamProductID); pageErr == nil && page != nil {
			if len(configOptions) == 0 {
				configOptions = page.ConfigOptions
			}
			if pageMode := productConfigMode(page.ConfigOptions); len(page.ConfigOptions) > 0 {
				configMode = pageMode
			}
			if cycle == "" && len(page.Cycles) > 0 {
				cycle = page.Cycles[0].Billingcycle
			}
		}
	}
	for _, spec := range specs {
		if spec.PriceMode == "upstream" {
			spec.Price = product.Price
		}
	}
	// === 可拆卸：机型分类展示层 BEGIN（internal/product/modelcategory）===
	// 仅当配置项里存在 cpu_model（目前只有 kkidc）时才生效；其他供应商原样返回。
	// 关闭开关：DDYIDC_CPU_MODEL_CATEGORY=off；删除本块 + 该包 + 迁移 080 即完全还原。
	if names := modelcategory.ModelNames(configOptions); len(names) > 0 {
		if supplierID, convErr := strconv.ParseInt(product.SupplierID, 10, 64); convErr == nil {
			configOptions = modelcategory.Apply(configOptions, modelcategory.Load(r.Context(), supplierID, names))
		}
	}
	// === 可拆卸：机型分类展示层 END ===

	writeJSON(w, http.StatusOK, publicProductDetail(publicDetailFields{
		ID: product.ID, GroupID: product.GroupID, ParentGroupID: product.ParentGroupID,
		Name: product.Name, Summary: product.Summary, Description: product.Description,
		GroupName: product.GroupName, Sort: product.Sort, Price: product.Price, Cycle: cycle, Stock: stock,
		Warning: warning, ReadOnly: outbound.DetailReadOnly(),
		Config: publicConfig(config), ConfigMode: configMode, ConfigOptions: configOptions,
		Specs: publicSpecs(specs), CatalogSpec: publicSpec(view.Spec),
		Configurable: product.SupplierID != "" && product.SupplierID != "0" && product.UpstreamProductID > 0,
	}))
}

func parseProductPathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	raw := strings.TrimSpace(pathvar.Vars(r)["id"])
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "商品 ID 无效")
		return 0, false
	}
	return id, true
}

func (h *publicHandler) adminList(w http.ResponseWriter, r *http.Request) {
	page := positiveInt(r.URL.Query().Get("page"), 1)
	limit := positiveInt(r.URL.Query().Get("pageSize"), 100)
	var groupID *int64
	if raw := strings.TrimSpace(r.URL.Query().Get("groupId")); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 0 {
			writeError(w, http.StatusBadRequest, "商品分组 ID 无效")
			return
		}
		groupID = &parsed
	}
	items, total, err := h.products.ListAdminProducts(r.Context(), page, limit, groupID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取商品列表失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total, "page": page, "pageSize": limit})
}

func (h *publicHandler) adminSpecs(w http.ResponseWriter, r *http.Request) {
	id, ok := parseProductPathID(w, r)
	if !ok {
		return
	}
	view, err := h.products.Specification(r.Context(), id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		writeError(w, 404, "商品不存在")
		return
	}
	if err != nil {
		writeError(w, 500, "读取本地规格快照失败")
		return
	}
	specs, specsErr := h.products.ListSpecs(r.Context(), id)
	if specsErr != nil {
		writeError(w, 500, "读取商品规格失败")
		return
	}
	// A product whose specifications come from a packaged supplier catalogue answers
	// with every row it stores. Anything else keeps the original single-specification
	// snapshot answer, so another supplier's admin form is byte-identical to before.
	items := make([]map[string]any, 0, len(specs))
	for _, spec := range specs {
		if spec == nil {
			continue
		}
		items = append(items, publicSpec(*spec))
	}
	if len(items) <= 1 && (len(specs) == 0 || strings.TrimSpace(specs[0].PackageKey) == "") {
		items = []map[string]any{publicSpec(view.Spec)}
	}
	if len(items) == 0 {
		items = append(items, publicSpec(view.Spec))
	}
	writeJSON(w, 200, map[string]any{"items": items, "configured": view.Configured, "upstreamStock": view.UpstreamStock, "capturedAt": view.CapturedAt})
}
func (h *publicHandler) replaceSpecs(w http.ResponseWriter, r *http.Request) {
	id, ok := parseProductPathID(w, r)
	if !ok {
		return
	}
	var input struct {
		Items []*domain.ProductSpec `json:"items"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		writeError(w, http.StatusBadRequest, "规格配置格式错误")
		return
	}
	if len(input.Items) != 1 || input.Items[0] == nil {
		writeError(w, http.StatusBadRequest, "每个商品只能保存一条规格配置")
		return
	}
	for index, spec := range input.Items {
		spec.Name = strings.TrimSpace(spec.Name)
		spec.Memory = strings.TrimSpace(spec.Memory)
		spec.OSFamily = strings.ToLower(strings.TrimSpace(spec.OSFamily))
		if spec.OSFamily == "both" {
			spec.OSFamily = "all"
		}
		if spec.OSFamily != "" && spec.OSFamily != "linux" && spec.OSFamily != "windows" && spec.OSFamily != "all" {
			writeError(w, http.StatusBadRequest, "系统类型无效")
			return
		}
		spec.ProcessorModel = strings.TrimSpace(spec.ProcessorModel)
		spec.ProcessorFrequency = strings.TrimSpace(spec.ProcessorFrequency)
		spec.Defense = strings.TrimSpace(spec.Defense)
		spec.UpstreamBandwidth = strings.TrimSpace(spec.UpstreamBandwidth)
		spec.DownstreamRate = strings.TrimSpace(spec.DownstreamRate)
		spec.PriceMode = strings.ToLower(strings.TrimSpace(spec.PriceMode))
		spec.Sort = index
		if len([]rune(spec.ProcessorModel)) > 128 || len([]rune(spec.ProcessorFrequency)) > 64 || len([]rune(spec.Defense)) > 64 || len([]rune(spec.UpstreamBandwidth)) > 64 || len([]rune(spec.DownstreamRate)) > 64 {
			writeError(w, 400, "规格字段过长")
			return
		}
		if spec.Name == "" || len([]rune(spec.Name)) > 64 || spec.VCPU < 0 || spec.VCPU > 1024 || len([]rune(spec.Memory)) > 32 {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("第 %d 行规格名称、vCPU 或内存无效", index+1))
			return
		}
		if spec.PriceMode != "fixed" && spec.PriceMode != "upstream" && spec.PriceMode != "original" {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("第 %d 行价格模式无效", index+1))
			return
		}
		if spec.PriceMode == "fixed" && (spec.Price <= 0 || spec.Price > 10000000) {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("第 %d 行固定价格无效", index+1))
			return
		}
		if spec.Stock != nil && (*spec.Stock < 0 || *spec.Stock > 2147483647) {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("第 %d 行库存不能小于 0", index+1))
			return
		}
	}
	if err := h.products.ReplaceSpecs(r.Context(), id, input.Items); errors.Is(err, gorm.ErrRecordNotFound) {
		writeError(w, http.StatusNotFound, "商品不存在")
		return
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "保存商品规格失败")
		return
	}
	h.adminSpecs(w, r)
}

func productConfigMode(options []upstreamcontracts.ConfigOption) string {
	if len(options) == 0 {
		return "fixed"
	}
	hasCustomChoice := false
	for _, option := range options {
		field := strings.ToLower(option.Field)
		if option.OptionType == "qty" && option.Max > option.Min {
			return "elastic"
		}
		switch field {
		case "cpu", "memory", "system_disk", "data_disk", "bandwidth", "ip_num":
			if len(option.Options) > 1 {
				return "elastic"
			}
		case "image", "network", "data_center":
			// Image, network and location selectors are required provisioning
			// metadata. They do not turn an otherwise fixed SKU into elastic.
		default:
			if len(option.Options) > 1 {
				hasCustomChoice = true
			}
		}
	}
	if hasCustomChoice {
		return "semi"
	}
	return "fixed"
}

func (h *publicHandler) list(w http.ResponseWriter, r *http.Request) {
	page := positiveInt(r.URL.Query().Get("page"), 1)
	limit := positiveInt(r.URL.Query().Get("pageSize"), 20)
	if limit > 100 {
		limit = 100
	}
	items, total, err := h.products.ListPublic(r.Context(), page, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取产品列表失败")
		return
	}
	groups, err := h.products.ListPublicGroups(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "读取商品分组失败")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": publicProducts(items), "groups": groups, "total": total, "page": page, "pageSize": limit})
}

func positiveInt(raw string, fallback int) int {
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 {
		return fallback
	}
	return value
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
}

func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"code": 1, "message": message})
}

// publicConfig keeps only customer-facing specification keys. The upstream
// product config also carries cost, stock-control and billing switches, and the
// storefront renders every pair it receives, so anything not on this allowlist
// (给用户看的规格) must stay private.
func publicConfig(config map[string]string) map[string]string {
	if len(config) == 0 {
		return config
	}
	allowed := map[string]bool{
		"cpu": true, "vcpu": true, "memory": true, "ram": true, "bandwidth": true, "traffic": true,
		"disk": true, "disktype": true, "system_disk": true, "data_disk": true, "system": true, "os": true,
		"defense": true, "ddos": true, "ip": true, "ipv4": true, "ipv6": true, "line": true, "location": true,
	}
	out := make(map[string]string, len(config))
	for key, value := range config {
		if allowed[strings.ToLower(strings.TrimSpace(key))] {
			out[key] = value
		}
	}
	return out
}
func publicSpec(v domain.ProductSpec) map[string]any {
	spec := map[string]any{"id": fmt.Sprint(v.ID), "productId": fmt.Sprint(v.ProductID), "name": v.Name, "vcpu": v.VCPU, "memory": v.Memory, "osFamily": v.OSFamily, "processorModel": v.ProcessorModel, "processorFrequency": v.ProcessorFrequency, "defense": v.Defense, "upstreamBandwidth": v.UpstreamBandwidth, "downstreamRate": v.DownstreamRate, "stock": v.Stock, "priceMode": v.PriceMode, "price": v.Price, "sort": v.Sort}
	// A supplier-backed specification pins the options its package fixes; the console
	// needs them to lock the configurator and to quote exactly that package.
	if key := strings.TrimSpace(v.PackageKey); key != "" {
		spec["packageKey"] = key
		// 可拆卸：机型 ID（package_key 前缀）是稳定的筛选键，分类名称与描述可以随便改。
		if prefix, _, found := strings.Cut(key, ":"); found {
			if modelID, convErr := strconv.Atoi(strings.TrimSpace(prefix)); convErr == nil && modelID > 0 {
				spec["modelId"] = modelID
			}
		}
	}
	if config := strings.TrimSpace(v.UpstreamConfig); config != "" {
		spec["upstreamConfig"] = config
	}
	return spec
}
func publicSpecs(values []*domain.ProductSpec) []map[string]any {
	out := make([]map[string]any, 0, len(values))
	for _, v := range values {
		out = append(out, publicSpec(*v))
	}
	return out
}

// publicDetailFields is the storefront detail contract. It carries no supplier, upstream
// product, module or upstream stock information: those describe the upstream binding and must
// not leave the server (see publicleak_test.go).
type publicDetailFields struct {
	ID            string
	GroupID       string
	ParentGroupID string
	Name          string
	Summary       string
	Description   string
	GroupName     string
	Warning       string
	ConfigMode    string
	Cycle         string
	Price         float64
	Sort          int
	Stock         *int
	Config        map[string]string
	ConfigOptions []upstreamcontracts.ConfigOption
	Specs         []map[string]any
	CatalogSpec   map[string]any
	Configurable  bool
	ReadOnly      bool
}

func publicProductDetail(f publicDetailFields) map[string]any {
	out := map[string]any{
		"id": f.ID, "groupId": f.GroupID, "parentGroupId": f.ParentGroupID,
		"warning": f.Warning, "readOnly": f.ReadOnly,
		"groupName": f.GroupName, "sort": f.Sort,
		"name": f.Name, "summary": f.Summary, "description": f.Description,
		"price": f.Price, "cycle": f.Cycle, "stock": f.Stock, "config": f.Config,
		"configMode": f.ConfigMode, "configOptions": f.ConfigOptions, "specs": f.Specs,
		"catalogSpec": f.CatalogSpec, "configurable": f.Configurable,
	}
	return out
}

// 可拆卸：给商品的 catalogSpec 补上本地机型分类的名称/描述/角标。
// 筛选按 modelId（稳定），展示按分类表（可改），所以改字段描述不影响筛选。
func decorateModelLabel(spec map[string]any, supplierID string) map[string]any {
	if spec == nil || supplierID == "" || supplierID == "0" {
		return spec
	}
	modelID, ok := spec["modelId"].(int)
	if !ok || modelID <= 0 {
		return spec
	}
	supplier, err := strconv.ParseInt(supplierID, 10, 64)
	if err != nil {
		return spec
	}
	items, err := modelcategory.List(context.Background(), supplier)
	if err != nil {
		return spec
	}
	for _, item := range items {
		if item.CPUModelID != int64(modelID) {
			continue
		}
		spec["modelLabel"] = item.Name
		spec["modelDescription"] = item.Description
		spec["modelBadgeText"] = item.BadgeText
		spec["modelBadgeVariant"] = item.BadgeVariant
		break
	}
	return spec
}

func publicProducts(values []*repository.PublicProduct) []map[string]any {
	out := make([]map[string]any, 0, len(values))
	for _, v := range values {
		// Storefront fields only: no supplier, upstream product or module identifiers
		// leave this projection, so a customer cannot map a product to its supplier.
		item := map[string]any{"id": v.ID, "groupId": v.GroupID, "parentGroupId": v.ParentGroupID, "groupName": v.GroupName, "name": v.Name, "stock": v.Stock, "summary": v.Summary, "description": v.Description, "price": v.Price, "cycle": v.Cycle, "sort": v.Sort, "configurable": v.SupplierID != "" && v.SupplierID != "0" && v.UpstreamProductID > 0}
		if v.CatalogSpec != nil {
			item["catalogSpec"] = decorateModelLabel(publicSpec(*v.CatalogSpec), v.SupplierID)
		}
		out = append(out, item)
	}
	return out
}
