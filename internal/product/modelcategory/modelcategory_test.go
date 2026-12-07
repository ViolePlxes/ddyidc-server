package modelcategory

import (
	"testing"

	"ddyidc/internal/upstream/provider/contracts"
)

// The layer must label the kkidc 机型 picker from the model names and leave every other option,
// and every other provider's options, byte-identical.
func TestApplyLabelsOnlyTheModelPicker(t *testing.T) {
	options := []contracts.ConfigOption{
		{ID: 203, Field: "cpu_model", Name: "机型", OptionType: "select", Options: []contracts.ConfigOptionValue{
			{ID: 7, Name: "Xeon ® Gold 系列"},
			{ID: 1, Name: "Xeon ® Platinum 8272CL/8275CL"},
		}},
		{ID: 3001, Field: "spec", Name: "规格", OptionType: "select", Options: []contracts.ConfigOptionValue{
			{ID: 1002, Name: "1 核 2 G"},
		}},
	}
	names := ModelNames(options)
	if len(names) != 2 {
		t.Fatalf("model names = %+v", names)
	}
	applied := Apply(options, defaultCategories(names))

	platinum := applied[0].Options[0]
	if platinum.ID != 1 || platinum.GroupName != "企业型" || platinum.BadgeText != "hot" {
		t.Fatalf("platinum first after sorting = %+v", platinum)
	}
	if applied[0].Options[1].GroupName != "轻量性价比型" {
		t.Fatalf("gold label = %q", applied[0].Options[1].GroupName)
	}
	if applied[1].Options[0].GroupName != "" || applied[1].Options[0].BadgeText != "" {
		t.Fatalf("a non model option was decorated: %+v", applied[1].Options[0])
	}
}

// A provider without a cpu_model option must not be touched at all.
func TestApplyIgnoresOtherProviders(t *testing.T) {
	options := []contracts.ConfigOption{
		{ID: 204, Field: "cpu", Options: []contracts.ConfigOptionValue{{ID: 1, Name: "1"}}},
		{ID: 205, Field: "memory", Options: []contracts.ConfigOptionValue{{ID: 2, Name: "2"}}},
	}
	if names := ModelNames(options); names != nil {
		t.Fatalf("ModelNames = %+v, want nil", names)
	}
	applied := Apply(options, map[int64]Category{1: {Name: "企业型"}})
	if applied[0].Options[0].GroupName != "" {
		t.Fatal("cpu option was decorated")
	}
}

func TestFeatureSwitchDisablesTheLayer(t *testing.T) {
	t.Setenv(FeatureEnv, "off")
	if Enabled() {
		t.Fatal("switch off still enabled")
	}
	t.Setenv(FeatureEnv, "")
	if !Enabled() {
		t.Fatal("default must be enabled")
	}
}

func TestDefaultCategoriesUseKeywords(t *testing.T) {
	categories := defaultCategories(map[int64]string{
		1: "Xeon ® Platinum 8272CL/8275CL",
		7: "Xeon ® Gold 系列",
		9: "AMD EPYC 7K62",
	})
	if categories[1].Name != "企业型" || categories[7].Name != "轻量性价比型" || categories[9].Name != "标准型" {
		t.Fatalf("defaults = %+v", categories)
	}
}
