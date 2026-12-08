package ocloud

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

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
