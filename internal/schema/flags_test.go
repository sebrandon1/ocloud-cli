package schema

import "testing"

func TestTypeSchema(t *testing.T) {
	cases := map[string]string{
		"bool": "boolean", "int": "integer", "int64": "integer", "uint": "integer",
		"float32": "number", "float64": "number", "stringSlice": "array",
		"stringArray": "array", "string": "string", "duration": "string",
	}
	for flagType, want := range cases {
		if got := TypeSchema(flagType)["type"]; got != want {
			t.Errorf("%s type = %v, want %s", flagType, got, want)
		}
	}
	if _, ok := TypeSchema("stringSlice")["items"]; !ok {
		t.Error("array schema has no items")
	}
}
