package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	productdomain "ddyidc/internal/product/domain"
	"ddyidc/internal/product/specification"
	"ddyidc/internal/upstream/model"
	"ddyidc/internal/upstream/provider/contracts"
	"gorm.io/gorm"
)

type ProductInput struct {
	SupplierID         string  `json:"supplierId"`
	UpstreamProductID  int     `json:"upstreamProductId"`
	Name               string  `json:"name"`
	Description        string  `json:"description"`
	ProductGroupID     string  `json:"productGroupId"`
	GroupID            string  `json:"groupId"`
	ProfitType         int     `json:"profitType"`
	ProfitValue        float64 `json:"profitValue"`
	RenewProfitType    int     `json:"renewProfitType"`
	RenewProfitValue   float64 `json:"renewProfitValue"`
	UpgradeProfitType  int     `json:"upgradeProfitType"`
	UpgradeProfitValue float64 `json:"upgradeProfitValue"`
	PriceBasis         string  `json:"priceBasis"`
	Mode               string  `json:"mode"`
	AutoSetup          bool    `json:"autoSetup"`
	// Package fields are set only when one supplier product is published as one local
	// product per package. An empty PackageKey keeps the line-level behaviour.
	PackageKey    string            `json:"packageKey,omitempty"`
	PackageName   string            `json:"packageName,omitempty"`
	PackagePrice  float64           `json:"packagePrice,omitempty"`
	PackageVCPU   int               `json:"packageVcpu,omitempty"`
	PackageMemory string            `json:"packageMemory,omitempty"`
	PackageModel  string            `json:"packageModel,omitempty"`
	PackageConfig map[string]string `json:"packageConfig,omitempty"`
}

func CalculatePrice(upstream, rate float64, profitType int, profit float64) float64 {
	return CalculateRetailPrice(upstream, rate, 0, 0)
}
func (s *Store) PullProducts(supplierID string) (interface{}, error) {
	p, e := s.catalogueProvider(supplierID)
	if e != nil {
		return nil, e
	}
	return p.GetProductList()
}

// GetProductDetail returns the supplier's current agent view for a mapped
// product. Callers should retain locally persisted prices as their fallback.
func (s *Store) GetProductDetail(supplierID string, upstreamProductID int) (*contracts.UpstreamProductDetail, error) {
	p, err := s.ProviderFor(supplierID)
	if err != nil {
		return nil, err
	}
	return p.GetProductDetail(upstreamProductID)
}

// GetOrderPage exposes optional provider purchase configuration without
// coupling the service layer to a concrete finance/cloud implementation.
func (s *Store) GetOrderPage(supplierID string, upstreamProductID int) (*contracts.OrderPage, error) {
	return s.GetOrderPageContext(context.Background(), supplierID, upstreamProductID)
}
func (s *Store) GetOrderPageContext(ctx context.Context, supplierID string, upstreamProductID int) (*contracts.OrderPage, error) {
	p, err := s.ProviderFor(supplierID)
	if err != nil {
		return nil, err
	}
	configurable, ok := p.(contracts.OptionalProvider)
	if !ok {
		return nil, fmt.Errorf("upstream provider %T does not support order-page configuration", p)
	}
	var page *contracts.OrderPage
	if scoped, ok := p.(interface {
		GetOrderPageContext(context.Context, int) (*contracts.OrderPage, error)
	}); ok {
		page, err = scoped.GetOrderPageContext(ctx, upstreamProductID)
	} else {
		page, err = configurable.GetOrderPage(upstreamProductID)
	}
	if err != nil {
		return nil, err
	}
	var mapping model.UpstreamProduct
	if s.isMemory() {
		s.mu.RLock()
		for _, candidate := range s.products {
			if candidate.SupplierID == supplierID && candidate.UpstreamProductID == upstreamProductID {
				mapping = candidate
				break
			}
		}
		s.mu.RUnlock()
		if mapping.ID == "" {
			return page, nil
		}
	} else if err := s.db.Where("supplier_id=? AND upstream_product_id=?", supplierID, upstreamProductID).Take(&mapping).Error; err != nil {
		return nil, err
	}
	supplier, err := s.GetSupplier(supplierID)
	if err != nil {
		return nil, err
	}
	return retailOrderPage(page, mapping, supplier.Rate)
}

// GetOrderPageByLocalProduct resolves the published local SKU to its supplier
// mapping before reusing the provider order-page cache. It never performs a
// catalogue pull and therefore also respects qkidc's single-product policy.
func (s *Store) GetOrderPageByLocalProduct(localProductID string) (*contracts.OrderPage, error) {
	mapping, err := s.findProductByLocalID(localProductID)
	if err != nil {
		return nil, err
	}
	return s.GetOrderPage(mapping.SupplierID, mapping.UpstreamProductID)
}
func (s *Store) AddProduct(in ProductInput) (model.UpstreamProduct, error) {
	if err := s.CheckSupplierCapability(in.SupplierID, "sales"); err != nil {
		return model.UpstreamProduct{}, err
	}
	// product.upstream_products.product_group_id is bigint unsigned. The
	// upstream catalogue does not require a local group, so use its explicit
	// sentinel value instead of passing an empty string to MySQL.
	if in.ProductGroupID == "" {
		in.ProductGroupID = in.GroupID
	}
	if in.ProductGroupID == "" {
		in.ProductGroupID = "0"
	}
	if err := s.validateLocalProductGroup(in.ProductGroupID); err != nil {
		return model.UpstreamProduct{}, err
	}
	supplier, e := s.GetSupplier(in.SupplierID)
	if e != nil {
		return model.UpstreamProduct{}, e
	}
	p, e := s.catalogueProvider(in.SupplierID)
	if e != nil {
		return model.UpstreamProduct{}, e
	}
	detail, e := p.GetProductDetail(in.UpstreamProductID)
	if e != nil {
		return model.UpstreamProduct{}, e
	}
	var page *contracts.OrderPage
	if optional, ok := p.(contracts.OptionalProvider); ok {
		page, _ = optional.GetOrderPage(in.UpstreamProductID)
	}
	if in.Name == "" {
		in.Name = detail.Name
	}
	if in.Description == "" {
		in.Description = detail.Description
	}
	if in.Mode == "" {
		in.Mode = "only_api"
	}
	if in.PriceBasis == "" {
		in.PriceBasis = "upstream"
	}
	// A package mapping prices one supplier package instead of the whole line, so the
	// cost basis is the package's own monthly list price.
	upstreamPrice := detail.Price
	packageMode := strings.TrimSpace(in.PackageKey) != ""
	if packageMode {
		upstreamPrice = in.PackagePrice
	}
	v := model.UpstreamProduct{PackageKey: strings.TrimSpace(in.PackageKey), SupplierID: in.SupplierID, UpstreamProductID: in.UpstreamProductID, Name: in.Name, Description: in.Description, ProductGroupID: in.ProductGroupID, ProfitType: in.ProfitType, ProfitValue: in.ProfitValue, RenewProfitType: in.RenewProfitType, RenewProfitValue: in.RenewProfitValue, UpgradeProfitType: in.UpgradeProfitType, UpgradeProfitValue: in.UpgradeProfitValue, AutoSetup: in.AutoSetup, Mode: in.Mode, PriceBasis: in.PriceBasis, UpstreamPrice: upstreamPrice, Price: CalculatePrice(upstreamPrice, supplier.Rate, in.ProfitType, in.ProfitValue), Cycle: detail.Cycle, PayType: detail.PayType}
	if s.isMemory() {
		s.mu.Lock()
		v.ID = id()
		v.CreatedAt = now()
		v.UpdatedAt = v.CreatedAt
		s.products[v.ID] = v
		s.mu.Unlock()
	} else if in.Mode == "sync" {
		if e := s.db.Transaction(func(tx *gorm.DB) error {
			if err := s.CheckSupplierCapabilityTx(context.Background(), tx, in.SupplierID, "sales"); err != nil {
				return err
			}
			var existing model.UpstreamProduct
			findErr := tx.Table(v.TableName()).Where("supplier_id = ? AND upstream_product_id = ? AND COALESCE(package_key,'') = ?", in.SupplierID, in.UpstreamProductID, v.PackageKey).First(&existing).Error
			if findErr == nil {
				v.ID = existing.ID
				v.ProductID = existing.ProductID
				v.CreatedAt = existing.CreatedAt
			} else if !errors.Is(findErr, gorm.ErrRecordNotFound) {
				return findErr
			}
			if e := ensurePublishedLocalProduct(tx, &v, detail, page); e != nil {
				return e
			}
			// A package mapping owns exactly one specification: the package it was
			// created from. A line mapping keeps publishing every package as one
			// specification of the single product.
			if packageMode {
				if e := s.savePackageSpec(tx, v.ProductID, in); e != nil {
					return e
				}
			} else if e := s.syncPackages(tx, in.SupplierID, in.UpstreamProductID, v.ProductID); e != nil {
				return e
			}
			if findErr == nil {
				return tx.Table(v.TableName()).Where("id = ?", v.ID).Save(&v).Error
			}
			return tx.Table(v.TableName()).Create(&v).Error
		}); e != nil {
			return model.UpstreamProduct{}, e
		}
	} else if e := s.db.Table(v.TableName()).Create(&v).Error; e != nil {
		return model.UpstreamProduct{}, e
	}
	return v, nil
}

// UpdateProduct preserves the mapped local SKU while allowing the complete
// ZJMF pricing policy to round-trip through the administration dialog.
func (s *Store) UpdateProduct(key string, in ProductInput) (model.UpstreamProduct, error) {
	v, err := s.findProduct(key)
	if err != nil {
		return v, err
	}
	if in.ProductGroupID == "" {
		in.ProductGroupID = in.GroupID
	}
	if in.ProductGroupID == "" {
		in.ProductGroupID = "0"
	}
	if err = s.validateLocalProductGroup(in.ProductGroupID); err != nil {
		return v, err
	}
	if in.PriceBasis == "" {
		in.PriceBasis = v.PriceBasis
	}
	if in.Name != "" {
		v.Name = in.Name
	}
	v.Description = in.Description
	v.ProductGroupID = in.ProductGroupID
	v.ProfitType = in.ProfitType
	v.ProfitValue = in.ProfitValue
	v.RenewProfitType = in.RenewProfitType
	v.RenewProfitValue = in.RenewProfitValue
	v.UpgradeProfitType = in.UpgradeProfitType
	v.UpgradeProfitValue = in.UpgradeProfitValue
	v.PriceBasis = in.PriceBasis
	v.AutoSetup = in.AutoSetup
	supplier, err := s.GetSupplier(v.SupplierID)
	if err != nil {
		return v, err
	}
	v.Price = CalculatePrice(v.UpstreamPrice, supplier.Rate, v.ProfitType, v.ProfitValue)
	if s.isMemory() {
		s.mu.Lock()
		v.UpdatedAt = now()
		s.products[key] = v
		s.mu.Unlock()
		return v, nil
	}
	if err = s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Table(v.TableName()).Where("id = ?", key).Save(&v).Error; err != nil {
			return err
		}
		if v.ProductID == "" || v.ProductID == "0" {
			return nil
		}
		updates := map[string]any{"group_id": v.ProductGroupID}
		if strings.TrimSpace(v.Name) != "" {
			updates["name"] = v.Name
		}
		if err := tx.Table((productdomain.Product{}).TableName()).Where("id = ?", v.ProductID).Updates(updates).Error; err != nil {
			return err
		}
		if strings.TrimSpace(v.Name) == "" {
			return nil
		}
		// A rename must reach the customer: the product list reads the local
		// product row and the instance list reads the instance snapshot, so both
		// are brought in line or the operator sees a stale name forever.
		return tx.Table("instance.instances").Where("product_id = ?", v.ProductID).Update("product_name", v.Name).Error
	}); err != nil {
		return v, err
	}
	return v, nil
}

func (s *Store) ConnectProducts(supplierID, groupID string, items []ProductInput) ([]model.UpstreamProduct, error) {
	if strings.TrimSpace(supplierID) == "" {
		return nil, fmt.Errorf("请选择供应商")
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("请选择要对接的上游商品")
	}
	if len(items) > 20 {
		return nil, fmt.Errorf("单次最多对接 20 个商品")
	}
	if groupID == "" {
		groupID = "0"
	}
	if err := s.validateLocalProductGroup(groupID); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.connectors[supplierID] {
		s.mu.Unlock()
		return nil, fmt.Errorf("该供应商正在执行商品对接，请稍候")
	}
	s.connectors[supplierID] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.connectors, supplierID)
		s.mu.Unlock()
	}()

	results := make([]model.UpstreamProduct, 0, len(items))
	for index, input := range items {
		if index > 0 {
			time.Sleep(2 * time.Second)
		}
		input.SupplierID = supplierID
		input.ProductGroupID = groupID
		input.Mode = "sync"
		product, err := s.AddProduct(input)
		if err != nil {
			return results, fmt.Errorf("对接上游商品 %d 失败：%w", input.UpstreamProductID, err)
		}
		results = append(results, product)
	}
	return results, nil
}

func (s *Store) validateLocalProductGroup(groupID string) error {
	if groupID == "" || groupID == "0" || s.isMemory() {
		return nil
	}
	id, err := strconv.ParseInt(groupID, 10, 64)
	if err != nil || id <= 0 {
		return fmt.Errorf("本地商品分组无效")
	}
	var group productdomain.ProductGroup
	if err := s.db.Table(group.TableName()).Where("id = ?", id).First(&group).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf("本地商品分组不存在")
	} else if err != nil {
		return err
	}
	if group.ParentID == 0 {
		return fmt.Errorf("请选择二级商品分组")
	}
	return nil
}
func (s *Store) ListProducts() (out []model.UpstreamProduct) {
	if s.isMemory() {
		s.mu.RLock()
		for _, v := range s.products {
			out = append(out, v)
		}
		s.mu.RUnlock()
		sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
		return
	}
	if s.db.Table((model.UpstreamProduct{}).TableName()).Order("created_at DESC").Find(&out).Error != nil {
		return nil
	}
	return
}
func (s *Store) findProduct(key string) (model.UpstreamProduct, error) {
	if s.isMemory() {
		s.mu.RLock()
		v, ok := s.products[key]
		s.mu.RUnlock()
		if !ok {
			return model.UpstreamProduct{}, fmt.Errorf("upstream product not found")
		}
		return v, nil
	}
	var v model.UpstreamProduct
	e := s.db.Table((model.UpstreamProduct{}).TableName()).Where("id = ?", key).First(&v).Error
	if e == gorm.ErrRecordNotFound {
		return model.UpstreamProduct{}, fmt.Errorf("upstream product not found")
	}
	return v, e
}
func (s *Store) SyncProduct(key string) error { _, err := s.SyncProductWithSummary(key); return err }

// syncPackages republishes the supplier's fixed packages as local specifications.
//
// A supplier catalogue is a list of prebuilt shapes (机型/CPU/内存), so the local
// product keeps one specification per package. Adapters that sell free CPU and memory
// combinations do not implement PackageProvider and keep the single-specification
// behaviour.
func (s *Store) syncPackages(tx *gorm.DB, supplierID string, upstreamProductID int, localProductID string) error {
	provider, err := s.ProviderFor(supplierID)
	if err != nil {
		return err
	}
	catalogue, ok := provider.(contracts.PackageProvider)
	if !ok {
		return nil
	}
	packages, err := catalogue.Packages(upstreamProductID)
	if err != nil {
		// A package refresh failure must not fail the whole sync: the catalogue row
		// itself is already published and the previous specifications stay valid.
		return nil
	}
	if len(packages) == 0 {
		return nil
	}
	productID, err := strconv.ParseInt(strings.TrimSpace(localProductID), 10, 64)
	if err != nil || productID <= 0 {
		return nil
	}
	return specification.SavePackages(tx, productID, packageSpecRows(packages))
}

// packageSpecRows maps supplier packages onto local specification rows. Kept pure so
// the mapping is testable without a database.
func packageSpecRows(packages []contracts.PackageSpec) []productdomain.ProductSpec {
	rows := make([]productdomain.ProductSpec, 0, len(packages))
	for index, spec := range packages {
		raw, err := json.Marshal(spec.Config)
		if err != nil {
			continue
		}
		rows = append(rows, productdomain.ProductSpec{
			Name:           spec.Name,
			VCPU:           spec.VCPU,
			Memory:         spec.Memory,
			ProcessorModel: spec.Model,
			PriceMode:      "upstream",
			Price:          spec.Price,
			Sort:           index,
			PackageKey:     spec.Key,
			UpstreamConfig: string(raw),
		})
	}
	return rows
}

// savePackageSpec gives a package mapping its single local specification, carrying the
// option values that package pins.
func (s *Store) savePackageSpec(tx *gorm.DB, localProductID string, in ProductInput) error {
	productID, err := strconv.ParseInt(strings.TrimSpace(localProductID), 10, 64)
	if err != nil || productID <= 0 {
		return nil
	}
	raw, err := json.Marshal(in.PackageConfig)
	if err != nil {
		return err
	}
	name := strings.TrimSpace(in.PackageName)
	if name == "" {
		name = strings.TrimSpace(in.Name)
	}
	spec := productdomain.ProductSpec{
		Name:           name,
		VCPU:           in.PackageVCPU,
		Memory:         in.PackageMemory,
		ProcessorModel: in.PackageModel,
		PriceMode:      "upstream",
		Price:          in.PackagePrice,
		PackageKey:     strings.TrimSpace(in.PackageKey),
		UpstreamConfig: string(raw),
	}
	return specification.SavePackages(tx, productID, []productdomain.ProductSpec{spec})
}

// ensureLineGroup returns (creating when needed) the second-level product group that
// holds one line's package products.
//
// The console renders a two-level category tree (一级 → 二级), so the line group must
// hang off a primary group. A connect may target a second-level group (the mapping page
// only offers those), which would place the line group at depth three, where the
// catalog never looks — that is why a package connect produced 107 invisible products.
// The selected group is therefore walked up to its primary ancestor first.
func (s *Store) ensureLineGroup(parentGroupID, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return parentGroupID, nil
	}
	parentID, _ := strconv.ParseInt(strings.TrimSpace(parentGroupID), 10, 64)
	for step := 0; step < 8 && parentID > 0; step++ {
		var current productdomain.ProductGroup
		if err := s.db.Table(current.TableName()).Where("id = ?", parentID).Take(&current).Error; err != nil {
			break
		}
		if current.ParentID <= 0 {
			break
		}
		parentID = current.ParentID
	}
	var existing productdomain.ProductGroup
	err := s.db.Table(existing.TableName()).Where("parent_id = ? AND name = ?", parentID, name).Take(&existing).Error
	if err == nil {
		return strconv.FormatInt(existing.ID, 10), nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return "", err
	}
	group := productdomain.ProductGroup{ParentID: parentID, Name: name, Status: 1}
	if err := s.db.Table(group.TableName()).Create(&group).Error; err != nil {
		return "", err
	}
	return strconv.FormatInt(group.ID, 10), nil
}

// ConnectPackages publishes one local product per supplier package, each under a
// second-level group named after the line. Only adapters that publish fixed packages
// take this path; everything else keeps the line-level connect.
func (s *Store) ConnectPackages(supplierID, groupID string, items []ProductInput) ([]model.UpstreamProduct, error) {
	if strings.TrimSpace(supplierID) == "" {
		return nil, fmt.Errorf("请选择供应商")
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("请选择要对接的上游商品")
	}
	provider, err := s.catalogueProvider(supplierID)
	if err != nil {
		return nil, err
	}
	catalogue, ok := provider.(contracts.PackageProvider)
	if !ok {
		return nil, fmt.Errorf("该供应商不支持按套餐对接")
	}
	results := make([]model.UpstreamProduct, 0, len(items))
	for _, item := range items {
		packages, err := catalogue.Packages(item.UpstreamProductID)
		if err != nil {
			return results, err
		}
		if len(packages) == 0 {
			return results, fmt.Errorf("该商品暂无可对接的套餐")
		}
		lineName := strings.TrimSpace(item.Name)
		if lineName == "" {
			if detail, detailErr := provider.GetProductDetail(item.UpstreamProductID); detailErr == nil && detail != nil {
				lineName = detail.Name
			}
		}
		lineGroup, err := s.ensureLineGroup(groupID, lineName)
		if err != nil {
			return results, err
		}
		for _, spec := range packages {
			input := ProductInput{
				SupplierID:        supplierID,
				UpstreamProductID: item.UpstreamProductID,
				Name:              strings.TrimSpace(lineName + " · " + spec.Name),
				GroupID:           lineGroup,
				ProductGroupID:    lineGroup,
				Mode:              "sync",
				PriceBasis:        "upstream",
				PackageKey:        spec.Key,
				PackageName:       spec.Name,
				PackagePrice:      spec.Price,
				PackageVCPU:       spec.VCPU,
				PackageMemory:     spec.Memory,
				PackageModel:      spec.Model,
				PackageConfig:     spec.Config,
			}
			created, err := s.AddProduct(input)
			if err != nil {
				return results, fmt.Errorf("对接套餐 %s 失败: %w", spec.Name, err)
			}
			results = append(results, created)
		}
	}
	return results, nil
}

func ensurePublishedLocalProduct(tx *gorm.DB, mapping *model.UpstreamProduct, detail *contracts.UpstreamProductDetail, pages ...*contracts.OrderPage) error {
	var page *contracts.OrderPage
	if len(pages) > 0 {
		page = pages[0]
	}
	saveSnapshot := func() error {
		localID, _ := strconv.ParseInt(mapping.ProductID, 10, 64)
		return specification.Save(tx, localID, specification.Capture(detail, page, mapping.Name, mapping.Price))
	}
	groupID, _ := strconv.ParseInt(mapping.ProductGroupID, 10, 64)
	var stock *int
	if detail.Stock >= 0 {
		stockValue := detail.Stock
		stock = &stockValue
	}
	description := mapping.Description
	if description == "" {
		description = detail.Description
	}
	name := strings.TrimSpace(mapping.Name)
	if name == "" {
		name = detail.Name
	}
	summaryRunes := []rune(strings.Join(strings.Fields(description), " "))
	if len(summaryRunes) > 255 {
		summaryRunes = summaryRunes[:255]
	}
	values := map[string]any{
		"group_id": groupID, "name": name, "module_type": detail.Type,
		"pay_type": 1, "stock": stock, "status": 1, "hidden": mapping.Hidden,
		"summary": string(summaryRunes), "description": description,
	}
	if localID, err := strconv.ParseInt(mapping.ProductID, 10, 64); err == nil && localID > 0 {
		var count int64
		if e := tx.Table((productdomain.Product{}).TableName()).Where("id = ?", localID).Count(&count).Error; e != nil {
			return e
		}
		if count > 0 {
			if err := tx.Table((productdomain.Product{}).TableName()).Where("id = ?", localID).Updates(values).Error; err != nil {
				return err
			}
			return saveSnapshot()
		}
	}
	local := productdomain.Product{
		GroupID: groupID, Name: name, ModuleType: detail.Type, PayType: 1,
		Stock: stock, Status: 1, Hidden: mapping.Hidden,
		Summary: string(summaryRunes), Description: description,
	}
	var maxSort *int
	if e := tx.Table(local.TableName()).Where("group_id = ?", groupID).Select("MAX(sort)").Scan(&maxSort).Error; e != nil {
		return e
	}
	if maxSort != nil {
		local.Sort = *maxSort + 1
	}
	if e := tx.Table(local.TableName()).Create(&local).Error; e != nil {
		return e
	}
	mapping.ProductID = strconv.FormatInt(local.ID, 10)
	return saveSnapshot()
}
