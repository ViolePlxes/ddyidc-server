package kkidc

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

// The platform sells four prepaid cycles (see upstream/service/quote.go). The
// vendor additionally accepts 2, 4, 5, 7, 8, 9, 24 and 36 months; those become
// sellable the day the platform's cycle vocabulary grows, not before.
type billingCycle struct {
	Key    string
	Label  string
	Months int
}

var billingCycles = []billingCycle{
	{"monthly", "月付", 1},
	{"quarterly", "季付", 3},
	{"semiannually", "半年付", 6},
	{"annually", "年付", 12},
}

func cycleMonths(key string) (int, bool) {
	for _, cycle := range billingCycles {
		if cycle.Key == key {
			return cycle.Months, true
		}
	}
	return 0, false
}

func monthsCycle(months int) (string, bool) {
	for _, cycle := range billingCycles {
		if cycle.Months == months {
			return cycle.Key, true
		}
	}
	return "", false
}

// vendorMonths is the set the vendor documents for months on buy/renew.
func vendorMonths(months int) bool {
	if months >= 1 && months <= 9 {
		return true
	}
	return months == 12 || months == 24 || months == 36
}

type limits struct {
	Min  int
	Max  int
	Step int
}

func (l limits) allows(value int) bool {
	if value < l.Min || value > l.Max {
		return false
	}
	if l.Step <= 0 {
		return true
	}
	return (value-l.Min)%l.Step == 0
}

// selection is one fully resolved order line: the plan that will be bought plus
// every bound needed to validate the customer's configuration before a charge.
type selection struct {
	plan           planEntry
	bandwidth      limits
	protectAllowed []int
	systemDisk     limits
	dataDisk       limits
	hasDataDisk    bool
	image          imageVersion
	// values is the normalized order snapshot, kept because the system disk and
	// the data disk are JSON fields that must be re-rendered for the wire.
	values map[string]string
}

func optionInt(values map[string]string, id, fallback int) int {
	raw, ok := values[strconv.Itoa(id)]
	if !ok {
		return fallback
	}
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return fallback
	}
	return n
}

// specOf resolves the chosen specification. The order page publishes one picker per
// model (id = optSpecBase+model, value = cpu*1000+memory); an order snapshot written
// before that change still carries the separate CPU and memory options.
func specOf(values map[string]string, model int, reference planEntry) (int, int) {
	if raw, ok := values[strconv.Itoa(specOptionID(model))]; ok {
		if value, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && value > 0 {
			if cpu, memory := decodeSpecValue(value); cpu > 0 && memory > 0 {
				return cpu, memory
			}
		}
	}
	return optionInt(values, optCPU, reference.CPU.Int()), optionInt(values, optMemory, reference.Memory.Int())
}

// cacheKey identifies one priced configuration so the order page can reuse a cycle
// price for a few seconds. Quote itself never reads it.
func (s selection) cacheKey() string {
	parts := []string{
		strconv.Itoa(s.plan.LineID.Int()),
		strconv.Itoa(s.plan.CPUModelID.Int()),
		strconv.Itoa(s.plan.CPU.Int()),
		strconv.Itoa(s.plan.Memory.Int()),
		strconv.Itoa(s.plan.BillMethod.Int()),
		strconv.Itoa(s.plan.AvailableZoneID.Int()),
		strconv.Itoa(s.plan.NetTypeID.Int()),
		strconv.Itoa(optionInt(s.values, optBandwidth, s.plan.DefaultBandwidth.Int())),
		strconv.Itoa(optionInt(s.values, optProtect, s.plan.DefaultProtect.Int())),
		strconv.Itoa(optionInt(s.values, optSystemDisk, s.plan.SystemDiskDefaultSize.Int())),
		strconv.Itoa(optionInt(s.values, optDataDisk, 0)),
		strings.TrimSpace(s.image.ID),
	}
	return strings.Join(parts, ",")
}

// selectionFromValues decodes the order snapshot (option ID -> value) into the
// vendor parameters. Unknown or out-of-range values are refused rather than
// silently replaced, because a wrong specification would still be charged.
func (p *Provider) selectionFromValues(plans *planListData, reference planEntry, values map[string]string, images map[int]imageVersion) (selection, error) {
	out := selection{plan: reference, values: values}
	for rawID := range values {
		id, err := strconv.Atoi(strings.TrimSpace(rawID))
		if err != nil {
			return out, errors.New("包含未知配置项")
		}
		if _, ok := optionFields[id]; ok {
			continue
		}
		if isSpecOptionID(id) || isBandwidthOptionID(id) {
			continue
		}
		return out, errors.New("包含未知配置项")
	}
	model := optionInt(values, optModel, reference.CPUModelID.Int())
	// A specification picker that belongs to another model means the caller priced
	// one shape and would buy another; refuse instead of silently using the default
	// of the selected model (which is how a 16C24G request could have been charged
	// as 1C1G).
	for rawID, rawValue := range values {
		id, err := strconv.Atoi(strings.TrimSpace(rawID))
		if err != nil || !isSpecOptionID(id) || strings.TrimSpace(rawValue) == "" {
			continue
		}
		if id != specOptionID(model) {
			return out, errors.New("配置项与所选机型不匹配，请重新选择")
		}
	}
	key := planKey{
		BillMethod: optionInt(values, optBill, reference.BillMethod.Int()),
		Zone:       optionInt(values, optZone, reference.AvailableZoneID.Int()),
		Model:      optionInt(values, optModel, reference.CPUModelID.Int()),
		NetType:    optionInt(values, optNetType, reference.NetTypeID.Int()),
	}
	key.CPU, key.Memory = specOf(values, key.Model, reference)
	matched := false
	for _, plan := range plans.Plans {
		if plan.key() != key {
			continue
		}
		if plan.sellout() {
			return out, errors.New("所选规格已售罄，请选择其他配置")
		}
		out.plan = plan
		matched = true
		break
	}
	if !matched {
		return out, errors.New("该线路不支持所选机型、CPU、内存与网络类型的组合，请重新选择")
	}
	if out.plan.BillMethod.Int() == 2 {
		rule, ok := plans.Options.TrafficRules[out.plan.OptionRefs.TrafficRule]
		if !ok {
			return out, errors.New("暂未获取到该规格的计费规则，请稍后重试")
		}
		out.bandwidth = limits{Min: rule.DefaultBandwidth.Int(), Max: rule.BandwidthMax.Int(), Step: 1}
	} else {
		rule, ok := plans.Options.BandwidthRules[out.plan.OptionRefs.BandwidthRule]
		if !ok {
			return out, errors.New("暂未获取到该规格的带宽规则，请稍后重试")
		}
		step := rule.DefaultIncrements.Int()
		if step <= 0 {
			step = 1
		}
		out.bandwidth = limits{Min: rule.DefaultSize.Int(), Max: rule.MaxSize.Int(), Step: step}
	}
	if out.bandwidth.Max < out.bandwidth.Min {
		out.bandwidth.Max = out.bandwidth.Min
	}
	for _, rule := range plans.Options.ProtectRules[out.plan.OptionRefs.ProtectRule] {
		out.protectAllowed = append(out.protectAllowed, rule.Protect.Int())
	}
	for _, rule := range plans.Options.DiskRules[out.plan.OptionRefs.DiskRule] {
		step := rule.Increments.Int()
		if step <= 0 {
			step = 1
		}
		switch rule.DiskProperty.Int() {
		case 1:
			out.systemDisk = limits{Min: rule.DefaultSize.Int(), Max: rule.MaxSize.Int(), Step: step}
		case 2:
			out.dataDisk = limits{Min: rule.DefaultSize.Int(), Max: rule.MaxSize.Int(), Step: step}
			out.hasDataDisk = true
		}
	}
	if out.systemDisk.Min <= 0 {
		return out, errors.New("暂未获取到该规格的磁盘规则，请稍后重试")
	}
	// The bandwidth picker is published per bill method, and it is omitted when the
	// specifications of that bill method share no bandwidth window. Both cases end
	// here: a missing value falls back to the selected specification's own default,
	// never to the reference plan's (which belong to the cheapest specification).
	bandwidth := optionInt(values, bandwidthOptionID(out.plan.BillMethod.Int()), 0)
	if bandwidth == 0 {
		bandwidth = optionInt(values, optBandwidth, 0)
	}
	if bandwidth == 0 {
		bandwidth = out.plan.DefaultBandwidth.Int()
	}
	if bandwidth == 0 {
		bandwidth = out.bandwidth.Min
	}
	if !out.bandwidth.allows(bandwidth) {
		return out, errors.New("带宽超出该线路允许范围或不符合步长")
	}
	systemDisk := optionInt(values, optSystemDisk, 0)
	if systemDisk == 0 {
		systemDisk = out.plan.SystemDiskDefaultSize.Int()
	}
	if systemDisk == 0 {
		systemDisk = out.systemDisk.Min
	}
	if !out.systemDisk.allows(systemDisk) {
		return out, errors.New("系统盘大小超出该线路允许范围或不符合步长")
	}
	// The rendered snapshot keeps the resolved numbers so buyParams needs no second
	// fallback chain.
	if out.values == nil {
		out.values = map[string]string{}
	}
	out.values[strconv.Itoa(bandwidthOptionID(out.plan.BillMethod.Int()))] = strconv.Itoa(bandwidth)
	out.values[strconv.Itoa(optSystemDisk)] = strconv.Itoa(systemDisk)
	if disk := optionInt(values, optDataDisk, 0); disk > 0 {
		if !out.hasDataDisk || !out.dataDisk.allows(disk) {
			return out, errors.New("数据盘大小超出该线路允许范围或不符合步长")
		}
	}
	if protect := optionInt(values, optProtect, out.plan.DefaultProtect.Int()); protect != 0 {
		allowed := false
		for _, candidate := range out.protectAllowed {
			if candidate == protect {
				allowed = true
				break
			}
		}
		if !allowed {
			return out, errors.New("DDoS 防护值不在该线路的可选范围内")
		}
	}
	imageID := optionInt(values, optImage, 0)
	if imageID <= 0 {
		return out, errors.New("请选择要安装的操作系统")
	}
	version, ok := images[imageID]
	if !ok {
		return out, errors.New("所选操作系统已下架，请重新选择")
	}
	// Vendor rule observed on a real 1C1G purchase attempt: "所选实例内存＜4G，
	// 无法稳定运行Windows". Refusing here keeps a doomed order from reaching a
	// charged call and a manual reconciliation.
	if isWindowsImage(version) && out.plan.Memory.Int() < windowsMinimumMemoryGB {
		return out, errors.New("Windows 操作系统需要至少 4G 内存，请先调整内存配置")
	}
	out.image = version
	return out, nil
}

// windowsMinimumMemoryGB is the smallest memory the vendor accepts for Windows.
const windowsMinimumMemoryGB = 4

// buyParams renders the documented purchase body for one machine. Zero values
// are omitted, which matches the vendor's signature rule (numeric zero does not
// participate in the signature).
func (s selection) buyParams(months int, clientToken, encryptedPassword string) (map[string]string, error) {
	if !vendorMonths(months) {
		return nil, errors.New("该商品暂不支持所选购买时长")
	}
	if strings.TrimSpace(s.image.ID) == "" {
		return nil, errors.New("请选择要安装的操作系统")
	}
	systemDisk, err := json.Marshal(map[string]any{
		"type": "SSD",
		"size": optionInt(s.values, optSystemDisk, s.plan.SystemDiskDefaultSize.Int()),
	})
	if err != nil {
		return nil, errors.New("系统盘参数无法序列化")
	}
	params := map[string]string{
		"mirror_type":          "1",
		"mirror_id":            strings.TrimSpace(s.image.ID),
		"system_disk_data":     string(systemDisk),
		"buy_num":              "1",
		"months":               strconv.Itoa(months),
		"allocate_intranet_ip": "1",
	}
	putInt(params, "line_id", s.plan.LineID.Int())
	putInt(params, "cpu_model_id", s.plan.CPUModelID.Int())
	putInt(params, "net_type_id", s.plan.NetTypeID.Int())
	putInt(params, "cpu_num", s.plan.CPU.Int())
	putInt(params, "memory", s.plan.Memory.Int())
	putInt(params, "bill_method", s.plan.BillMethod.Int())
	// The published bandwidth picker is keyed per bill method (500 + bill method), while
	// optBandwidth is only the historical slot. Reading the historical id dropped the
	// customer's choice, so every quote and order silently used the plan default and the
	// price never moved when the bandwidth slider did.
	bandwidth := optionInt(s.values, bandwidthOptionID(s.plan.BillMethod.Int()), 0)
	if bandwidth == 0 {
		bandwidth = optionInt(s.values, optBandwidth, 0)
	}
	if bandwidth == 0 {
		bandwidth = s.plan.DefaultBandwidth.Int()
	}
	putInt(params, "bandwidth", bandwidth)
	putInt(params, "protect", optionInt(s.values, optProtect, s.plan.DefaultProtect.Int()))
	putString(params, "client_token", clientToken)
	putString(params, "password", encryptedPassword)
	if disk := optionInt(s.values, optDataDisk, 0); disk > 0 {
		raw, err := json.Marshal([]map[string]any{{"type": "SSD", "size": disk}})
		if err != nil {
			return nil, errors.New("数据盘参数无法序列化")
		}
		params["data_disks_data"] = string(raw)
	}
	return params, nil
}

// quoteParams is the price query body: the same specification without the
// identifiers a read-only call does not need.
func (s selection) quoteParams(months int) (map[string]string, error) {
	params, err := s.buyParams(months, "", "")
	if err != nil {
		return nil, err
	}
	for _, key := range []string{"client_token", "password", "mirror_id", "mirror_type", "allocate_intranet_ip"} {
		delete(params, key)
	}
	return params, nil
}
