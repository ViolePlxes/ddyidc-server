package kkidc

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"ddyidc/internal/upstream/provider/contracts"
)

const (
	pathInstanceInfo      = "/api/v1/instance/info"      // 5.4.3
	pathInstanceControl   = "/api/v1/instance/control"   // 5.4.4
	pathInstanceResetPwd  = "/api/v1/instance/reset_pwd" // 5.4.5
	pathInstanceConsole   = "/api/v1/instance/console"   // 5.4.6
	pathInstanceMonitor   = "/api/v1/instance/monitor"   // 5.4.7
	pathInstanceReinstall = "/api/v1/instance/reinstall" // 5.4.8
	// pathInstanceRefund only exists in the vendor's own 魔方 plugin (kky_ecs
	// v1.3.3, "退货同步上游"). It has no documentation page, so the module keeps it
	// behind destroyVerified until an operator confirms it on a real account.
	pathInstanceRefund = "/api/v1/instance/refund"
)

// destroyVerified flips the two things the missing documentation forbids: the
// capability bit the customer UI renders and the charged call TerminateHost would
// make. The platform must never advertise an automatic destroy for a supplier
// that cannot confirm it.
var destroyVerified = false

var capabilities = contracts.InstanceCapabilities{
	Start:         true,
	Stop:          true,
	Reboot:        true,
	Reinstall:     true,
	ResetPassword: true,
	Remote:        true,
	// Traffic gates the console's monitoring charts, not a traffic package: the vendor
	// answers instance/monitor with one point per minute (436 points over 24h), so the
	// page must request it. Leaving it false made every chart show 暂无监控数据.
	Traffic: true,
	// No rescue system, no hard power cycle, no NAT/VPC.
	HardStop:   false,
	HardReboot: false,
	Rescue:     false,
	ExitRescue: false,
	NAT:        false,
	Destroy:    destroyVerified,
}

// instanceInfo mirrors 5.4.3. `memory` is documented in G but observed in MB, so
// the value is normalised before it reaches the instance page.
type instanceInfo struct {
	InstanceID        string `json:"instance_id"`
	IP                string `json:"ip"`
	IntranetIP        string `json:"intranet_ip"`
	IPv6              string `json:"ipv6"`
	SecurityGroupName string `json:"security_group_name"`
	Username          string `json:"username"`
	Pwd               string `json:"pwd"`
	SystemName        string `json:"system_name"`
	EndTime           string `json:"end_time"`
	VPCIdentity       string `json:"vpc_identity"`
	// LineID is the supplier product (a line) this instance belongs to. The platform
	// checks it when an administrator imports an already-provisioned machine, so an
	// invented instance id cannot be attached to the wrong local product.
	LineID          flexInt `json:"line_id"`
	Status          flexInt `json:"status"`
	CPUNum          flexInt `json:"cpu_num"`
	Memory          flexInt `json:"memory"`
	Bandwidth       flexInt `json:"bandwidth"`
	Protect         flexInt `json:"protect"`
	SecurityGroupID flexInt `json:"security_group_id"`
	Disks           []struct {
		DiskIdentity string  `json:"disk_identity"`
		DiskProperty flexInt `json:"disk_property"`
		DiskType     flexInt `json:"disk_type"`
		DiskSize     flexInt `json:"disk_size"`
	} `json:"disks"`
}

// powerOf maps the vendor status code onto the platform vocabulary. The platform
// derives both its numeric status and its power word from this string.
func powerOf(status int) string {
	switch status {
	case 1, 2:
		return "pending"
	case 3:
		return "operating"
	case 4:
		return "running"
	case 5:
		return "stopped"
	case 6:
		return "expired"
	case 7:
		return "deleted"
	case 8, 9:
		return "fault"
	case 10, 11, 12:
		return "operating"
	case 13:
		return "running"
	default:
		return ""
	}
}

var timeLayouts = []string{
	"2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02",
	"2006/01/02 15:04:05", "2006/01/02",
}

func parseVendorTime(raw string) *time.Time {
	value := strings.TrimSpace(raw)
	if value == "" {
		return nil
	}
	for _, layout := range timeLayouts {
		if parsed, err := time.ParseInLocation(layout, value, time.Local); err == nil {
			return &parsed
		}
	}
	return nil
}

// memoryGB normalises the ambiguous memory figure: anything that looks like a
// megabyte count is converted, a plausible gigabyte count is kept.
func memoryGB(value int) string {
	if value <= 0 {
		return ""
	}
	if value >= 256 {
		if value%1024 == 0 {
			return fmt.Sprintf("%d G", value/1024)
		}
		return fmt.Sprintf("%.1f G", float64(value)/1024)
	}
	return fmt.Sprintf("%d G", value)
}

func (p *Provider) instanceInfo(ctx context.Context, instanceID string) (*instanceInfo, error) {
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" {
		return nil, errors.New("实例编号无效")
	}
	var info instanceInfo
	if err := p.call(ctx, pathInstanceInfo, map[string]string{"instance_id": instanceID}, &info); err != nil {
		return nil, err
	}
	if strings.TrimSpace(info.InstanceID) == "" {
		return nil, errors.New("暂未获取到实例信息，请稍后重试")
	}
	return &info, nil
}

// identityError explains why a numeric call cannot reach upstream: the platform
// passes a decimal host number, while the vendor identifies instances with a
// string such as "kk-3T62fmoe9UWm".
func identityError(hostID int64) error {
	if hostID > 0 {
		return nil
	}
	return errors.New("实例编号无法识别，请刷新页面后重试；如仍失败请联系客服")
}

// GetInstanceDetailByID reads one instance by its vendor identifier. This is the
// real entry point: every other instance method funnels through it.
func (p *Provider) GetInstanceDetailByID(instanceID string) (*contracts.InstanceDetail, error) {
	ctx, cancel := p.withTimeout()
	defer cancel()
	info, err := p.instanceInfo(ctx, instanceID)
	if err != nil {
		return nil, err
	}
	state := powerOf(info.Status.Int())
	detail := &contracts.InstanceDetail{
		ID:              strings.TrimSpace(info.InstanceID),
		PrimaryIP:       strings.TrimSpace(info.IP),
		OperatingSystem: strings.TrimSpace(info.SystemName),
		Username:        strings.TrimSpace(info.Username),
		Status:          state,
		PowerStatus:     state,
		Capabilities:    capabilities,
		ExpiresAt:       parseVendorTime(info.EndTime),
		Port:            "22",
		PortIsDefault:   true,
		// Empty collections must serialise as [] so the instance pages never call
		// .find on null.
		Config:      []contracts.InstanceConfig{},
		IPs:         []contracts.InstanceIP{},
		ClientAreas: []contracts.InstanceClientArea{},
	}
	// The supplier reports the line, so an administrator importing an already-provisioned
	// machine gets the product check the platform performs before saving the binding.
	if lineID := info.LineID.Int(); lineID > 0 {
		detail.ProductID = strconv.Itoa(lineID)
	}
	// The vendor hands back the instance password AES encrypted with the account
	// secret, which is the only way this adapter can show a readable password.
	if password, err := DecryptSecret(info.Pwd, p.Supplier.Secret); err == nil {
		detail.Password = password
	}
	if ip := detail.PrimaryIP; ip != "" {
		detail.IPs = append(detail.IPs, contracts.InstanceIP{Address: ip})
	}
	for _, extra := range []string{strings.TrimSpace(info.IntranetIP), strings.TrimSpace(info.IPv6)} {
		if extra != "" && extra != detail.PrimaryIP {
			detail.IPs = append(detail.IPs, contracts.InstanceIP{Address: extra})
		}
	}
	addConfig := func(field, name, value string) {
		if value = strings.TrimSpace(value); value != "" {
			detail.Config = append(detail.Config, contracts.InstanceConfig{ID: field, Field: field, Name: name, Value: value})
		}
	}
	if info.CPUNum.Int() > 0 {
		addConfig("cpu", "CPU", strconv.Itoa(info.CPUNum.Int())+" 核")
	}
	addConfig("memory", "内存", memoryGB(info.Memory.Int()))
	if info.Bandwidth.Int() > 0 {
		addConfig("bandwidth", "带宽", strconv.Itoa(info.Bandwidth.Int())+" M")
	}
	if info.Protect.Int() > 0 {
		addConfig("protect", "DDoS 防护", strconv.Itoa(info.Protect.Int())+" G")
	}
	addConfig("security_group", "安全组", info.SecurityGroupName)
	addConfig("vpc", "专有网络", info.VPCIdentity)
	systemDisk, dataDisk := 0, 0
	for _, disk := range info.Disks {
		switch disk.DiskProperty.Int() {
		case 1:
			systemDisk = disk.DiskSize.Int()
		case 2:
			dataDisk += disk.DiskSize.Int()
		}
	}
	if systemDisk > 0 {
		addConfig("system_disk", "系统盘", strconv.Itoa(systemDisk)+" G")
	}
	if dataDisk > 0 {
		addConfig("data_disk", "数据盘", strconv.Itoa(dataDisk)+" G")
	}
	return detail, nil
}

// GetInstanceDetail satisfies the numeric contract. The vendor never issues a
// decimal identifier, so this path only answers for rows imported with one.
func (p *Provider) GetInstanceDetail(hostID int64) (*contracts.InstanceDetail, error) {
	if err := identityError(hostID); err != nil {
		return nil, err
	}
	return p.GetInstanceDetailByID(strconv.FormatInt(hostID, 10))
}

// GetInstanceStatusByID returns the platform power word only.
func (p *Provider) GetInstanceStatusByID(instanceID string) (string, error) {
	ctx, cancel := p.withTimeout()
	defer cancel()
	info, err := p.instanceInfo(ctx, instanceID)
	if err != nil {
		return "", err
	}
	state := powerOf(info.Status.Int())
	if state == "" {
		return "", errors.New("实例状态暂不可用，请稍后重试")
	}
	return state, nil
}

func (p *Provider) GetInstanceStatus(hostID int64) (string, error) {
	if err := identityError(hostID); err != nil {
		return "", err
	}
	return p.GetInstanceStatusByID(strconv.FormatInt(hostID, 10))
}

func (p *Provider) control(ctx context.Context, instanceID string, operate int) error {
	return p.call(ctx, pathInstanceControl, map[string]string{
		"instance_id": instanceID,
		"operate":     strconv.Itoa(operate),
	}, nil)
}

// ExecuteInstanceActionByID performs one customer-visible operation.
func (p *Provider) ExecuteInstanceActionByID(instanceID string, input contracts.InstanceActionInput) (*contracts.InstanceActionResult, error) {
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" {
		return nil, errors.New("实例编号无效")
	}
	ctx, cancel := p.withTimeout()
	defer cancel()
	switch input.Action {
	case "start":
		return actionResult("starting", p.control(ctx, instanceID, 1))
	case "stop":
		return actionResult("stopping", p.control(ctx, instanceID, 2))
	case "reboot":
		return actionResult("rebooting", p.control(ctx, instanceID, 3))
	case "reset_password":
		if err := ValidPassword(input.Password); err != nil {
			return nil, err
		}
		encrypted, err := EncryptSecret(input.Password, p.Supplier.Secret)
		if err != nil {
			return nil, err
		}
		return actionResult("running", p.call(ctx, pathInstanceResetPwd, map[string]string{
			"instance_id": instanceID,
			"password":    encrypted,
			"type":        "1",
		}, nil))
	case "reinstall":
		mirrorID := mirrorIDForOption(input.ImageID)
		if mirrorID == "" {
			return nil, errors.New("请选择要重装的操作系统")
		}
		params := map[string]string{
			"instance_id":  instanceID,
			"mirror_id":    mirrorID,
			"mirror_type":  "1",
			"install_type": "1",
		}
		if strings.TrimSpace(input.Password) != "" {
			if err := ValidPassword(input.Password); err != nil {
				return nil, err
			}
			encrypted, err := EncryptSecret(input.Password, p.Supplier.Secret)
			if err != nil {
				return nil, err
			}
			params["password"] = encrypted
		}
		return actionResult("reinstalling", p.call(ctx, pathInstanceReinstall, params, nil))
	case "remote":
		var data struct {
			URL string `json:"url"`
		}
		if err := p.call(ctx, pathInstanceConsole, map[string]string{"instance_id": instanceID}, &data); err != nil {
			return nil, err
		}
		url := strings.TrimSpace(data.URL)
		if !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "http://") {
			return nil, errors.New("远程控制暂时不可用，请稍后重试")
		}
		return &contracts.InstanceActionResult{Status: "ready", Message: "远程地址已生成", RemoteEndpoint: url}, nil
	case "destroy":
		return p.terminate(ctx, instanceID)
	default:
		// Hard power cycle, rescue system and traffic toggles have no documented
		// protocol for this vendor.
		return nil, errors.New("该操作暂不可用")
	}
}

func (p *Provider) ExecuteInstanceAction(hostID int64, input contracts.InstanceActionInput) (*contracts.InstanceActionResult, error) {
	if err := identityError(hostID); err != nil {
		return nil, err
	}
	return p.ExecuteInstanceActionByID(strconv.FormatInt(hostID, 10), input)
}

// mirrorIDForOption turns an order-snapshot image option back into the vendor's
// own mirror identifier. The platform stores the numeric option value (207), while
// the vendor publishes four digit, zero padded identifiers ("0207"); sending the
// bare number makes a charged reinstall fail with "当前镜像暂不支持". The value is
// restored exactly as published instead of being handed over shortened.
func mirrorIDForOption(imageID string) string {
	value := strings.TrimSpace(imageID)
	if value == "" {
		return ""
	}
	numeric, err := strconv.Atoi(value)
	if err != nil || numeric <= 0 {
		return ""
	}
	return fmt.Sprintf("%04d", numeric)
}

func actionResult(status string, err error) (*contracts.InstanceActionResult, error) {
	if err != nil {
		return nil, err
	}
	return &contracts.InstanceActionResult{Status: status, Message: "操作已提交，状态将在稍后同步"}, nil
}

// terminate releases the instance upstream. It stays closed until an operator
// confirms the undocumented endpoint on a real account: a wrong call here would
// cancel a customer machine that has already been paid for.
func (p *Provider) terminate(ctx context.Context, instanceID string) (*contracts.InstanceActionResult, error) {
	if !destroyVerified {
		return nil, errors.New("该实例暂不支持自助销毁，请提交工单由客服处理")
	}
	if err := p.call(ctx, pathInstanceRefund, map[string]string{"instance_id": instanceID}, nil); err != nil {
		return nil, err
	}
	return &contracts.InstanceActionResult{Status: "deleted", Message: "销毁申请已提交，请等待客服确认"}, nil
}

// monitorPoint keeps the vendor's own timestamp so a chart never invents order.
type monitorPoint struct {
	Timestamp        string  `json:"timestamp"`
	CPUUsed          string  `json:"cpu_used"`
	DiskIOWrite      flexInt `json:"disk_io_write"`
	DiskKBSRead      flexInt `json:"disk_kbs_read"`
	DiskKBSWrite     flexInt `json:"disk_kbs_write"`
	MemoryIntFreeKBS flexInt `json:"memory_int_free_kbs"`
	MemoryKBS        flexInt `json:"memory_kbs"`
	NetworkKBSRead   flexInt `json:"network_kbs_read"`
	NetworkKBSWrite  flexInt `json:"network_kbs_write"`
}

func percentOf(raw string) float64 {
	value := strings.TrimSuffix(strings.TrimSpace(raw), "%")
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return 0
	}
	return parsed
}

func (p *Provider) GetInstanceMonitorByID(instanceID string, start, end time.Time) (*contracts.InstanceMonitor, error) {
	instanceID = strings.TrimSpace(instanceID)
	if instanceID == "" {
		return nil, errors.New("实例编号无效")
	}
	ctx, cancel := p.withTimeout()
	defer cancel()
	params := map[string]string{
		"instance_id": instanceID,
		"start_date":  start.Format("2006-01-02 15:04:05"),
		"end_date":    end.Format("2006-01-02 15:04:05"),
	}
	var points []monitorPoint
	if err := p.call(ctx, pathInstanceMonitor, params, &points); err != nil {
		return nil, err
	}
	if len(points) == 0 {
		return &contracts.InstanceMonitor{Available: false, Message: "暂无性能数据"}, nil
	}
	out := &contracts.InstanceMonitor{
		CPU:        make([]contracts.MonitorPoint, 0, len(points)),
		Memory:     make([]contracts.MonitorPoint, 0, len(points)),
		DiskRead:   make([]contracts.MonitorPoint, 0, len(points)),
		DiskWrite:  make([]contracts.MonitorPoint, 0, len(points)),
		NetworkIn:  make([]contracts.MonitorPoint, 0, len(points)),
		NetworkOut: make([]contracts.MonitorPoint, 0, len(points)),
		Available:  true,
	}
	for index, point := range points {
		at := start.Add(time.Duration(index) * time.Minute).Unix()
		if parsed, err := time.Parse("2006-01-02T15:04:05-0700", strings.TrimSpace(point.Timestamp)); err == nil {
			at = parsed.Unix()
		}
		out.CPU = append(out.CPU, contracts.MonitorPoint{Timestamp: at, Value: percentOf(point.CPUUsed)})
		if total := point.MemoryKBS.Int(); total > 0 {
			used := total - point.MemoryIntFreeKBS.Int()
			out.Memory = append(out.Memory, contracts.MonitorPoint{Timestamp: at, Value: float64(used) * 100 / float64(total)})
		}
		out.DiskRead = append(out.DiskRead, contracts.MonitorPoint{Timestamp: at, Value: float64(point.DiskKBSRead.Int())})
		out.DiskWrite = append(out.DiskWrite, contracts.MonitorPoint{Timestamp: at, Value: float64(point.DiskKBSWrite.Int())})
		out.NetworkIn = append(out.NetworkIn, contracts.MonitorPoint{Timestamp: at, Value: float64(point.NetworkKBSRead.Int())})
		out.NetworkOut = append(out.NetworkOut, contracts.MonitorPoint{Timestamp: at, Value: float64(point.NetworkKBSWrite.Int())})
	}
	return out, nil
}

func (p *Provider) GetInstanceMonitor(hostID int64, start, end time.Time) (*contracts.InstanceMonitor, error) {
	if err := identityError(hostID); err != nil {
		return nil, err
	}
	return p.GetInstanceMonitorByID(strconv.FormatInt(hostID, 10), start, end)
}

// WithInstanceContext bounds reads and actions with the caller's deadline. The
// copy shares credentials and pacing with the parent provider.
func (p *Provider) WithInstanceContext(ctx context.Context) contracts.InstanceProvider {
	scoped := *p
	scoped.instanceContext = ctx
	return &scoped
}
