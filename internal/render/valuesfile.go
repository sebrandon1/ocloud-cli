package render

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"

	"gopkg.in/yaml.v3"
)

// SchemaURL is the JSON Schema of the values file, for YAML language servers.
const SchemaURL = "https://raw.githubusercontent.com/sebrandon1/ocloud-cli/main/examples/template-values.schema.json"

// Field is one key of a values file to set.
type Field struct {
	Key   string
	Value any // string, int or []string
}

// decodeValues rejects keys the values file does not have: a misspelled key
// would otherwise be dropped, and a validated template cannot be corrected.
func decodeValues(data []byte, v *Values) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// ReadValues parses a values file as written: no defaults, and none of the
// files it points at.
func ReadValues(path string) (*Values, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	v := &Values{}
	if err := decodeValues(data, v); err != nil {
		return nil, err
	}
	return v, nil
}

// Declares reports whether the values file has the key, even with an empty
// value.
func Declares(path, key string) (bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	keys := map[string]any{}
	if err := yaml.Unmarshal(data, &keys); err != nil {
		return false, err
	}
	_, ok := keys[key]
	return ok, nil
}

// SetValues sets fields in a values file, creating it at mode 600. Keys the
// file lacks are appended, leaving the rest of it byte for byte; changing a
// key rewrites the file, keeping its comments. A file that already holds the
// values is not written. It reports whether it wrote.
func SetValues(path string, fields []Field) (bool, error) {
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		data = nil
	case err != nil:
		return false, err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return false, fmt.Errorf("parsing %s: %w", path, err)
	}
	var root *yaml.Node
	if len(doc.Content) > 0 {
		if root = doc.Content[0]; root.Kind != yaml.MappingNode {
			return false, fmt.Errorf("%s is not a mapping", path)
		}
	}

	added := &yaml.Node{Kind: yaml.MappingNode}
	replaced := 0
	for _, f := range fields {
		var value yaml.Node
		if err := value.Encode(f.Value); err != nil {
			return false, fmt.Errorf("encoding %s: %w", f.Key, err)
		}
		if value.Kind == yaml.SequenceNode {
			value.Style = yaml.FlowStyle
		}
		old := lookupKey(root, f.Key)
		if old == nil {
			added.Content = append(added.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: f.Key}, &value)
			continue
		}
		if sameValue(old, f.Value) {
			continue
		}
		value.HeadComment, value.LineComment, value.FootComment = old.HeadComment, old.LineComment, old.FootComment
		*old = value
		replaced++
	}
	if replaced == 0 && len(added.Content) == 0 {
		return false, nil
	}

	var out []byte
	switch {
	// Lines cannot be appended to a {flow} mapping, so that is rewritten too.
	case replaced > 0 || (root != nil && root.Style&yaml.FlowStyle != 0):
		root.Content = append(root.Content, added.Content...)
		out, err = encodeNode(&doc)
	default:
		var tail []byte
		if tail, err = encodeNode(added); err != nil {
			break
		}
		if len(data) == 0 {
			data = []byte("# yaml-language-server: $schema=" + SchemaURL + "\n")
		} else if !bytes.HasSuffix(data, []byte("\n")) {
			data = append(data, '\n')
		}
		out = slices.Concat(data, tail)
	}
	if err != nil {
		return false, err
	}
	// Never leave the user a file that does not load, or one where an appended
	// key is ignored, as after an explicit "..." end of document.
	if err := loadsWith(out, fields); err != nil {
		return false, fmt.Errorf("cannot edit %s, add the keys by hand: %w", path, err)
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		return false, fmt.Errorf("writing %s: %w", path, err)
	}
	return true, nil
}

// loadsWith checks that data loads as a values file that has every field.
func loadsWith(data []byte, fields []Field) error {
	if err := decodeValues(data, &Values{}); err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return err
	}
	for _, f := range fields {
		if len(doc.Content) == 0 || lookupKey(doc.Content[0], f.Key) == nil {
			return fmt.Errorf("%s would not be read", f.Key)
		}
	}
	return nil
}

func encodeNode(n *yaml.Node) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(n); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// lookupKey returns the value node of key in a mapping.
func lookupKey(mapping *yaml.Node, key string) *yaml.Node {
	if mapping == nil {
		return nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}
	return nil
}

func sameValue(node *yaml.Node, value any) bool {
	got := reflect.New(reflect.TypeOf(value))
	return node.Decode(got.Interface()) == nil && reflect.DeepEqual(got.Elem().Interface(), value)
}
