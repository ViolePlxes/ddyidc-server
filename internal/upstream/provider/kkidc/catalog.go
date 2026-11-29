package kkidc

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"ddyidc/internal/upstream/provider/contracts"
)

// Endpoints. Every path below is taken from the vendor documentation (page ids
// noted) or, where the documentation has no page, from the vendor's own 魔方
// plugin kky_ecs v1.3.3.
const (
	pathLines     = "/api/v1/region/enable_line_list"   // 5.2.1 (page 297)
	pathPlans     = "/api/v1/config/plan_list"          // 5.2.5 (page 377)
	pathImages    = "/api/v1/region/enable_mirror_list" // 5.2.3 (page 299)
	pathInventory = "/api/v1/region/inventory"          // 5.2.4 (page 338)
	pathQuote     = "/api/v1/query_price/buy"           // 5.3.1 (page 260)
)

// productBrand is the only name a customer ever sees for this catalogue. The
// supplier name must not appear in a product title, an option label or an order
// page, so the module publishes its own neutral category name; the administrator
// renames the local product when mapping it anyway.
const productBrand = "弹性云服务器"

// Option identities are part of the wire contract with the platform: an order
// snapshot stores the chosen value under the option ID and only that ID reaches
// procurement, so every ID must decode back to exactly one field. They are
// intentionally stable across releases; never reuse or renumber them.
const (
	optBill       = 201
	optZone       = 202
	optModel      = 203
	optCPU        = 204
	optMemory     = 205
	optNetType    = 206
	optBandwidth  = 207
	optProtect    = 208
	optSystemDisk = 209
	optDataDisk   = 210
	optImage      = 211
)

// optionFields maps an option ID to the purchase parameter it feeds. The field
// names the shared order page already recognises for resource sliders
// (memory / system_disk / data_disk / bandwidth) and for the image picker
// ("image").
var optionFields = map[int]string{
	optBill:       "bill_method",
	optZone:       "zone",
	optModel:      "cpu_model",
	optCPU:        "cpu",
	optMemory:     "memory",
	optNetType:    "net_type",
	optBandwidth:  "bandwidth",
	optProtect:    "protect",
	optSystemDisk: "system_disk",
	optDataDisk:   "data_disk",
	optImage:      "image",
}

// flexInt accepts both a JSON number and a quoted number. The vendor mixes the two
// across endpoints and versions.
type flexInt int

func (v *flexInt) UnmarshalJSON(raw []byte) error {
	text := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if text == "" || text == "null" {
		*v = 0
		return nil
	}
	n, err := strconv.Atoi(text)
	if err != nil {
		f, ferr := strconv.ParseFloat(text, 64)
		if ferr != nil {
			return fmt.Errorf("数值字段格式无效：%q", text)
		}
		n = int(f)
	}
	*v = flexInt(n)
	return nil
}

func (v flexInt) Int() int { return int(v) }

// flexFloat accepts both a JSON number and a quoted number.
type flexFloat float64

func (v *flexFloat) UnmarshalJSON(raw []byte) error {
	text := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if text == "" || text == "null" {
		*v = 0
		return nil
	}
	f, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return fmt.Errorf("数值字段格式无效：%q", text)
	}
	*v = flexFloat(f)
	return nil
}

func (v flexFloat) Float() float64 { return float64(v) }

type lineEntry struct {
	ID   flexInt `json:"id"`
	Name string  `json:"name"`
}

type planRuleRefs struct {
	NetworkRule   string `json:"network_rule"`
	BandwidthRule string `json:"bandwidth_rule"`
	TrafficRule   string `json:"traffic_rule"`
	DiskRule      string `json:"disk_rule"`
	ProtectRule   string `json:"protect_rule"`
}

type planEntry struct {
	OptionRefs            planRuleRefs `json:"option_refs"`
	LineName              string       `json:"line_name"`
	AvailableZoneName     string       `json:"available_zone_name"`
	CPUModelName          string       `json:"cpu_model_name"`
	NetTypeName           string       `json:"net_type_name"`
	BillMethodText        string       `json:"bill_method_text"`
	SystemDiskType        string       `json:"system_disk_type"`
	ProductType           flexInt      `json:"product_type"`
	LineID                flexInt      `json:"line_id"`
	AvailableZoneID       flexInt      `json:"available_zone_id"`
	CPUModelID            flexInt      `json:"cpu_model_id"`
	CPU                   flexInt      `json:"cpu"`
	Memory                flexInt      `json:"memory"`
	NetTypeID             flexInt      `json:"net_type_id"`
	BillMethod            flexInt      `json:"bill_method"`
	SystemDiskDefaultSize flexInt      `json:"system_disk_default_size"`
	DefaultBandwidth      flexInt      `json:"default_bandwidth"`
	DefaultProtect        flexInt      `json:"default_protect"`
	BasePrice             flexFloat    `json:"base_price"`
	IsSellout             flexInt      `json:"is_sellout"`
}

// planKey is the plan identity. Lines 5 and 7 publish exact duplicate rows, which
// collapse here instead of rendering twice.
type planKey struct {
	Zone, Model, CPU, Memory, NetType, BillMethod int
}

func (p planEntry) key() planKey {
	return planKey{
		Zone:       p.AvailableZoneID.Int(),
		Model:      p.CPUModelID.Int(),
		CPU:        p.CPU.Int(),
		Memory:     p.Memory.Int(),
		NetType:    p.NetTypeID.Int(),
		BillMethod: p.BillMethod.Int(),
	}
}

func (p planEntry) sellout() bool { return p.IsSellout.Int() == 1 }

type bandwidthTier struct {
	StartSize       flexInt   `json:"start_size"`
	EndSize         flexInt   `json:"end_size"`
	Increments      flexInt   `json:"increments"`
	IncrementsPrice flexFloat `json:"increments_price"`
}

type bandwidthRule struct {
	TierRules              []bandwidthTier `json:"tier_rules"`
	DefaultSize            flexInt         `json:"default_size"`
	MaxSize                flexInt         `json:"max_size"`
	DefaultPrice           flexFloat       `json:"default_price"`
	DefaultIncrements      flexInt         `json:"default_increments"`
	DefaultIncrementsPrice flexFloat       `json:"default_increments_price"`
}

type trafficRule struct {
	DefaultBandwidth   flexInt   `json:"default_bandwidth"`
	BandwidthMax       flexInt   `json:"bandwidth_max"`
	DefaultFreePackage flexInt   `json:"default_free_package"`
	TrafficPrice       flexFloat `json:"traffic_price"`
	TrafficPriceSize   flexInt   `json:"traffic_price_size"`
}

type diskRule struct {
	DiskProperty    flexInt   `json:"disk_property"`
	DiskType        string    `json:"disk_type"`
	DiskTypeName    string    `json:"disk_type_name"`
	DefaultSize     flexInt   `json:"default_size"`
	DefaultPrice    flexFloat `json:"default_price"`
	MaxSize         flexInt   `json:"max_size"`
	Increments      flexInt   `json:"increments"`
	IncrementsPrice flexFloat `json:"increments_price"`
	MaxNum          flexInt   `json:"max_num"`
}

type protectRule struct {
	Protect flexInt   `json:"protect"`
	Price   flexFloat `json:"price"`
}

type networkRule struct {
	VPCCanUse    flexInt   `json:"vpc_can_use"`
	IPPriceDelta flexFloat `json:"ip_price_delta"`
}

type planOptions struct {
	NetworkRules   map[string]networkRule   `json:"network_rules"`
	BandwidthRules map[string]bandwidthRule `json:"bandwidth_rules"`
	TrafficRules   map[string]trafficRule   `json:"traffic_rules"`
	DiskRules      map[string][]diskRule    `json:"disk_rules"`
	ProtectRules   map[string][]protectRule `json:"protect_rules"`
}

type planListData struct {
	Plans   []planEntry `json:"plans"`
	Options planOptions `json:"options"`
}

type imageVersion struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	ExcludeLine []flexInt `json:"exclude_line"`
}

type imageGroup struct {
	Name     string         `json:"name"`
	Children []imageVersion `json:"children"`
}

// linePlans reads the only configuration source this module trusts. The vendor's
// line_config_list returns different system-disk bounds than plan_list, so the
// platform deliberately takes every spec, bound and default from plan_list.
func (p *Provider) linePlans(ctx context.Context, lineID int) (*planListData, error) {
	if lineID <= 0 {
		return nil, errors.New("商品编号无效")
	}
	params := map[string]string{}
	putInt(params, "line_id", lineID)
	putInt(params, "include_sell_out", 1)
	var data planListData
	if err := p.call(ctx, pathPlans, params, &data); err != nil {
		return nil, err
	}
	if len(data.Plans) == 0 {
		return nil, errors.New("暂未获取到该商品的套餐配置，请稍后重试")
	}
	return &data, nil
}

func (p *Provider) lines(ctx context.Context) ([]lineEntry, error) {
	var out []lineEntry
	if err := p.call(ctx, pathLines, map[string]string{}, &out); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("暂未获取到可售区域，暂时无法销售")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID.Int() < out[j].ID.Int() })
	return out, nil
}

// usableImages keeps the versions the vendor did not exclude for this line. The
// endpoint returns the same versions for every line and marks exclusions per
// version, so a line that excludes a version still receives it in the payload; the
// filter must happen here (line 4 excludes CentOS 6.9, line 1 excludes OpenClaw).
func usableImages(group imageGroup, lineID int) []imageVersion {
	out := make([]imageVersion, 0, len(group.Children))
	for _, version := range group.Children {
		excluded := false
		for _, line := range version.ExcludeLine {
			if line.Int() == lineID {
				excluded = true
				break
			}
		}
		if excluded || strings.TrimSpace(version.ID) == "" {
			continue
		}
		out = append(out, version)
	}
	return out
}

// lineImages returns the picker groups plus an index from the numeric option value
// back to the vendor version. Vendor mirror IDs are four digit strings ("0015"),
// globally unique and stable, so they double as the option value and an order
// snapshot never drifts.
func (p *Provider) lineImages(ctx context.Context, lineID int) ([]contracts.ImageGroup, map[int]imageVersion, error) {
	params := map[string]string{"mirror_type": "1"}
	putInt(params, "line_id", lineID)
	var groups []imageGroup
	if err := p.call(ctx, pathImages, params, &groups); err != nil {
		return nil, nil, err
	}
	index := map[int]imageVersion{}
	out := make([]contracts.ImageGroup, 0, len(groups))
	// Linux families first: the default image is the first version of the first
	// group, and the cheapest plans are 1C1G, which the vendor refuses to run
	// Windows on ("所选实例内存＜4G，无法稳定运行Windows", observed on a real 1C1G
	// purchase attempt). A Windows-first order would make every default order fail.
	order := []string{"Ubuntu", "Debian", "CentOS", "Rocky", "OpenClaw", "Windows"}
	for _, group := range groups {
		name := strings.TrimSpace(group.Name)
		if name == "" {
			name = "其他"
		}
		versions := usableImages(group, lineID)
		sort.Slice(versions, func(i, j int) bool { return versions[i].ID < versions[j].ID })
		children := make([]contracts.ConfigOptionValue, 0, len(versions))
		for _, version := range versions {
			id := imageOptionID(version.ID)
			if id <= 0 {
				continue
			}
			if _, exists := index[id]; exists {
				continue
			}
			index[id] = version
			children = append(children, contracts.ConfigOptionValue{ID: id, Name: version.Name})
		}
		if len(children) == 0 {
			continue
		}
		out = append(out, contracts.ImageGroup{Name: name, Child: children})
	}
	// Keep the familiar family order first, then anything unrecognised.
	sort.SliceStable(out, func(i, j int) bool {
		return imageGroupRank(out[i].Name, order) < imageGroupRank(out[j].Name, order)
	})
	if len(index) == 0 {
		return nil, nil, errors.New("暂未获取到该商品可用的操作系统")
	}
	return out, index, nil
}

func imageGroupRank(name string, order []string) int {
	for index, candidate := range order {
		if candidate == name {
			return index
		}
	}
	return len(order)
}

// imageOptionID turns the vendor mirror ID into the option value. IDs are numeric
// strings; anything else is refused rather than guessed, because a wrong image id
// reaches a charged reinstall.
func imageOptionID(raw string) int {
	id, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

func flatImages(groups []contracts.ImageGroup) []contracts.ConfigOptionValue {
	out := []contracts.ConfigOptionValue{}
	for _, group := range groups {
		out = append(out, group.Child...)
	}
	return out
}

// referencePlan is the cheapest configuration the line sells. It feeds the "from"
// price, the order-page defaults and the cycle prices; it never becomes the price
// of a real order, because every order is re-quoted.
func referencePlan(plans []planEntry) (planEntry, bool) {
	var best planEntry
	found := false
	for _, plan := range plans {
		if plan.sellout() {
			continue
		}
		if !found {
			best, found = plan, true
			continue
		}
		cheaper := plan.BasePrice.Float() < best.BasePrice.Float()
		sameButSmaller := plan.BasePrice.Float() == best.BasePrice.Float() &&
			plan.CPU.Int()+plan.Memory.Int() < best.CPU.Int()+best.Memory.Int()
		if cheaper || sameButSmaller {
			best = plan
		}
	}
	return best, found
}

func uniqueInts(values []int) []int {
	sort.Ints(values)
	out := values[:0]
	for index, value := range values {
		if index == 0 || value != out[len(out)-1] {
			out = append(out, value)
		}
	}
	return out
}

func intSet(values []int) map[int]bool {
	set := make(map[int]bool, len(values))
	for _, value := range values {
		set[value] = true
	}
	return set
}

func catalogueName(line lineEntry) string {
	name := strings.TrimSpace(line.Name)
	if name == "" {
		name = "线路 " + strconv.Itoa(line.ID.Int())
	}
	return productBrand + " · " + name
}

// GetProductList publishes one product per line, which is the only stable
// identifier the vendor offers for a region. The price is the cheapest plan the
// line sells, i.e. the "起价" the catalogue shows.
func (p *Provider) GetProductList() ([]contracts.UpstreamProduct, error) {
	ctx, cancel := p.withTimeout()
	defer cancel()
	lines, err := p.lines(ctx)
	if err != nil {
		return nil, err
	}
	products := make([]contracts.UpstreamProduct, 0, len(lines))
	var firstErr error
	for _, line := range lines {
		lineID := line.ID.Int()
		if lineID <= 0 {
			continue
		}
		plans, planErr := p.linePlans(ctx, lineID)
		if planErr != nil {
			if firstErr == nil {
				firstErr = planErr
			}
			continue
		}
		reference, ok := referencePlan(plans.Plans)
		if !ok {
			if firstErr == nil {
				firstErr = errors.New("暂未获取到在售套餐")
			}
			continue
		}
		products = append(products, contracts.UpstreamProduct{
			ID:           lineID,
			Name:         catalogueName(line),
			Description:  strings.TrimSpace(reference.AvailableZoneName),
			Price:        reference.BasePrice.Float(),
			Cycle:        "monthly",
			PayType:      "prepaid",
			Type:         "cloud",
			CurrencyCode: "CNY",
			// The vendor publishes no per-line stock figure for elastic capacity.
			Stock: -1,
		})
	}
	if len(products) == 0 {
		if firstErr != nil {
			return nil, firstErr
		}
		return nil, errors.New("暂未获取到可售区域")
	}
	return products, nil
}

func (p *Provider) GetProductDetail(id int) (*contracts.UpstreamProductDetail, error) {
	ctx, cancel := p.withTimeout()
	defer cancel()
	plans, err := p.linePlans(ctx, id)
	if err != nil {
		return nil, err
	}
	reference, ok := referencePlan(plans.Plans)
	if !ok {
		return nil, contracts.ErrProductUnavailable
	}
	options, err := p.configOptions(plans, reference)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(reference.LineName)
	if name == "" {
		name = "线路 " + strconv.Itoa(id)
	}
	return &contracts.UpstreamProductDetail{
		UpstreamProduct: contracts.UpstreamProduct{
			ID: id, Name: productBrand + " · " + name,
			Price: reference.BasePrice.Float(), Cycle: "monthly", PayType: "prepaid",
			Type: "cloud", CurrencyCode: "CNY", Stock: -1,
		},
		Config:           map[string]string{"line": strconv.Itoa(id)},
		HasConfigOptions: true,
		ConfigOptions:    options,
	}, nil
}

// GetProductResource reports whether the line still sells anything. The vendor
// ships no downloadable resource for a cloud line, so the answer is stock-like
// information rather than a file.
func (p *Provider) GetProductResource(id int) (*contracts.ProductResource, error) {
	ctx, cancel := p.withTimeout()
	defer cancel()
	params := map[string]string{}
	putInt(params, "line_id", id)
	var data []struct {
		LineName  string  `json:"line_name"`
		IsSellout flexInt `json:"is_sellout"`
		CPUModels []struct {
			Name      string  `json:"cpu_model_name"`
			IsSellout flexInt `json:"is_sellout"`
		} `json:"cpu_model_list"`
	}
	if err := p.call(ctx, pathInventory, params, &data); err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return nil, contracts.ErrProductUnavailable
	}
	if data[0].IsSellout.Int() == 1 {
		return &contracts.ProductResource{Name: strings.TrimSpace(data[0].LineName), Version: "已售罄"}, nil
	}
	return &contracts.ProductResource{Name: strings.TrimSpace(data[0].LineName), Version: "在售"}, nil
}

// configOptions is the provider-neutral ordering schema for one line. Prices are
// deliberately left unknown: the vendor prices a whole configuration, so only
// Quote may state an amount.
func (p *Provider) configOptions(plans *planListData, reference planEntry) ([]contracts.ConfigOption, error) {
	unknown := false
	selectOption := func(id int, field, name string, required bool, values []contracts.ConfigOptionValue, def string) contracts.ConfigOption {
		option := contracts.ConfigOption{ID: id, Name: name, Field: field, OptionType: "select", Required: required, Default: def, Options: values}
		for index := range option.Options {
			option.Options[index].PriceKnown = &unknown
		}
		return option
	}
	qtyOption := func(id int, field, name string, min, max, step float64, def string) contracts.ConfigOption {
		// Options must serialise as [] and never as null: the order page treats
		// every choice list as an array.
		return contracts.ConfigOption{ID: id, Name: name, Field: field, OptionType: "qty", Min: min, Max: max, Step: step, Default: def, Options: []contracts.ConfigOptionValue{}}
	}
	value := func(id int, name string) contracts.ConfigOptionValue {
		return contracts.ConfigOptionValue{ID: id, Name: name, PriceKnown: &unknown}
	}

	var zones, models, cpus, memories, netTypes, bills []int
	zoneNames := map[int]string{}
	modelNames := map[int]string{}
	netTypeNames := map[int]string{}
	billNames := map[int]string{}
	seen := map[planKey]bool{}
	protectValues := []int{}
	bwMin, bwMax, bwStep := 0, 0, 0
	sysMin, sysMax, sysStep := 0, 0, 0
	dataMax, dataStep := 0, 0
	for _, plan := range plans.Plans {
		key := plan.key()
		if seen[key] {
			continue
		}
		seen[key] = true
		zones = append(zones, key.Zone)
		zoneNames[key.Zone] = plan.AvailableZoneName
		models = append(models, key.Model)
		modelNames[key.Model] = plan.CPUModelName
		cpus = append(cpus, key.CPU)
		memories = append(memories, key.Memory)
		netTypes = append(netTypes, key.NetType)
		netTypeNames[key.NetType] = plan.NetTypeName
		bills = append(bills, key.BillMethod)
		billNames[key.BillMethod] = plan.BillMethodText

		if rule, ok := plans.Options.BandwidthRules[plan.OptionRefs.BandwidthRule]; ok {
			if bwMin == 0 || rule.DefaultSize.Int() < bwMin {
				bwMin = rule.DefaultSize.Int()
			}
			if rule.MaxSize.Int() > bwMax {
				bwMax = rule.MaxSize.Int()
			}
			if step := rule.DefaultIncrements.Int(); step > 0 && (bwStep == 0 || step < bwStep) {
				bwStep = step
			}
		}
		if rule, ok := plans.Options.TrafficRules[plan.OptionRefs.TrafficRule]; ok {
			if bwMin == 0 || rule.DefaultBandwidth.Int() < bwMin {
				bwMin = rule.DefaultBandwidth.Int()
			}
			if rule.BandwidthMax.Int() > bwMax {
				bwMax = rule.BandwidthMax.Int()
			}
			bwStep = 1
		}
		for _, rule := range plans.Options.ProtectRules[plan.OptionRefs.ProtectRule] {
			protectValues = append(protectValues, rule.Protect.Int())
		}
		for _, rule := range plans.Options.DiskRules[plan.OptionRefs.DiskRule] {
			step := rule.Increments.Int()
			switch rule.DiskProperty.Int() {
			case 1:
				if sysMin == 0 || rule.DefaultSize.Int() < sysMin {
					sysMin = rule.DefaultSize.Int()
				}
				if rule.MaxSize.Int() > sysMax {
					sysMax = rule.MaxSize.Int()
				}
				if step > 0 && (sysStep == 0 || step < sysStep) {
					sysStep = step
				}
			case 2:
				if rule.MaxSize.Int() > dataMax {
					dataMax = rule.MaxSize.Int()
				}
				if step > 0 && (dataStep == 0 || step < dataStep) {
					dataStep = step
				}
			}
		}
	}
	zones = uniqueInts(zones)
	models = uniqueInts(models)
	cpus = uniqueInts(cpus)
	memories = uniqueInts(memories)
	netTypes = uniqueInts(netTypes)
	bills = uniqueInts(bills)
	protectValues = uniqueInts(protectValues)
	if len(zones) == 0 || len(models) == 0 || len(cpus) == 0 || len(memories) == 0 {
		return nil, errors.New("暂未获取到可用的规格配置")
	}
	if bwMin <= 0 || bwMax < bwMin {
		bwMin, bwMax, bwStep = 1, 1000, 1
	}
	if bwStep <= 0 {
		bwStep = 1
	}
	if sysMin <= 0 {
		sysMin = 30
	}
	if sysMax < sysMin {
		sysMax = sysMin
	}
	if sysStep <= 0 {
		sysStep = 10
	}
	if dataStep <= 0 {
		dataStep = 10
	}

	options := []contracts.ConfigOption{}
	if len(bills) > 1 {
		values := make([]contracts.ConfigOptionValue, 0, len(bills))
		for _, id := range bills {
			name := billNames[id]
			if strings.TrimSpace(name) == "" {
				name = map[int]string{1: "固定带宽", 2: "按量计费"}[id]
			}
			values = append(values, value(id, name))
		}
		options = append(options, selectOption(optBill, "bill_method", "计费方式", true, values, strconv.Itoa(reference.BillMethod.Int())))
	}
	zoneValues := make([]contracts.ConfigOptionValue, 0, len(zones))
	for _, id := range zones {
		zoneValues = append(zoneValues, value(id, zoneNames[id]))
	}
	modelValues := make([]contracts.ConfigOptionValue, 0, len(models))
	for _, id := range models {
		modelValues = append(modelValues, value(id, modelNames[id]))
	}
	cpuValues := make([]contracts.ConfigOptionValue, 0, len(cpus))
	for _, cores := range cpus {
		cpuValues = append(cpuValues, value(cores, strconv.Itoa(cores)+" 核"))
	}
	memoryValues := make([]contracts.ConfigOptionValue, 0, len(memories))
	for _, size := range memories {
		memoryValues = append(memoryValues, value(size, strconv.Itoa(size)+" G"))
	}
	netValues := make([]contracts.ConfigOptionValue, 0, len(netTypes))
	for _, id := range netTypes {
		netValues = append(netValues, value(id, netTypeNames[id]))
	}
	options = append(options,
		selectOption(optZone, "zone", "可用区", true, zoneValues, strconv.Itoa(reference.AvailableZoneID.Int())),
		selectOption(optModel, "cpu_model", "机型", true, modelValues, strconv.Itoa(reference.CPUModelID.Int())),
		selectOption(optCPU, "cpu", "CPU", true, cpuValues, strconv.Itoa(reference.CPU.Int())),
		selectOption(optMemory, "memory", "内存", true, memoryValues, strconv.Itoa(reference.Memory.Int())),
		selectOption(optNetType, "net_type", "网络类型", true, netValues, strconv.Itoa(reference.NetTypeID.Int())),
		qtyOption(optBandwidth, "bandwidth", "带宽（M）", float64(bwMin), float64(bwMax), float64(bwStep), strconv.Itoa(reference.DefaultBandwidth.Int())),
	)
	// A line whose only protection tier is zero sells every machine without DDoS
	// protection, so the picker is omitted and the vendor default is sent.
	if len(protectValues) > 0 && !(len(protectValues) == 1 && protectValues[0] == 0) {
		protectOptions := make([]contracts.ConfigOptionValue, 0, len(protectValues))
		for _, size := range protectValues {
			protectOptions = append(protectOptions, value(size, strconv.Itoa(size)+" G"))
		}
		def := reference.DefaultProtect.Int()
		if !intSet(protectValues)[def] {
			def = protectValues[0]
		}
		options = append(options, selectOption(optProtect, "protect", "DDoS 防护", true, protectOptions, strconv.Itoa(def)))
	}
	options = append(options, qtyOption(optSystemDisk, "system_disk", "系统盘（G）", float64(sysMin), float64(sysMax), float64(sysStep), strconv.Itoa(reference.SystemDiskDefaultSize.Int())))
	if dataMax > 0 {
		// 0 means "no data disk"; a chosen size is validated against the vendor's
		// disk rule during selection.
		options = append(options, qtyOption(optDataDisk, "data_disk", "数据盘（G）", 0, float64(dataMax), float64(dataStep), "0"))
	}
	return options, nil
}

// OrderPage adds the image picker and the four cycles the platform can sell. Cycle
// prices come from the cheapest configuration of the line; the customer's own
// configuration is re-quoted before any charge.
func (p *Provider) GetOrderPage(productID int) (*contracts.OrderPage, error) {
	ctx, cancel := p.withTimeout()
	defer cancel()
	plans, err := p.linePlans(ctx, productID)
	if err != nil {
		return nil, err
	}
	reference, ok := referencePlan(plans.Plans)
	if !ok {
		return nil, contracts.ErrProductUnavailable
	}
	options, err := p.configOptions(plans, reference)
	if err != nil {
		return nil, err
	}
	groups, index, err := p.lineImages(ctx, productID)
	if err != nil {
		return nil, err
	}
	defaultImage := defaultImageID(groups)
	options = append(options, contracts.ConfigOption{
		ID: optImage, Name: "操作系统", Field: "image", OptionType: "select", Required: true,
		Default: strconv.Itoa(defaultImage),
		Options: flatImages(groups),
	})

	// The reference selection is what the cycle prices are quoted for: the
	// cheapest configuration of the line, with the vendor's own defaults.
	base, err := p.selectionFromValues(plans, reference, map[string]string{
		strconv.Itoa(optBill):       strconv.Itoa(reference.BillMethod.Int()),
		strconv.Itoa(optZone):       strconv.Itoa(reference.AvailableZoneID.Int()),
		strconv.Itoa(optModel):      strconv.Itoa(reference.CPUModelID.Int()),
		strconv.Itoa(optCPU):        strconv.Itoa(reference.CPU.Int()),
		strconv.Itoa(optMemory):     strconv.Itoa(reference.Memory.Int()),
		strconv.Itoa(optNetType):    strconv.Itoa(reference.NetTypeID.Int()),
		strconv.Itoa(optBandwidth):  strconv.Itoa(reference.DefaultBandwidth.Int()),
		strconv.Itoa(optSystemDisk): strconv.Itoa(reference.SystemDiskDefaultSize.Int()),
		strconv.Itoa(optImage):      strconv.Itoa(defaultImage),
	}, index)
	if err != nil {
		return nil, err
	}
	cycles := []contracts.CycleItem{}
	for _, cycle := range billingCycles {
		price, quoteErr := p.quoteMonths(ctx, base, cycle.Months)
		if quoteErr != nil {
			continue
		}
		cycles = append(cycles, contracts.CycleItem{Billingcycle: cycle.Key, Label: cycle.Label, Price: price})
	}
	if len(cycles) == 0 {
		return nil, errors.New("暂未获取到可用报价，暂时无法上架")
	}
	zones := []contracts.ConfigOptionValue{}
	seenZone := map[int]bool{}
	for _, plan := range plans.Plans {
		id := plan.AvailableZoneID.Int()
		if seenZone[id] {
			continue
		}
		seenZone[id] = true
		zones = append(zones, contracts.ConfigOptionValue{ID: id, Name: plan.AvailableZoneName})
	}
	sort.Slice(zones, func(i, j int) bool { return zones[i].ID < zones[j].ID })
	name := strings.TrimSpace(reference.LineName)
	if name == "" {
		name = "线路 " + strconv.Itoa(productID)
	}
	return &contracts.OrderPage{
		Product: contracts.UpstreamProduct{
			ID: productID, Name: productBrand + " · " + name,
			Price: cycles[0].Price, Cycle: "monthly", PayType: "prepaid", Type: "cloud",
			CurrencyCode: "CNY", Stock: -1,
		},
		DataCenters:   zones,
		Images:        flatImages(groups),
		ImageGroups:   groups,
		ConfigOptions: options,
		Cycles:        cycles,
		// Only classic networking is sold through this adapter: the VPC path needs
		// a network and subnet selection the generic order page cannot express.
		NetworkTypes: []contracts.ConfigOptionValue{{ID: 1, Name: "经典网络"}},
	}, nil
}

// defaultImageID is the picker's initial selection: the first version of the
// first non-Windows group. A 1C1G plan cannot run Windows, so a Windows default
// would make the cheapest configuration unsellable.
func defaultImageID(groups []contracts.ImageGroup) int {
	for _, group := range groups {
		if isWindowsImage(imageVersion{Name: group.Name}) {
			continue
		}
		if len(group.Child) > 0 {
			return group.Child[0].ID
		}
	}
	for _, group := range groups {
		if len(group.Child) > 0 {
			return group.Child[0].ID
		}
	}
	return 0
}

// isWindowsImage reports whether the version is a Windows image. The vendor names
// them "Windows_Server_2019_x64" and groups them under "Windows".
func isWindowsImage(version imageVersion) bool {
	return strings.Contains(strings.ToLower(version.Name), "windows")
}
