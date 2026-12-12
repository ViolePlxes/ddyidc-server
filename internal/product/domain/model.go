package product

import (
	"ddyidc/internal/shared/snowflake"
	"gorm.io/gorm"
	"time"
)

type ProductGroup struct {
	ID       int64  `gorm:"column:id;primaryKey" json:"id,string"`
	TenantID int64  `gorm:"column:tenant_id" json:"tenantId,string"`
	ParentID int64  `gorm:"column:parent_id" json:"parentId,string"`
	Name     string `gorm:"column:name" json:"name"`
	Icon     string `gorm:"column:icon" json:"icon"`
	// BadgeText, BadgeVariant and BadgeAppearance drive the Kumo Badge shown beside the
	// category on the ordering page. Empty text hides the badge.
	BadgeText       string `gorm:"column:badge_text" json:"badgeText"`
	BadgeVariant    string `gorm:"column:badge_variant" json:"badgeVariant"`
	BadgeAppearance string `gorm:"column:badge_appearance" json:"badgeAppearance"`
	// ShowSpecFilter 可拆卸：开启后订购页对该分组渲染机型/规格筛选，默认关闭。
	ShowSpecFilter uint8 `gorm:"column:show_spec_filter" json:"showSpecFilter"`
	// ShowModelCards 可拆卸：分组级「显示机型卡片」开关，默认关闭。
	ShowModelCards uint8 `gorm:"column:show_model_cards" json:"showModelCards"`
	// SpecFields 可拆卸：分组级商品字段显隐，逗号分隔的 key；空表示全部显示。
	SpecFields string    `gorm:"column:spec_fields" json:"specFields"`
	// CardTags 可拆卸：订购页线路卡片的三条说明标签，逗号分隔；空表示未配置。
	CardTags string    `gorm:"column:card_tags" json:"cardTags"`
	Sort       int       `gorm:"column:sort" json:"sort"`
	Status     uint8     `gorm:"column:status" json:"status"`
	CreatedAt  time.Time `gorm:"column:created_at" json:"createdAt"`
	UpdatedAt  time.Time `gorm:"column:updated_at" json:"updatedAt"`
}

func (ProductGroup) TableName() string { return "product.product_groups" }
func (v *ProductGroup) BeforeCreate(_ *gorm.DB) error {
	if v.ID == 0 {
		v.ID = snowflake.GenID()
	}
	return nil
}

type Product struct {
	ID          int64     `gorm:"column:id;primaryKey" json:"id,string"`
	TenantID    int64     `gorm:"column:tenant_id" json:"tenantId,string"`
	GroupID     int64     `gorm:"column:group_id" json:"groupId,string"`
	Name        string    `gorm:"column:name"`
	ModuleType  string    `gorm:"column:module_type"`
	PayType     uint8     `gorm:"column:pay_type"`
	Stock       *int      `gorm:"column:stock"`
	SoldCount   int       `gorm:"column:sold_count"`
	Status      uint8     `gorm:"column:status"`
	Hidden      bool      `gorm:"column:hidden"`
	Recommended bool      `gorm:"column:recommended"`
	Sort        int       `gorm:"column:sort"`
	Thumbnail   string    `gorm:"column:thumbnail"`
	Summary     string    `gorm:"column:summary"`
	Description string    `gorm:"column:description"`
	CreatedAt   time.Time `gorm:"column:created_at"`
	UpdatedAt   time.Time `gorm:"column:updated_at"`
}

func (Product) TableName() string { return "product.products" }
func (v *Product) BeforeCreate(_ *gorm.DB) error {
	if v.ID == 0 {
		v.ID = snowflake.GenID()
	}
	return nil
}

type ProductConfig struct {
	ID           int64     `gorm:"column:id;primaryKey" json:"id,string"`
	ProductID    int64     `gorm:"column:product_id" json:"productId,string"`
	Name         string    `gorm:"column:name"`
	FieldKey     string    `gorm:"column:field_key"`
	Type         string    `gorm:"column:type"`
	Options      string    `gorm:"column:options"`
	DefaultValue string    `gorm:"column:default_value"`
	Required     bool      `gorm:"column:required"`
	Sort         int       `gorm:"column:sort"`
	Status       uint8     `gorm:"column:status"`
	CreatedAt    time.Time `gorm:"column:created_at"`
	UpdatedAt    time.Time `gorm:"column:updated_at"`
}

func (ProductConfig) TableName() string { return "product.product_configs" }
func (v *ProductConfig) BeforeCreate(_ *gorm.DB) error {
	if v.ID == 0 {
		v.ID = snowflake.GenID()
	}
	return nil
}

// ProductSpec is an operator-maintained sales specification. It is deliberately
// independent from upstream configoptions: configoptions describe provisioning
// choices, while these rows describe the catalogue offer shown to customers.
type ProductSpec struct {
	ID                 int64   `gorm:"column:id;primaryKey" json:"id,string"`
	ProductID          int64   `gorm:"column:product_id" json:"productId,string"`
	Name               string  `gorm:"column:name" json:"name"`
	VCPU               int     `gorm:"column:vcpu" json:"vcpu"`
	Memory             string  `gorm:"column:memory" json:"memory"`
	OSFamily           string  `gorm:"column:os_family" json:"osFamily"`
	ProcessorModel     string  `gorm:"column:processor_model" json:"processorModel"`
	ProcessorFrequency string  `gorm:"column:processor_frequency" json:"processorFrequency"`
	Defense            string  `gorm:"column:defense" json:"defense"`
	UpstreamBandwidth  string  `gorm:"column:upstream_bandwidth" json:"upstreamBandwidth"`
	DownstreamRate     string  `gorm:"column:downstream_rate" json:"downstreamRate"`
	Stock              *int    `gorm:"column:stock" json:"stock"`
	PriceMode          string  `gorm:"column:price_mode" json:"priceMode"`
	Price              float64 `gorm:"column:price;type:decimal(12,2)" json:"price"`
	// PackageKey and UpstreamConfig exist only on supplier-backed specifications.
	// UpstreamConfig holds the order options this specification pins
	// ({"203":"1","301":"2004"}), so ordering a specification reproduces exactly the
	// supplier package it was imported from. PackageKey is the supplier-side identity
	// and stays stable across catalogue syncs.
	PackageKey     string    `gorm:"column:package_key;size:64" json:"packageKey,omitempty"`
	UpstreamConfig string    `gorm:"column:upstream_config;type:json" json:"upstreamConfig,omitempty"`
	Sort           int       `gorm:"column:sort" json:"sort"`
	CreatedAt      time.Time `gorm:"column:created_at" json:"createdAt"`
	UpdatedAt      time.Time `gorm:"column:updated_at" json:"updatedAt"`
}

func (ProductSpec) TableName() string { return "product.product_specs" }
func (v *ProductSpec) BeforeCreate(_ *gorm.DB) error {
	if v.ID == 0 {
		v.ID = snowflake.GenID()
	}
	return nil
}
