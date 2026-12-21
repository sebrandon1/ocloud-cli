package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func TestGitOpsRenderCommand(t *testing.T) {
	values := writeTemplateValues(t)
	outDir := filepath.Join(t.TempDir(), "out")
	out := mustRun(t, "gitops", "render", "-f", values, "--out", outDir, "--argocd", "--policy-revision", "0123456789abcdef")
	if !strings.Contains(out, "wrote") || !strings.Contains(out, "4.22") {
		t.Errorf("output = %s", out)
	}
	for _, path := range []string{"kustomization.yaml", "provisioningrequest.yaml", "argocd-app.yaml", "gitops.json"} {
		if _, err := os.Stat(filepath.Join(outDir, path)); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
	jsonOut := mustRun(t, "gitops", "render", "-f", values, "--out", outDir, "--force", "-o", "json")
	var manifest ocloud.GitOpsManifest
	if err := json.Unmarshal([]byte(jsonOut), &manifest); err != nil {
		t.Fatalf("json: %v\n%s", err, jsonOut)
	}
	if manifest.Release != "4.22" || len(manifest.Files) == 0 {
		t.Errorf("manifest = %+v", manifest)
	}
}

func TestGitOpsRenderValidation(t *testing.T) {
	values := writeTemplateValues(t)
	dir := t.TempDir()
	if _, err := run(t, "gitops", "render", "-f", values, "--out", filepath.Join(dir, "a"), "--ocm-version", "9.9"); err == nil {
		t.Error("unknown release accepted")
	}
	if _, err := run(t, "gitops", "render", "-f", values, "--out", filepath.Join(dir, "b"), "--uuid", "not-a-uuid"); err == nil {
		t.Error("bad UUID accepted")
	}
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "gitops", "render", "-f", values, "--out", outDir); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Errorf("non-empty output: %v", err)
	}
	if _, err := run(t, "gitops", "render", "-f", filepath.Join(dir, "missing"), "--out", filepath.Join(dir, "c")); err == nil {
		t.Error("missing values accepted")
	}
}

func TestGitOpsExportValuesOnly(t *testing.T) {
	values := writeTemplateValues(t)
	bundle := filepath.Join(t.TempDir(), "values.tar.gz")
	out := mustRun(t, "export", "--bundle", bundle, "--include", "values", "--values", values)
	if !strings.Contains(out, "wrote") {
		t.Errorf("output = %s", out)
	}
	if _, err := os.Stat(bundle); err != nil {
		t.Fatal(err)
	}
	jsonOut := mustRun(t, "gitops", "export", "--bundle", bundle, "--include", "values", "--values", values, "-o", "json")
	var manifest ocloud.BundleManifest
	if err := json.Unmarshal([]byte(jsonOut), &manifest); err != nil {
		t.Fatalf("json: %v\n%s", err, jsonOut)
	}
	if len(manifest.Files) != 1 {
		t.Errorf("files = %+v", manifest.Files)
	}
}

func TestGitOpsExportHub(t *testing.T) {
	cfg := &ocloud.LabConfig{
		Location: ocloud.LocationConfig{Name: "example-location", Address: "1 Example Way"},
		Site:     ocloud.SiteConfig{Name: "example-site"},
		Pool:     ocloud.PoolConfig{Name: "example-pool"},
	}
	clients := kubetest.Clients(nil)
	if _, err := ocloud.Apply(context.Background(), clients.Dyn, cfg, "oran-o2ims", false); err != nil {
		t.Fatal(err)
	}
	useClients(t, clients)
	bundle := filepath.Join(t.TempDir(), "site.tar.gz")
	out := mustRun(t, "export", "--bundle", bundle, "--include", "infra", "--pool", "example-pool")
	if !strings.Contains(out, "wrote") {
		t.Errorf("output = %s", out)
	}

	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no hub") }
	t.Cleanup(func() { newClients = prev })
	if _, err := run(t, "export", "--bundle", filepath.Join(t.TempDir(), "x.tar.gz"), "--include", "infra"); err == nil ||
		!strings.Contains(err.Error(), "no hub") {
		t.Errorf("hub error = %v", err)
	}
}

func TestGitOpsImportCommand(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	if _, err := run(t, "import", "missing.tar.gz"); err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Errorf("missing confirm: %v", err)
	}
	if _, err := run(t, "import", "missing.tar.gz", "--dry-run"); err == nil {
		t.Error("missing bundle accepted")
	}
	values := writeTemplateValues(t)
	bundle := filepath.Join(t.TempDir(), "values.tar.gz")
	mustRun(t, "export", "--bundle", bundle, "--include", "values", "--values", values)
	out := mustRun(t, "import", bundle, "--dry-run")
	if !strings.Contains(out, "none") {
		t.Errorf("output = %s", out)
	}
	out = mustRun(t, "gitops", "import", bundle, "--dry-run")
	if !strings.Contains(out, "none") {
		t.Errorf("gitops output = %s", out)
	}
}

func TestSplitCSVAndNeedsHub(t *testing.T) {
	if got := splitCSV(" infra, ,templates,"); len(got) != 2 || got[0] != "infra" || got[1] != "templates" {
		t.Errorf("splitCSV = %v", got)
	}
	if needsHub([]string{"values"}) {
		t.Error("values-only export should not need a hub")
	}
	if !needsHub([]string{"values", "infra"}) {
		t.Error("infra export needs a hub")
	}
}
