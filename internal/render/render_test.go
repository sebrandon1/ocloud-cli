package render

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sebrandon1/go-toolbox/yamlx"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

var update = flag.Bool("update", false, "rewrite golden files")

func sampleValues(topology Topology) *Values {
	v := &Values{
		Name:           "example",
		Version:        "v4-22-1",
		Topology:       string(topology),
		Release:        "4.22.1",
		ImageSet:       "img4.22.1-x86-64-appsub",
		BaseDomain:     "example.com",
		MachineNetwork: "192.0.2.0/24",
		NTPSources:     []string{"time.example.com"},
		ServerType:     "example-type",
		BootInterface:  "ens3f0",
		RootDisk:       "/dev/disk/by-path/pci-0000:18:00.0-scsi-0:2:0:0",
		SSHPublicKey:   "ssh-ed25519 AAAAexample user@example.com",
		PullSecret:     `{"auths":{"registry.example.com":{"auth":"ZXhhbXBsZQ=="}}}`,
	}
	v.applyDefaults()
	return v
}

func marshalAll(t *testing.T, objs []*unstructured.Unstructured) string {
	t.Helper()
	var docs []string
	for _, o := range objs {
		b, err := yamlx.Marshal(o.Object)
		if err != nil {
			t.Fatal(err)
		}
		docs = append(docs, string(b))
	}
	return strings.Join(docs, "---\n")
}

func TestRenderGolden(t *testing.T) {
	for _, release := range version.Releases() {
		p := version.Profiles[release]
		for _, topology := range Topologies {
			t.Run(release+"-"+string(topology), func(t *testing.T) {
				objs, err := Render(sampleValues(topology), p)
				if err != nil {
					t.Fatalf("Render: %v", err)
				}
				got := marshalAll(t, Redacted(objs))
				golden := filepath.Join("testdata", release+"-"+string(topology)+".yaml")
				if *update {
					if err := os.WriteFile(golden, []byte(got), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				want, err := os.ReadFile(golden)
				if err != nil {
					t.Fatalf("missing golden file (run go test -update): %v", err)
				}
				if got != string(want) {
					t.Errorf("%s differs from rendered output; run go test ./internal/render -update and review the diff", golden)
				}
			})
		}
	}
}

func TestRenderErrors(t *testing.T) {
	p := version.Profiles[version.Default]
	bad := sampleValues(SNO)
	bad.Name = ""
	if _, err := Render(bad, p); err == nil {
		t.Error("invalid values: expected an error")
	}
	p.TemplateDir = "absent"
	if _, err := Render(sampleValues(SNO), p); err == nil {
		t.Error("missing template set: expected an error")
	}
}

func TestRenderSNOShape(t *testing.T) {
	objs, err := Render(sampleValues(SNO), version.Profiles["4.22"])
	if err != nil {
		t.Fatal(err)
	}
	kinds := []string{}
	for _, o := range objs {
		kinds = append(kinds, o.GetKind())
	}
	if strings.Join(kinds, ",") != "Namespace,Namespace,Secret,ConfigMap,ConfigMap,ClusterTemplate" {
		t.Errorf("kinds = %v", kinds)
	}
	// Integers stay int64, as the API server returns them.
	ct := objs[len(objs)-1]
	maxLen, found, err := unstructured.NestedInt64(ct.Object, "spec", "templateParameterSchema", "properties",
		"hwMgmtParameters", "properties", "nodeGroupData", "items", "properties", "name", "minLength")
	if err != nil || !found || maxLen != 1 {
		t.Errorf("minLength = %v (found %v, err %v)", maxLen, found, err)
	}
	// The real pull secret is rendered; only Redacted hides it.
	data, _, _ := unstructured.NestedString(objs[2].Object, "data", ".dockerconfigjson")
	if data == "REDACTED" || data == "" {
		t.Errorf("secret data = %q", data)
	}
	if red, _, _ := unstructured.NestedString(Redacted(objs)[2].Object, "data", ".dockerconfigjson"); red != "REDACTED" {
		t.Errorf("redacted = %q", red)
	}
}

func TestRenderExtraIPs(t *testing.T) {
	p := version.Profiles["4.22"]
	v := sampleValues(SNO)
	v.ExtraIPs = []string{"192.0.2.32", "192.0.2.48"}
	out := marshalAll(t, mustRender(t, v, p))
	if !strings.Contains(out, "extraManifestsRefs:") || !strings.Contains(out, "example-extra-ips") {
		t.Errorf("extraManifestsRefs missing:\n%s", out)
	}
	if !strings.Contains(out, "holdInstallation: false") {
		t.Errorf("defaults not rendered:\n%s", out)
	}
	// Without extra IPs the defaults are unchanged.
	if out := marshalAll(t, mustRender(t, sampleValues(SNO), p)); strings.Contains(out, "extraManifestsRefs") {
		t.Errorf("unexpected extraManifestsRefs:\n%s", out)
	}
}

func TestToYAML(t *testing.T) {
	out, err := toYAML(map[string]any{"a": "b"})
	if err != nil || out != "a: b" {
		t.Errorf("toYAML = %q, %v", out, err)
	}
	// A value yaml cannot represent is an error, not a silent empty block.
	if _, err := toYAML(map[string]any{"f": func() {}}); err == nil {
		t.Error("expected an error for an unsupported value")
	}
}

func TestRenderNodeNetworkConfig(t *testing.T) {
	config := map[string]any{
		"interfaces": []any{map[string]any{
			"name": "ens3f0", "type": "ethernet", "state": "up",
			"ipv4": map[string]any{"enabled": true, "dhcp": false,
				"address": []any{map[string]any{"ip": "192.0.2.77", "prefix-length": int64(24)}}},
		}},
	}
	for _, rel := range []string{"4.22", "5.0"} {
		v := sampleValues(SNO)
		v.NodeNetworkConfig = config
		out := marshalAll(t, mustRender(t, v, version.Profiles[rel]))
		if !strings.Contains(out, "nodeNetwork:") || !strings.Contains(out, "192.0.2.77") {
			t.Errorf("%s: nodeNetwork config missing:\n%s", rel, out)
		}
	}
	if out := marshalAll(t, mustRender(t, sampleValues(SNO), version.Profiles["4.22"])); strings.Contains(out, "192.0.2.77") {
		t.Errorf("unexpected nodeNetwork config:\n%s", out)
	}
}

func mustRender(t *testing.T, v *Values, p version.Profile) []*unstructured.Unstructured {
	t.Helper()
	objs, err := Render(v, p)
	if err != nil {
		t.Fatal(err)
	}
	return objs
}

func TestParseTopology(t *testing.T) {
	for _, tp := range Topologies {
		if got, err := ParseTopology(string(tp)); err != nil || got != tp {
			t.Errorf("ParseTopology(%q) = %q, %v", tp, got, err)
		}
	}
	if _, err := ParseTopology("edge"); err == nil {
		t.Error("expected an error")
	}
}

func TestIndent(t *testing.T) {
	if got := indent(2, "a\n\nb"); got != "  a\n\n  b" {
		t.Errorf("indent = %q", got)
	}
}

func TestDecode(t *testing.T) {
	objs, err := decode([]byte("---\n---\nkind: A\n---\nnull\n"))
	if err != nil || len(objs) != 1 {
		t.Errorf("objs = %v, err = %v", objs, err)
	}
	if _, err := decode([]byte("kind: [")); err == nil {
		t.Error("invalid yaml: expected an error")
	}
	if _, err := decode([]byte("- a\n- b\n")); err == nil {
		t.Error("non-object document: expected an error")
	}
}
