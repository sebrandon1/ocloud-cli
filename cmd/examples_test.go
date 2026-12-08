package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

// TestExamplesParse keeps the files the docs and walkthrough point at in step
// with the code. Each example is read the way its command reads it; the ones
// that need a hub run against the fake cluster.
func TestExamplesParse(t *testing.T) {
	examples := filepath.Join("..", "examples")
	useClients(t, kubetest.Clients(nil))

	// The walkthrough's onboarding step: one hierarchy describing a location,
	// a site, a pool and its servers.
	if out, err := run(t, "infra", "apply", "--dry-run", "-f", filepath.Join(examples, "lab.yaml")); err != nil {
		t.Errorf("infra apply: %v\n%s", err, out)
	}

	// The template values render with no hub at all. The example names a pull
	// secret that cannot be committed, so the test copies the values file and
	// supplies the secret next to the copy; pullSecretFile is relative to it.
	dir := t.TempDir()
	values, err := os.ReadFile(filepath.Join(examples, "template-values.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(dir, "template-values.yaml")
	if err := os.WriteFile(copied, values, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pull-secret.json"), []byte(`{"auths":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := run(t, "template", "scaffold", "-f", copied)
	if err != nil {
		t.Fatalf("template scaffold: %v", err)
	}
	if out == "" {
		t.Error("template scaffold printed nothing")
	}

	// Provision values are only parsed here: applying them needs a validated
	// ClusterTemplate, which only a hub has.
	if _, err := ocloud.LoadProvisionValues(filepath.Join(examples, "provision-values.yaml")); err != nil {
		t.Errorf("provision values: %v", err)
	}

	for _, name := range []string{"hardwareprofile-4.22.yaml", "hardwareprofile-5.1.yaml"} {
		if out, err := run(t, "hwprofile", "apply", "--dry-run", "-f", filepath.Join(examples, name)); err != nil {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
	}
}
