package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

const labYAML = `location:
  name: example-location
  address: 1 Example Way
site:
  name: example-site
pool:
  name: example-pool
`

func writeLab(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "lab.yaml")
	if err := os.WriteFile(path, []byte(labYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func useClients(t *testing.T, c *kube.Clients) {
	t.Helper()
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return c, nil }
	t.Cleanup(func() { newClients = prev })
}

func TestInfraApply(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	out := mustRun(t, "infra", "apply", "-f", writeLab(t))
	for _, want := range []string{"created", "Location", "example-location", "ResourcePool"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestInfraApplyJSON(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	out := mustRun(t, "infra", "apply", "-f", writeLab(t), "-o", "json")

	var results []ocloud.Result
	if err := json.Unmarshal([]byte(out), &results); err != nil {
		t.Fatalf("decoding json: %v", err)
	}
	if len(results) != 3 || results[0].Action != "created" {
		t.Errorf("results = %+v", results)
	}
}

func TestInfraApplyDryRun(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	out := mustRun(t, "infra", "apply", "--dry-run", "-f", writeLab(t))
	if !strings.Contains(out, "would create") {
		t.Errorf("output = %s", out)
	}
}

func TestInfraApplyBadFile(t *testing.T) {
	if _, err := run(t, "infra", "apply", "-f", filepath.Join(t.TempDir(), "absent.yaml")); err == nil {
		t.Error("expected an error for a missing file")
	}
}

func TestInfraListEmpty(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	out := mustRun(t, "infra", "list")
	if !strings.Contains(out, "(none)") {
		t.Errorf("output = %s", out)
	}
}

func TestInfraDeleteNeedsConfirm(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	_, err := run(t, "infra", "delete", "-f", writeLab(t))
	if err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Errorf("err = %v, want a --confirm refusal", err)
	}
}

func TestInfraDeleteDryRun(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	out := mustRun(t, "infra", "delete", "--dry-run", "-f", writeLab(t))
	if !strings.Contains(out, "not found") {
		t.Errorf("output = %s", out)
	}
}

func TestInfraDelete(t *testing.T) {
	c := kubetest.Clients(nil)
	useClients(t, c)
	lab := writeLab(t)
	mustRun(t, "infra", "apply", "-f", lab)

	out := mustRun(t, "infra", "delete", "--confirm", "-f", lab)
	if !strings.Contains(out, "deleted") || !strings.Contains(out, "ResourcePool") {
		t.Errorf("output = %s", out)
	}
}

func TestInfraExportRoundTrip(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	mustRun(t, "infra", "apply", "-f", writeLab(t))
	exported := mustRun(t, "infra", "export")
	path := filepath.Join(t.TempDir(), "exported.yaml")
	if err := os.WriteFile(path, []byte(exported), 0o600); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, "infra", "apply", "-f", path, "--dry-run")
	if strings.Count(out, "unchanged") != 3 {
		t.Errorf("round trip:\n%s\nexported:\n%s", out, exported)
	}
}

func TestInfraExportJSONAndErrors(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	if _, err := run(t, "infra", "export"); err == nil || !strings.Contains(err.Error(), "no ResourcePool") {
		t.Errorf("empty hub: %v", err)
	}
	mustRun(t, "infra", "apply", "-f", writeLab(t))
	out := mustRun(t, "infra", "export", "-o", "json")
	var cfg map[string]any
	if err := json.Unmarshal([]byte(out), &cfg); err != nil {
		t.Fatalf("json = %s, %v", out, err)
	}
	if pool, _ := cfg["pool"].(map[string]any); pool == nil || pool["name"] != "example-pool" {
		t.Errorf("json = %s", out)
	}
	// The JSON export applies back unchanged, like the YAML one.
	path := filepath.Join(t.TempDir(), "exported.json")
	if err := os.WriteFile(path, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	if applied := mustRun(t, "infra", "apply", "-f", path, "--dry-run"); strings.Count(applied, "unchanged") != 3 {
		t.Errorf("json round trip:\n%s", applied)
	}
}
