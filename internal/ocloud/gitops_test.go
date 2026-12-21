package ocloud

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const testValues = `name: example-sno
version: v4-22-1
namespace: example-sno-v4-22
topology: %s
release: 4.22.1
imageSet: img4.22.1-x86-64-appsub
clusterVersion: v4-22-1
baseDomain: example.com
machineNetwork: 192.0.2.0/24
serverType: example-type
bootInterface: ens3f0
workers: %d
installTimeout: 150m
pullSecretFile: pull-secret.json
sshPublicKeyFile: id_test.pub
`

func writeGitOpsValues(t *testing.T, topology string, workers int) string {
	t.Helper()
	dir := t.TempDir()
	values := strings.Replace(testValues, "%s", topology, 1)
	values = strings.Replace(values, "%d", itoa(workers), 1)
	if err := os.WriteFile(filepath.Join(dir, "values.yaml"), []byte(values), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pull-secret.json"), []byte(`{"auths":{"registry.example.com":{"auth":"c2VjcmV0"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "id_test.pub"), []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITestKey test@example.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "values.yaml")
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var buf [8]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

func renderTestPackage(t *testing.T) *GitOpsPackage {
	t.Helper()
	opts := GitOpsOptions{
		ValuesFile:     writeGitOpsValues(t, "sno", 0),
		PolicyVersion:  "main",
		PolicyRevision: "0123456789abcdef0123456789abcdef01234567",
		ArgoCD:         true,
	}
	pkg, err := RenderGitOps(opts)
	if err != nil {
		t.Fatalf("RenderGitOps: %v", err)
	}
	return pkg
}

func TestRenderGitOpsDeterministicAndRedacted(t *testing.T) {
	first := renderTestPackage(t)
	second := renderTestPackage(t)
	if len(first.Files) != len(second.Files) {
		t.Fatalf("file counts differ: %d vs %d", len(first.Files), len(second.Files))
	}
	for path, data := range first.Files {
		other, ok := second.Files[path]
		if !ok || !bytes.Equal(data, other) {
			t.Errorf("%s is not deterministic", path)
		}
	}
	for _, path := range []string{
		"kustomization.yaml",
		"clustertemplate/kustomization.yaml",
		"policies/kustomization.yaml",
		"provisioningrequest.yaml",
		"argocd-app.yaml",
		gitopsManifestName,
	} {
		if _, ok := first.Files[path]; !ok {
			t.Errorf("missing %s", path)
		}
	}
	secret := string(first.Files["clustertemplate/secret-pull-secret.yaml"])
	if strings.Contains(secret, "c2VjcmV0") || strings.Contains(secret, "auths") {
		t.Errorf("pull Secret payload leaked:\n%s", secret)
	}
	if !strings.Contains(secret, redactedMarker) {
		t.Errorf("pull Secret is not marked redacted:\n%s", secret)
	}
	if len(first.Manifest.Redactions) == 0 {
		t.Error("manifest records no redactions")
	}
	policy := string(first.Files["policies/policy-example-sno-v4-22-1.yaml"])
	if !strings.Contains(policy, "0123456789abcdef0123456789abcdef01234567") {
		t.Errorf("policy revision not recorded:\n%s", policy)
	}
	argo := string(first.Files["argocd-app.yaml"])
	for _, forbidden := range []string{"auths", "password", "token", "kubeconfig"} {
		if strings.Contains(strings.ToLower(argo), forbidden) {
			t.Errorf("Argo CD Application contains %q:\n%s", forbidden, argo)
		}
	}
}

func TestRenderGitOpsReleaseLayouts(t *testing.T) {
	for _, tc := range []struct {
		release string
		want    string
	}{
		{"4.22", "nodes:"},
		{"5.0", "nodeGroups:"},
		{"5.1", "nodeGroups:"},
	} {
		pkg, err := RenderGitOps(GitOpsOptions{
			ValuesFile: writeGitOpsValues(t, "std", 2),
			OCMVersion: tc.release,
			Site:       "example-site",
		})
		if err != nil {
			t.Fatalf("%s: %v", tc.release, err)
		}
		pr := string(pkg.Files["provisioningrequest.yaml"])
		if !strings.Contains(pr, tc.want) {
			t.Errorf("%s: ProvisioningRequest missing %q:\n%s", tc.release, tc.want, pr)
		}
		if tc.release != "4.22" && !strings.Contains(pr, "apiVIPs:") {
			t.Errorf("%s: HA request missing apiVIPs:\n%s", tc.release, pr)
		}
	}
	if _, err := RenderGitOps(GitOpsOptions{
		ValuesFile: writeGitOpsValues(t, "sno", 0),
		OCMVersion: "9.9",
	}); err == nil || !strings.Contains(err.Error(), "no ocloud profile") {
		t.Errorf("unknown release: %v", err)
	}
}

func TestRenderGitOpsPRValues(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pr-values.yaml")
	content := `name: custom-cluster
templateName: example-sno
templateVersion: v4-22-1
templateParameters:
  nodeClusterName: custom-cluster
  oCloudSiteId: example-site
  policyTemplateParameters: {}
  clusterInstanceParameters:
    clusterName: custom-cluster
    nodes:
      - hostName: node1.example.com
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	pkg, err := RenderGitOps(GitOpsOptions{
		ValuesFile:      writeGitOpsValues(t, "sno", 0),
		ProvisionValues: path,
		UUID:            "123e4567-e89b-12d3-a456-426614174000",
	})
	if err != nil {
		t.Fatal(err)
	}
	pr := string(pkg.Files["provisioningrequest.yaml"])
	if !strings.Contains(pr, "name: 123e4567-e89b-12d3-a456-426614174000") || !strings.Contains(pr, "nodeClusterName: custom-cluster") {
		t.Errorf("pr-values not used:\n%s", pr)
	}
}

func TestWriteGitOpsSafety(t *testing.T) {
	pkg := renderTestPackage(t)
	root := filepath.Join(t.TempDir(), "out")
	if err := WriteGitOps(root, pkg, false); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := WriteGitOps(root, pkg, false); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Errorf("overwrite without force: %v", err)
	}
	if err := WriteGitOps(root, pkg, true); err != nil {
		t.Errorf("force overwrite: %v", err)
	}
	evil := &GitOpsPackage{Files: map[string][]byte{"../escape.yaml": []byte("x")}}
	if err := WriteGitOps(filepath.Join(t.TempDir(), "safe"), evil, false); err == nil {
		t.Error("path traversal was not refused")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(root), "escape.yaml")); !os.IsNotExist(err) {
		t.Error("path traversal wrote outside the output root")
	}
}

func TestKustomizeBuildsRenderedPackage(t *testing.T) {
	bin, err := exec.LookPath("kustomize")
	if err != nil {
		if bin, err = exec.LookPath("kubectl"); err != nil {
			t.Skip("kustomize/kubectl not installed")
		}
	}
	pkg := renderTestPackage(t)
	root := t.TempDir()
	if err := WriteGitOps(root, pkg, false); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	if strings.HasSuffix(bin, "kustomize") {
		cmd = exec.CommandContext(ctx, bin, "build", root)
	} else {
		cmd = exec.CommandContext(ctx, bin, "kustomize", root)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("kustomize build: %v\n%s", err, out)
	}
	for _, kind := range []string{"ClusterTemplate", "Policy", "Placement", "ProvisioningRequest"} {
		if !strings.Contains(string(out), "kind: "+kind) {
			t.Errorf("kustomize output missing %s", kind)
		}
	}
}

func TestGitOpsManifestFilesHaveHashes(t *testing.T) {
	pkg := renderTestPackage(t)
	var manifest GitOpsManifest
	if err := json.Unmarshal(pkg.Files[gitopsManifestName], &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.APIVersion != GitOpsAPIVersion || manifest.Kind != GitOpsKind {
		t.Errorf("manifest = %+v", manifest)
	}
	if len(manifest.Files) != len(pkg.Files)-1 {
		t.Errorf("manifest lists %d files, package has %d", len(manifest.Files), len(pkg.Files)-1)
	}
	for _, entry := range manifest.Files {
		if entry.SHA256 != sha256Hex(pkg.Files[entry.Path]) {
			t.Errorf("%s hash mismatch", entry.Path)
		}
	}
}

func TestRedactSecretKeepsKeys(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]any{"name": "s"},
		"data":       map[string]any{"password": "c2VjcmV0"},
	}}
	red := redactSecret(obj)
	values, _, _ := unstructured.NestedStringMap(red.Object, "data")
	if values["password"] != "" {
		t.Errorf("data = %v", values)
	}
	if red.GetAnnotations()[redactedMarker] != "true" {
		t.Errorf("annotations = %v", red.GetAnnotations())
	}
}
