package wangsu

// 上游响应/请求结构体。字段名与文档一致，不要按"更好读"改名：
// 网宿响应会持续新增字段，解析只认这里列出的 key（未知字段自动忽略）。
//
// 所有结构体的字段形状都来自 2026-12-08 的真机响应，不是文档推测。

import (
	"encoding/json"
	"net"
	"strings"
)

// flexString 兼容上游把同一个字段返回成字符串或数字
// （actions[].version、propertyInProduction.version 都是这种字段）。
type flexString string

func (f *flexString) UnmarshalJSON(raw []byte) error {
	*f = ""
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if raw[0] == '"' {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return err
		}
		*f = flexString(text)
		return nil
	}
	var number json.Number
	if err := json.Unmarshal(raw, &number); err != nil {
		return err
	}
	*f = flexString(number.String())
	return nil
}

// propertyList 对应 GET /cdn/properties 的响应外壳。
// 实测（2026-12-08）：{"count": 1, "properties": [...]}，count 是数字。
type propertyList struct {
	Count      int        `json:"count"`
	Properties []property `json:"properties"`
}

// property 是加速项目（property）的列表项。propertyId 复用为 cdnsell_domains.service_no。
type property struct {
	ID                string           `json:"id"`
	Name              string           `json:"name"`
	LegacyType        string           `json:"legacyType"`
	LatestVersion     int              `json:"latestVersion"`
	ProductionVersion *propertyVersion `json:"productionVersion"`
	CreationTime      string           `json:"creationTime"`
	LastUpdateTime    string           `json:"lastUpdateTime"`
}

// propertyVersion 是项目某个版本的概要信息（列表里只带 production 版本）。
type propertyVersion struct {
	Version          int      `json:"version"`
	Hostnames        []string `json:"hostnames"`
	EdgeHostname     string   `json:"edgeHostname"`
	TLSCertificateID string   `json:"tlsCertificateId"`
}

// propertyDetail 对应 GET /cdn/properties/{id}（实测无 hostnames/origins）。
type propertyDetail struct {
	Name                     string `json:"name"`
	Description              string `json:"description"`
	LegacyType               string `json:"legacyType"`
	Versions                 int    `json:"versions"`
	LatestVersion            int    `json:"latestVersion"`
	VersionInProduction      int    `json:"versionInProduction"`
	VersionInStaging         int    `json:"versionInStaging"`
	ProductionDeploymentTime string `json:"productionDeploymentTime"`
	CreationTime             string `json:"creationTime"`
	LastUpdateTime           string `json:"lastUpdateTime"`
}

// createPropertyRequest 对应 POST /cdn/properties（201 + Location，响应体为空）。
type createPropertyRequest struct {
	Name        string             `json:"name"`
	LegacyType  string             `json:"legacyType"`
	Description string             `json:"description,omitempty"`
	Version     *versionCreateBody `json:"version"`
}

// versionCreateBody 同时用于「建项目时带版本」和「POST /properties/{id}/versions」。
// 字段与文档 26308/26310 一致，只保留我们真正下发的部分。
type versionCreateBody struct {
	SyntaxVersion    int          `json:"syntaxVersion"`
	Hostnames        []string     `json:"hostnames"`
	HasBeian         bool         `json:"hasBeian,omitempty"`
	BeianContentType int          `json:"beianContentType,omitempty"`
	Origins          []originSpec `json:"origins,omitempty"`
	EdgeLogic        string       `json:"edgeLogic"`
	CacheKeyURI      string       `json:"cacheKeyUri,omitempty"`
	TLSCertificateID string       `json:"tlsCertificateId,omitempty"`
	Description      string       `json:"description,omitempty"`
	// 其余字段（accessControlRules / tlsMinVersion / disableHttp2 …）由 M3 的
	// config_map 合并进 map 后整体下发，避免这里出现巨型结构体。
	Extra map[string]any `json:"-"`
}

// originSpec 对应 version.origins[]（2026-12-08 实测字段）。
type originSpec struct {
	Name              string   `json:"name"`
	Servers           []string `json:"servers"`
	SupportedProtocol string   `json:"supportedProtocol,omitempty"`
	HostHeader        string   `json:"hostHeader,omitempty"`
	DirectConnection  string   `json:"directConnection,omitempty"`
}

// versionDetail 对应 GET /cdn/properties/{id}/versions/{v}：
// 真正的配置在 configs 里，外面只有版本号（2026-12-08 实测）。
type versionDetail struct {
	Version int            `json:"version"`
	Configs map[string]any `json:"configs"`
}

// versionConfig 是 configs 的类型化视图，只保留 GetDomain / 配置回读需要的字段。
type versionConfig struct {
	Hostnames        []string     `json:"hostnames"`
	HasBeian         bool         `json:"hasBeian"`
	BeianContentType int          `json:"beianContentType"`
	Origins          []originSpec `json:"origins"`
	EdgeLogic        string       `json:"edgeLogic"`
	SyntaxVersion    int          `json:"syntaxVersion"`
	CacheKeyURI      string       `json:"cacheKeyUri"`
	TLSCertificateID string       `json:"tlsCertificateId"`
	AccessControls   []any        `json:"accessControlRules"`
}

func (d versionDetail) typed() (versionConfig, error) {
	var out versionConfig
	if len(d.Configs) == 0 {
		return out, nil
	}
	raw, err := json.Marshal(d.Configs)
	if err != nil {
		return out, err
	}
	if err = json.Unmarshal(raw, &out); err != nil {
		return out, err
	}
	return out, nil
}

// deploymentTask 对应 POST /cdn/deploymentTasks（201 + Location）与
// GET /cdn/deploymentTasks/{id}。status ∈ waiting/in progress/failed/succeeded。
type deploymentTask struct {
	ID             string             `json:"id"`
	Name           string             `json:"name"`
	SubmissionTime string             `json:"submissionTime"`
	FinishTime     string             `json:"finishTime"`
	Status         string             `json:"status"`
	Target         string             `json:"target"`
	StatusDetails  string             `json:"statusDetails"`
	Actions        []deploymentAction `json:"actions"`
}

type deploymentAction struct {
	Action        string     `json:"action"`
	PropertyID    string     `json:"propertyId,omitempty"`
	CertificateID string     `json:"certificateId,omitempty"`
	Version       flexString `json:"version,omitempty"`
}

type deploymentTaskList struct {
	Count  int              `json:"count"`
	Deploy []deploymentTask `json:"deploy"`
}

// validationTask 对应 POST /cdn/validations 与 GET /cdn/validations/{id}。
// 部署前版本必须先后验证通过，否则 deploy 返回 400 InvalidPropertyStatus。
type validationTask struct {
	ID             string     `json:"id"`
	Name           string     `json:"name"`
	PropertyID     string     `json:"propertyId"`
	Version        flexString `json:"version"`
	Status         string     `json:"status"`
	StatusDetails  string     `json:"statusDetails"`
	SubmissionTime string     `json:"submissionTime"`
	FinishTime     string     `json:"finishTime"`
}

// hostnameDetail 对应 GET /cdn/hostnames/{hostname}，用于建项目前的占用检查。
type hostnameDetail struct {
	Hostname             string            `json:"hostname"`
	PropertyInProduction *hostnameProperty `json:"propertyInProduction"`
	PropertyInStaging    *hostnameProperty `json:"propertyInStaging"`
}

type hostnameProperty struct {
	PropertyID    string     `json:"propertyId"`
	Version       flexString `json:"version"`
	CertificateID string     `json:"certificateId"`
}

// edgeHostnameList 对应 GET /cdn/edgeHostnames。
// 客户 CNAME 指向的就是这个调度域名（每个账号一份，可被多个加速域名共用）。
type edgeHostnameList struct {
	Count         int            `json:"count"`
	EdgeHostnames []edgeHostname `json:"edgeHostnames"`
}

type edgeHostname struct {
	EdgeHostname string `json:"edgeHostname"`
	Description  string `json:"description"`
	HasBeian     bool   `json:"hasBeian"`
	Status       string `json:"status"`
}

// refreshTaskState 同时用于 GET /cdn/purges/{id} 与 GET /cdn/prefetches/{id}：
// 两者都返回 status(waiting/inprogress/finished) + successRate(0..100)。
type refreshTaskState struct {
	Name           string  `json:"name"`
	Status         string  `json:"status"`
	SuccessRate    float64 `json:"successRate"`
	Target         string  `json:"target"`
	Action         string  `json:"action"`
	SubmissionTime string  `json:"submissionTime"`
	FinishTime     string  `json:"finishTime"`
}

// volumeReport 对应 POST /cdn/report/vol：
// 实测 dataUnit=megabytes、dataSeries 由上游按 5 分钟补零返回。
type volumeReport struct {
	DataName   string        `json:"dataName"`
	DataUnit   string        `json:"dataUnit"`
	DataSeries []volumePoint `json:"dataSeries"`
}

type volumePoint struct {
	Timestamp string  `json:"timestamp"`
	Data      float64 `json:"data"`
}

// createCertificateRequest 对应 POST /cdn/certificates（201 + Location，响应体为空）。
type createCertificateRequest struct {
	Name        string             `json:"name"`
	Description string             `json:"description,omitempty"`
	AutoRenew   string             `json:"autoRenew,omitempty"`
	NewVersion  certificateVersion `json:"newVersion"`
}

type certificateVersion struct {
	Certificate string `json:"certificate"`
	PrivateKey  string `json:"privateKey"`
	Comments    string `json:"comments,omitempty"`
}

type certificateList struct {
	Count        int           `json:"count"`
	Certificates []certificate `json:"certificates"`
}

// certificate 是 GET /cdn/certificates 的列表项。
// [wangsu] 主键字段名是 certificateId，不是 id（2026-12-08 实测）。
type certificate struct {
	ID                  string `json:"certificateId"`
	Name                string `json:"name"`
	CommonName          string `json:"commonName"`
	ExpireTime          string `json:"expirationTime"`
	LatestVersion       int    `json:"latestVersion"`
	VersionInProduction int    `json:"versionInProduction"`
	AutoRenew           string `json:"autoRenew"`
}

// firstServerAddress 去掉 servers[] 条目上的 weight/backup 参数，只留地址（可能带端口）。
func firstServerAddress(servers []string) string {
	if len(servers) == 0 {
		return ""
	}
	item := strings.TrimSpace(servers[0])
	if idx := strings.IndexByte(item, ' '); idx >= 0 {
		item = item[:idx]
	}
	return item
}

// serverHostOf 取第一个源站的纯地址：去掉参数、HTTP/HTTPS 端口与 IPv6 方括号。
// 上游 servers[] 的格式是「地址[:http端口[,https端口]] [weight=n] [backup]」。
func serverHostOf(servers []string) string {
	entry := firstServerAddress(servers)
	if entry == "" {
		return ""
	}
	if idx := strings.IndexByte(entry, ','); idx >= 0 {
		entry = entry[:idx]
	}
	if host, _, err := net.SplitHostPort(entry); err == nil {
		entry = host
	}
	return strings.Trim(entry, "[]")
}
