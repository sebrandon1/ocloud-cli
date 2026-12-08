package ocloud

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
	"github.com/sebrandon1/ocloud-cli/internal/render"
)

// The shipped schemas describe the structs the commands decode.
func TestValuesSchemasMatchStructs(t *testing.T) {
	for path, typ := range map[string]reflect.Type{
		"../../examples/template-values.schema.json":  reflect.TypeFor[render.Values](),
		"../../examples/provision-values.schema.json": reflect.TypeFor[ProvisionValues](),
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Properties map[string]any `json:"properties"`
			Required   []string       `json:"required"`
		}
		if err := json.Unmarshal(data, &schema); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		var tags, props []string
		for i := range typ.NumField() {
			if tag, _, _ := strings.Cut(typ.Field(i).Tag.Get("yaml"), ","); tag != "-" {
				tags = append(tags, tag)
			}
		}
		for p := range schema.Properties {
			props = append(props, p)
		}
		slices.Sort(tags)
		slices.Sort(props)
		if !slices.Equal(tags, props) {
			t.Errorf("%s: properties %v, struct has %v", path, props, tags)
		}
		for _, r := range schema.Required {
			if !slices.Contains(props, r) {
				t.Errorf("%s: required %q is not a property", path, r)
			}
		}
	}
}

// A 5.1 template accepts a request addressed the way upstream documents it:
// a shared network overlay per group and per-interface addresses per host.
func TestNodeGroupAddressingSchema(t *testing.T) {
	objs, err := render.Render(goodValues(), version.Profiles["5.1"])
	if err != nil {
		t.Fatal(err)
	}
	ct := objs[len(objs)-1]
	params := func(arch string, addresses map[string]any) map[string]any {
		return map[string]any{
			"nodeClusterName": "spoke", "oCloudSiteId": "site", "policyTemplateParameters": map[string]any{},
			"clusterInstanceParameters": map[string]any{
				"clusterName": "spoke", "cpuArchitecture": arch,
				"nodeGroups": []any{map[string]any{
					"name":        "master",
					"nodeNetwork": map[string]any{"config": map[string]any{"dns-resolver": map[string]any{}}},
					"nodes": []any{map[string]any{
						"hostName": "node0.example.com",
						"nodeNetwork": map[string]any{"interfaces": []any{
							map[string]any{"name": "ens3f0", "addresses": addresses},
						}},
					}},
				}},
			},
		}
	}
	good := map[string]any{"ipv4": []any{"192.0.2.10/24"}}
	if err := ValidateParameters(ct, params("x86_64", good)); err != nil {
		t.Errorf("upstream request: %v", err)
	}
	if err := ValidateParameters(ct, params("arm", good)); err == nil {
		t.Error("unknown cpuArchitecture accepted")
	}
	if err := ValidateParameters(ct, params("x86_64", map[string]any{})); err == nil {
		t.Error("an interface without addresses accepted")
	}
}
