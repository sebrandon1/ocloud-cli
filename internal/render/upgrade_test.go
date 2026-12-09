package render

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

func TestRenderUpgradeDefaults(t *testing.T) {
	section := map[string]any{"ibuSpec": map[string]any{}}
	values := func(defaults map[string]any) *Values {
		return &Values{
			Name: "spoke", Version: "v2", Namespace: "spoke", Topology: "sno", Release: "4.22.2",
			ImageSet: "img", BaseDomain: "example.com", MachineNetwork: "192.0.2.0/24",
			ServerType: "t", BootInterface: "ens3f0", PullSecret: "{}", UpgradeDefaults: defaults,
		}
	}
	template := func(v *Values, release string) map[string]any {
		t.Helper()
		objs, err := Render(v, version.Profiles[release])
		if err != nil {
			t.Fatal(err)
		}
		return objs[len(objs)-1].Object
	}

	ct := template(values(map[string]any{UpgradeImageBased: section}), "4.22")
	if _, found, _ := unstructured.NestedMap(ct, "spec", "templateDefaults", "upgradeDefaults", UpgradeImageBased, "ibuSpec"); !found {
		t.Error("upgradeDefaults missing")
	}
	if kind, _, _ := unstructured.NestedString(ct, "spec", "templateParameterSchema", "properties",
		"upgradeParameters", "properties", UpgradeImageBased, "type"); kind != "object" {
		t.Errorf("schema type = %q", kind)
	}
	ct = template(values(map[string]any{UpgradeClusterVersion: map[string]any{}}), "5.1")
	if _, found, _ := unstructured.NestedMap(ct, "spec", "templateParameterSchema", "properties",
		"upgradeParameters", "properties", UpgradeClusterVersion); !found {
		t.Error("clusterVersion schema missing")
	}
	ct = template(values(nil), "4.22")
	if _, found, _ := unstructured.NestedMap(ct, "spec", "templateParameterSchema", "properties", "upgradeParameters"); found {
		t.Error("upgradeParameters without upgradeDefaults")
	}

	for want, defaults := range map[string]map[string]any{
		"exactly one":                       {UpgradeImageBased: section, UpgradeClusterVersion: section},
		"must hold":                         {"other": section},
		"must be a map":                     {UpgradeImageBased: "yes"},
		"does not carry out clusterVersion": {UpgradeClusterVersion: section},
	} {
		if _, err := Render(values(defaults), version.Profiles["4.22"]); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
}
