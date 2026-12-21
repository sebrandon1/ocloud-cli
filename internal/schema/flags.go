// Package schema holds the JSON Schema fragments shared by the CLI schema
// command and the MCP tool definitions.
package schema

// TypeSchema returns the JSON Schema type fragment for a pflag value type.
func TypeSchema(flagType string) map[string]any {
	schema := map[string]any{}
	switch flagType {
	case "bool":
		schema["type"] = "boolean"
	case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64":
		schema["type"] = "integer"
	case "float32", "float64":
		schema["type"] = "number"
	case "stringSlice", "stringArray":
		schema["type"] = "array"
		schema["items"] = map[string]any{"type": "string"}
	default:
		schema["type"] = "string"
	}
	return schema
}
