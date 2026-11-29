package kkidc

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"ddyidc/internal/upstream/provider/contracts"
)

// Packages publishes the supplier's catalogue as fixed packages.
//
// The vendor sells CPU and memory only in prebuilt combinations: a line is a list of
// plans, each one a full (机型, CPU, 内存, 带宽规则, 计费方式) shape. Flattening such a
// catalogue into one local specification is what made the platform show a whole line
// as a single 1C1G spec. Every distinct (model, cpu, memory) becomes one package with
// the option snapshot needed to rebuild exactly that plan.
func (p *Provider) Packages(upstreamProductID int) ([]contracts.PackageSpec, error) {
	ctx, cancel := p.withTimeout()
	defer cancel()
	plans, err := p.linePlans(ctx, upstreamProductID)
	if err != nil {
		return nil, err
	}
	return packageSpecs(plans), nil
}

// packageSpecs collapses a line's plans into packages. Plans that differ only by bill
// method or bandwidth rule are the same package: those stay order options, so one
// package can be quoted for both 固定带宽 and 按量计费.
func packageSpecs(plans *planListData) []contracts.PackageSpec {
	type packageKey struct {
		model  int
		cpu    int
		memory int
	}
	seen := map[packageKey]bool{}
	out := make([]contracts.PackageSpec, 0, len(plans.Plans))
	for _, plan := range plans.Plans {
		if plan.sellout() {
			continue
		}
		key := packageKey{model: plan.CPUModelID.Int(), cpu: plan.CPU.Int(), memory: plan.Memory.Int()}
		if key.cpu <= 0 || key.memory <= 0 || seen[key] {
			continue
		}
		seen[key] = true
		model := plan.CPUModelName
		if model == "" {
			model = "机型 " + strconv.Itoa(key.model)
		}
		out = append(out, contracts.PackageSpec{
			Key:    fmt.Sprintf("%d:%d:%d", key.model, key.cpu, key.memory),
			Name:   fmt.Sprintf("%d 核 %d G", key.cpu, key.memory),
			VCPU:   key.cpu,
			Memory: strconv.Itoa(key.memory) + " G",
			Model:  model,
			Price:  float64(plan.BasePrice),
			Cycle:  "monthly",
			Config: map[string]string{
				strconv.Itoa(optModel):                strconv.Itoa(key.model),
				strconv.Itoa(specOptionID(key.model)): strconv.Itoa(specValue(key.cpu, key.memory)),
			},
		})
	}
	// Smallest package first, then by processor model, so the default specification a
	// product page selects is the cheapest one and the list reads naturally.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].VCPU != out[j].VCPU {
			return out[i].VCPU < out[j].VCPU
		}
		left, right := packageMemoryGB(out[i].Memory), packageMemoryGB(out[j].Memory)
		if left != right {
			return left < right
		}
		return out[i].Key < out[j].Key
	})
	disambiguatePackageNames(out)
	return out
}

// packageMemoryGB reads the number back out of a label this file produced.
func packageMemoryGB(raw string) int {
	value, _ := strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), "G")))
	return value
}

// disambiguatePackageNames keeps labels unique when one line sells the same CPU and
// memory on two processors: "2 核 4 G" would otherwise appear twice.
func disambiguatePackageNames(specs []contracts.PackageSpec) {
	counts := map[string]int{}
	for _, spec := range specs {
		counts[spec.Name]++
	}
	for index := range specs {
		if counts[specs[index].Name] > 1 {
			specs[index].Name = specs[index].Name + " · " + specs[index].Model
		}
	}
}
