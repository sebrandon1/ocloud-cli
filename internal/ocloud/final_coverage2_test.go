package ocloud

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func TestLoadDesiredRequestReadErrors(t *testing.T) {
	if _, err := LoadDesiredRequest(filepath.Join(t.TempDir(), "missing"), prUUID); err == nil {
		t.Error("missing desired file accepted")
	}
	bad := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(bad, []byte("not: [valid"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDesiredRequest(bad, prUUID); err == nil {
		t.Error("invalid desired YAML accepted")
	}
}

func TestCheckpointConfigMapEdgeCases(t *testing.T) {
	ctx := context.Background()
	ct := provisionTemplate("True")
	ct.Object["spec"].(map[string]any)["templateDefaults"] = map[string]any{
		"clusterInstanceDefaults": "",
		"policyTemplateDefaults":  "shared",
	}
	shared := kubetest.Obj("v1", "ConfigMap", ctNS, "shared", map[string]any{
		"data": map[string]any{"clusterinstance-defaults": "extraManifestsRefs:\n  - name: \"\"\n  - name: shared\n"},
	})
	clients := kubetest.Clients(nil, ct, shared)
	cms, err := checkpointConfigMaps(ctx, clients.Dyn, ct)
	if err != nil {
		t.Fatal(err)
	}
	if len(cms) != 1 {
		t.Errorf("configmaps = %d", len(cms))
	}
}

func TestCheckpointReadDirErrors(t *testing.T) {
	dir := t.TempDir()
	idDir := filepath.Join(dir, prUUID)
	if err := os.WriteFile(idDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ListCheckpoints(dir, prUUID); err == nil {
		t.Error("list over a file accepted")
	}
	if _, _, err := LoadCheckpoint(dir, prUUID, "last"); err == nil {
		t.Error("load over a file accepted")
	}
}

func TestCheckpointMalformedYAML(t *testing.T) {
	dir := t.TempDir()
	idDir := filepath.Join(dir, prUUID)
	if err := os.MkdirAll(idDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(idDir, "bad.yaml"), []byte("not: [valid"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadCheckpoint(dir, prUUID, "last"); err == nil {
		t.Error("malformed checkpoint accepted")
	}
}

func TestDriftMetadataEdges(t *testing.T) {
	live := provisioningRequest(prUUID, PhaseFulfilled)
	desired := live.DeepCopy()
	desired.SetLabels(map[string]string{"env": "prod"})
	findings := metadataDrift(live, desired, "labels", nil)
	if len(findings) != 1 || findings[0].Path != "metadata.labels.env" {
		t.Errorf("findings = %+v", findings)
	}
	if got := metadataDrift(live, desired, "labels", []string{"metadata.labels"}); len(got) != 0 {
		t.Errorf("ignored = %+v", got)
	}
}
