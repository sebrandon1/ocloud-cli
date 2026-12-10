// Package render turns a values file into the objects an O-Cloud Manager
// ClusterTemplate needs: its namespace, the ztp policy namespace, the pull
// secret, the defaults ConfigMaps and the ClusterTemplate itself.
//
// Templates are embedded per release because the node layout differs:
// release-4.22 uses a top-level nodes list, 5.1 uses nodeGroups.
package render

import (
	"bytes"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/template"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

//go:embed templates
var templates embed.FS

// Topology is the cluster shape a template is rendered for.
type Topology string

// Supported topologies.
const (
	SNO     Topology = "sno"
	Compact Topology = "compact"
	Std     Topology = "std"
)

// Topologies lists the supported topologies in display order.
var Topologies = []Topology{SNO, Compact, Std}

// ParseTopology validates a topology name.
func ParseTopology(s string) (Topology, error) {
	for _, t := range Topologies {
		if string(t) == s {
			return t, nil
		}
	}
	return "", fmt.Errorf("unknown topology %q; use sno, compact or std", s)
}

// The upgrade types upgradeDefaults can hold, one per template.
const (
	UpgradeClusterVersion = "clusterVersion"
	UpgradeImageBased     = "imageBasedGroupUpgrade"
)

// upgradeType returns the type upgradeDefaults configures, or "" for none.
func upgradeType(defaults map[string]any, p version.Profile) (string, error) {
	if len(defaults) == 0 {
		return "", nil
	}
	kind := slices.Sorted(maps.Keys(defaults))[0]
	_, isMap := defaults[kind].(map[string]any)
	switch {
	case len(defaults) > 1 || kind != UpgradeClusterVersion && kind != UpgradeImageBased:
		return "", fmt.Errorf("upgradeDefaults must hold exactly one of %s or %s", UpgradeClusterVersion, UpgradeImageBased)
	case !isMap:
		return "", fmt.Errorf("upgradeDefaults.%s must be a map", kind)
	case kind == UpgradeClusterVersion && !p.ClusterVersionUpgrade:
		return "", fmt.Errorf("O-Cloud Manager %s does not carry out %s upgrades; use %s", p.Release, kind, UpgradeImageBased)
	}
	return kind, nil
}

// Node is one ClusterInstance node default (release-4.22 layout).
type Node struct{ Role string }

// Group is one node group (hwMgmt nodeGroupData, and nodeGroups on 5.1).
type Group struct{ Name, Role string }

// data is what the templates see.
type data struct {
	V                       *Values
	Profile                 version.Profile
	ClusterType             string
	HA                      bool
	Nodes                   []Node
	Groups                  []Group
	PolicyNamespace         string
	TemplateName            string
	ClusterInstanceDefaults string
	PolicyTemplateDefaults  string
	ExtraIPsConfigMap       string
	UpgradeType             string
}

// newData computes the template inputs. v must already be validated.
func newData(v *Values, p version.Profile) *data {
	topology := Topology(v.Topology)
	d := &data{
		V:                       v,
		Profile:                 p,
		PolicyNamespace:         p.PolicyNamespacePrefix + v.Namespace,
		TemplateName:            v.Name + "." + v.Version,
		ClusterInstanceDefaults: v.Name + "-clusterinstance-defaults-" + v.Version,
		PolicyTemplateDefaults:  v.Name + "-policytemplate-defaults-" + v.Version,
	}

	// release-4.22 names the control-plane group "controller"; 5.1 matches
	// nodeGroups by name, and its samples use "master".
	master := Group{Name: "controller", Role: "master"}
	if p.Nodes == version.NodesInGroups {
		master.Name = "master"
	}
	masters, workers := 1, 0
	d.ClusterType = "SNO"
	if topology != SNO {
		d.ClusterType, d.HA, masters = "HighlyAvailable", true, 3
	}
	if topology == Std {
		workers = v.Workers
	}
	d.Groups = []Group{master}
	if workers > 0 {
		d.Groups = append(d.Groups, Group{Name: "worker", Role: "worker"})
	}
	for range masters {
		d.Nodes = append(d.Nodes, Node{Role: "master"})
	}
	for range workers {
		d.Nodes = append(d.Nodes, Node{Role: "worker"})
	}
	if len(v.ExtraIPs) > 0 {
		d.ExtraIPsConfigMap = ExtraIPsConfigMapName(v.Name)
	}
	return d
}

// ExtraIPsConfigMapName is the ConfigMap a template's extraManifestsRefs point
// at to re-add the node's extra addresses at day 0.
func ExtraIPsConfigMapName(name string) string { return name + "-extra-ips" }

// Render renders the template set for a release profile.
func Render(v *Values, p version.Profile) ([]*unstructured.Unstructured, error) {
	if err := v.Validate(); err != nil {
		return nil, err
	}
	tmpl, err := parse(p.TemplateDir)
	if err != nil {
		return nil, err
	}
	d := newData(v, p)
	if d.UpgradeType, err = upgradeType(v.UpgradeDefaults, p); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := tmpl.ExecuteTemplate(&buf, "clustertemplate.yaml.tmpl", d); err != nil {
		return nil, fmt.Errorf("rendering templates for %s: %w", p.Release, err)
	}
	return decode(buf.Bytes())
}

func parse(dir string) (*template.Template, error) {
	tmpl := template.New("").Option("missingkey=error")
	tmpl.Funcs(template.FuncMap{
		"json":   toJSON,
		"yaml":   toYAML,
		"b64":    func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) },
		"indent": indent,
		"include": func(name string, v any) (string, error) {
			var buf bytes.Buffer
			err := tmpl.ExecuteTemplate(&buf, name, v)
			return buf.String(), err
		},
	})
	return tmpl.ParseFS(templates, "templates/*.tmpl", "templates/"+dir+"/*.tmpl")
}

// toJSON quotes a value for YAML; a JSON string is a valid YAML scalar and
// cannot break out of its line.
func toJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

// toYAML renders a value as a block of YAML without the trailing newline, so
// it can be indented into a template.
func toYAML(v any) (string, error) {
	b, err := yaml.Marshal(v)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(string(b), "\n"), nil
}

// indent prefixes every non-empty line with n spaces.
func indent(n int, s string) string {
	pad := strings.Repeat(" ", n)
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if l != "" {
			lines[i] = pad + l
		}
	}
	return strings.Join(lines, "\n")
}

// decode splits a multi-document YAML stream into objects.
func decode(b []byte) ([]*unstructured.Unstructured, error) {
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(b), 4096)
	var objs []*unstructured.Unstructured
	for {
		var raw json.RawMessage
		err := dec.Decode(&raw)
		if errors.Is(err, io.EOF) {
			return objs, nil
		}
		if err != nil {
			return nil, fmt.Errorf("rendered YAML is invalid: %w", err)
		}
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		// UnmarshalJSON keeps integers as int64, as the API server does.
		u := &unstructured.Unstructured{}
		if err := u.UnmarshalJSON(raw); err != nil {
			return nil, fmt.Errorf("rendered object is invalid: %w", err)
		}
		objs = append(objs, u)
	}
}

// Redacted returns copies of objs with Secret data replaced, for printing.
func Redacted(objs []*unstructured.Unstructured) []*unstructured.Unstructured {
	out := make([]*unstructured.Unstructured, len(objs))
	for i, o := range objs {
		out[i] = o
		if o.GetKind() != "Secret" {
			continue
		}
		c := o.DeepCopy()
		secretData, _, _ := unstructured.NestedMap(c.Object, "data")
		for k := range secretData {
			secretData[k] = "REDACTED"
		}
		_ = unstructured.SetNestedMap(c.Object, secretData, "data")
		out[i] = c
	}
	return out
}
