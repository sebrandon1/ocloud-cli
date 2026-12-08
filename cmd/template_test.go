package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
	"github.com/sebrandon1/ocloud-cli/internal/render"
)

const templateValuesYAML = `name: example
version: v4-22-1
release: 4.22.1
imageSet: img4.22.1-x86-64-appsub
baseDomain: example.com
machineNetwork: 192.0.2.0/24
serverType: example-type
bootInterface: ens3f0
pullSecretFile: ps.json
sshPublicKeyFile: key.pub
`

func writeTemplateValues(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"values.yaml": templateValuesYAML,
		"ps.json":     `{"auths":{"registry.example.com":{"auth":"c2VjcmV0"}}}`,
		"key.pub":     "ssh-ed25519 AAAAexample user@example.com\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "values.yaml")
}

func TestTemplateScaffoldExtraIPs(t *testing.T) {
	values := writeTemplateValues(t)
	out := mustRun(t, "template", "scaffold", "-f", values, "--ocm-version", "4.22", "--extra-ips", "192.0.2.32,192.0.2.48")
	if !strings.Contains(out, "extraManifestsRefs:") || !strings.Contains(out, "example-extra-ips") {
		t.Errorf("extra IPs not referenced:\n%s", out)
	}

	var items []map[string]any
	if err := json.Unmarshal([]byte(mustRun(t, "template", "scaffold", "-f", values, "-o", "json")), &items); err != nil {
		t.Fatal(err)
	}
	var cm, defaults map[string]any
	for _, it := range items {
		meta, _ := it["metadata"].(map[string]any)
		if it["kind"] == "ConfigMap" && meta["name"] == "example-extra-ips" {
			cm = it
		}
		if data, ok := it["data"].(map[string]any); ok {
			if s, ok := data["clusterinstance-defaults"].(string); ok && strings.Contains(s, "extraManifestsRefs") {
				defaults = it
			}
		}
	}
	if cm == nil || defaults == nil {
		t.Fatalf("configmap = %v, defaults = %v", cm, defaults)
	}
	meta, _ := cm["metadata"].(map[string]any)
	if meta["namespace"] != "example" {
		t.Errorf("namespace = %v", meta["namespace"])
	}
	if _, err := run(t, "template", "scaffold", "-f", writeTemplateValues(t), "--extra-ips", "nope"); err == nil {
		t.Error("invalid address: expected an error")
	}
}

func TestExtraIPsFlagsApply(t *testing.T) {
	prev := ocloud.LookupHost
	t.Cleanup(func() { ocloud.LookupHost = prev })
	var looked []string
	ocloud.LookupHost = func(host string) ([]string, error) {
		looked = append(looked, host)
		return []string{"192.0.2.10"}, nil
	}

	buf := &bytes.Buffer{}
	v := &render.Values{Name: "spoke", Topology: string(render.SNO), BaseDomain: "example.com"}
	if _, err := (extraIPsFlags{extraIPs: "192.0.2.32,192.0.2.48"}).apply(v, false, buf); err != nil ||
		strings.Join(v.ExtraIPs, ",") != "192.0.2.32,192.0.2.48" || buf.Len() != 0 {
		t.Errorf("extra-ips: %v, %v, %q", err, v.ExtraIPs, buf.String())
	}

	// --from-dns needs the node's own address.
	if _, err := (extraIPsFlags{fromDNS: true}).apply(&render.Values{Name: "spoke", Topology: "sno"}, false, buf); err == nil ||
		!strings.Contains(err.Error(), "--node-ip") {
		t.Errorf("missing node ip: %v", err)
	}

	// The names already point at the node: nothing rendered, and it says so.
	buf.Reset()
	node := &render.Values{Name: "spoke", Topology: "sno", BaseDomain: "example.com"}
	if _, err := (extraIPsFlags{fromDNS: true, nodeIP: "192.0.2.10"}).apply(node, false, buf); err != nil || len(node.ExtraIPs) != 0 ||
		!strings.Contains(buf.String(), "already resolves to the node") {
		t.Errorf("on the node: %v, %v, %q", err, node.ExtraIPs, buf.String())
	}

	// Multi-node values keep their VIPs.
	buf.Reset()
	ha := &render.Values{Name: "spoke", Topology: string(render.Std), BaseDomain: "example.com"}
	if _, err := (extraIPsFlags{fromDNS: true, nodeIP: "192.0.2.10"}).apply(ha, false, buf); err != nil || len(ha.ExtraIPs) != 0 ||
		!strings.Contains(buf.String(), "single-node installs") {
		t.Errorf("multi-node: %v, %q", err, buf.String())
	}

	// The names on VIPs become extra addresses, and --cluster picks the name
	// to resolve when it is not the template's.
	ocloud.LookupHost = func(host string) ([]string, error) {
		looked = append(looked, host)
		if strings.HasPrefix(host, "console") {
			return []string{"192.0.2.48"}, nil
		}
		return []string{"192.0.2.32"}, nil
	}
	looked = nil
	buf.Reset()
	vip := &render.Values{Name: "spoke", Topology: "sno", BaseDomain: "example.com"}
	if _, err := (extraIPsFlags{fromDNS: true, nodeIP: "192.0.2.10", cluster: "cnfdt16"}).apply(vip, false, buf); err != nil ||
		strings.Join(vip.ExtraIPs, ",") != "192.0.2.32,192.0.2.48" {
		t.Errorf("vips: %v, %v", err, vip.ExtraIPs)
	}
	for _, host := range looked {
		if !strings.Contains(host, "cnfdt16.example.com") {
			t.Errorf("looked up %q, want the --cluster name", host)
		}
	}

	// A failed lookup is a warning; the render still happens.
	ocloud.LookupHost = func(string) ([]string, error) { return nil, errors.New("no such host") }
	buf.Reset()
	offline := &render.Values{Name: "spoke", Topology: "sno", BaseDomain: "example.com"}
	if _, err := (extraIPsFlags{fromDNS: true, nodeIP: "192.0.2.10"}).apply(offline, false, buf); err != nil || len(offline.ExtraIPs) != 0 ||
		!strings.Contains(buf.String(), "warning:") {
		t.Errorf("offline: %v, %q", err, buf.String())
	}
}

func TestTemplateScaffoldPrintsRedacted(t *testing.T) {
	out := mustRun(t, "template", "scaffold", "-f", writeTemplateValues(t), "--ocm-version", "5.1")
	if strings.Contains(out, "c2VjcmV0") || !strings.Contains(out, "REDACTED") {
		t.Errorf("pull secret not redacted:\n%s", out)
	}
	if !strings.Contains(out, "nodeGroups:") || strings.Count(out, "\n---\n") != 5 {
		t.Errorf("unexpected 5.1 output:\n%s", out)
	}

	var items []map[string]any
	if err := json.Unmarshal([]byte(mustRun(t, "template", "scaffold", "-f", writeTemplateValues(t), "-o", "json")), &items); err != nil || len(items) != 6 {
		t.Errorf("json items = %d, err = %v", len(items), err)
	}
}

func TestTemplateScaffoldOut(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rendered")
	if out := mustRun(t, "template", "scaffold", "-f", writeTemplateValues(t), "--out", dir); out != "" {
		t.Errorf("stdout = %q, want empty with --out", out)
	}
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode = %v, err = %v", info, err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 6 || entries[2].Name() != "02-secret-pull-secret.yaml" {
		t.Fatalf("entries = %v", entries)
	}
	for _, e := range entries {
		fi, _ := e.Info()
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %v", e.Name(), fi.Mode().Perm())
		}
	}
	// The file keeps the real pull secret.
	b, _ := os.ReadFile(filepath.Join(dir, "02-secret-pull-secret.yaml"))
	if strings.Contains(string(b), "REDACTED") {
		t.Error("--out must write the real secret")
	}
}

func TestTemplateScaffoldOutError(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "template", "scaffold", "-f", writeTemplateValues(t), "--out", filepath.Join(file, "sub")); err == nil {
		t.Error("expected an error")
	}
}

func TestTemplateScaffoldApply(t *testing.T) {
	// The hub runs 5.1, so the 5.1 layout is detected without --ocm-version.
	c := kubetest.Clients(nil,
		kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "oran-o2ims", "o-cloud-manager.v5.1.0", map[string]any{
			"spec": map[string]any{"version": "5.1.0"}, "status": map[string]any{"phase": "Succeeded"},
		}))
	useClients(t, c)
	values := writeTemplateValues(t)

	out := mustRun(t, "template", "scaffold", "-f", values, "--dry-run")
	if strings.Count(out, "would create") != 6 {
		t.Errorf("dry run:\n%s", out)
	}
	out = mustRun(t, "template", "scaffold", "-f", values, "--apply")
	if strings.Count(out, "created") != 6 || !strings.Contains(out, "example.v4-22-1") {
		t.Errorf("apply:\n%s", out)
	}
	cm, err := c.Kube.CoreV1().ConfigMaps("example").Get(t.Context(), "example-clusterinstance-defaults-v4-22-1", metav1.GetOptions{})
	if err != nil || !strings.Contains(cm.Data["clusterinstance-defaults"], "nodeGroups:") {
		t.Errorf("defaults ConfigMap = %v, %v", cm, err)
	}
}

func TestTemplateScaffoldApplyError(t *testing.T) {
	c := kubetest.Clients(nil, kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "example", "example.v4-22-1", map[string]any{
		"spec":   map[string]any{"name": "old"},
		"status": map[string]any{"conditions": []any{map[string]any{"type": "ClusterTemplateValidated", "status": "True"}}},
	}))
	useClients(t, c)
	out, err := run(t, "template", "scaffold", "-f", writeTemplateValues(t), "--apply", "--ocm-version", "4.22")
	if err == nil || !strings.Contains(err.Error(), "already validated") || !strings.Contains(out, "ConfigMap") {
		t.Errorf("out = %s, err = %v", out, err)
	}
}

func TestTemplateScaffoldErrors(t *testing.T) {
	if _, err := run(t, "template", "scaffold", "-f", writeTemplateValues(t), "--ocm-version", "4.20"); err == nil ||
		!strings.Contains(err.Error(), "supported releases") {
		t.Errorf("unknown release err = %v", err)
	}
	if _, err := run(t, "template", "scaffold", "-f", filepath.Join(t.TempDir(), "absent.yaml")); err == nil {
		t.Error("missing values: expected an error")
	}
	bad := writeTemplateValues(t)
	if err := os.WriteFile(bad, []byte(strings.Replace(templateValuesYAML, "192.0.2.0/24", "nope", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "template", "scaffold", "-f", bad); err == nil {
		t.Error("invalid values: expected an error")
	}

	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no hub") }
	t.Cleanup(func() { newClients = prev })
	if _, err := run(t, "template", "scaffold", "-f", writeTemplateValues(t), "--apply"); err == nil || !strings.Contains(err.Error(), "no hub") {
		t.Errorf("client err = %v", err)
	}
}

type failingWriter struct{ after int }

func (w *failingWriter) Write(p []byte) (int, error) {
	if w.after <= 0 {
		return 0, errors.New("write failed")
	}
	w.after--
	return len(p), nil
}

func TestWriteYAMLStreamErrors(t *testing.T) {
	items := []map[string]any{{"kind": "A"}, {"kind": "B"}}
	if err := writeYAMLStream(&failingWriter{}, items); err == nil {
		t.Error("first document: expected an error")
	}
	// The first document succeeds, then the separator fails.
	if err := writeYAMLStream(&failingWriter{after: 1}, items); err == nil {
		t.Error("separator: expected an error")
	}
}

func TestWriteObjectsReadOnlyDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	objs := []*unstructured.Unstructured{kubetest.Obj("v1", "Namespace", "", "example", nil)}
	if err := writeObjects(dir, objs, false); err == nil || !strings.Contains(err.Error(), "writing 00-namespace-example.yaml") {
		t.Errorf("err = %v", err)
	}
}
