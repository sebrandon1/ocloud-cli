package ocloud

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func checkpointHub(t *testing.T, phase Phase) (*kube.Clients, *unstructured.Unstructured) {
	t.Helper()
	pr := provisioningRequest(prUUID, phase)
	ct := provisionTemplate("True")
	ciDefaults := kubetest.Obj("v1", "ConfigMap", ctNS, "example-ci-defaults-v1", map[string]any{
		"data": map[string]any{
			"clusterinstance-defaults":   goodDefaults,
			"clusterInstallationTimeout": "150m",
		},
	})
	policyDefaults := kubetest.Obj("v1", "ConfigMap", ctNS, "example-pt-defaults-v1", map[string]any{
		"data": map[string]any{"policytemplate-defaults": "x: y\n"},
	})
	return kubetest.Clients(nil, pr, ct, ciDefaults, policyDefaults), pr
}

func checkpointSpec(t *testing.T, pr *unstructured.Unstructured) map[string]any {
	t.Helper()
	spec := nestedMap(pr.Object, "spec")
	if spec == nil {
		t.Fatal("request has no spec")
	}
	return copyMap(spec)
}

func expectedAfter(t *testing.T, pr *unstructured.Unstructured, params map[string]any) map[string]any {
	t.Helper()
	spec := checkpointSpec(t, pr)
	merged := mergePatch(nestedMap(spec, "templateParameters"), params)
	spec["templateParameters"] = merged
	return spec
}

func TestCheckpointCapturesDeclarativeState(t *testing.T) {
	ctx := context.Background()
	clients, pr := checkpointHub(t, PhaseFulfilled)
	dir := t.TempDir()
	cp, path, err := CreateCheckpoint(ctx, clients.Dyn, prUUID, CheckpointOptions{
		Dir: dir, Operation: "manual", Note: "before upgrade", CLIVersion: "test", OCMVersion: "5.1",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if cp.Schema != CheckpointSchema || cp.ProvisioningRequest.Name != prUUID {
		t.Fatalf("checkpoint = %+v", cp)
	}
	if cp.ClusterTemplate == nil || len(cp.ConfigMaps) != 2 {
		t.Fatalf("template/configmaps = %v/%d", cp.ClusterTemplate != nil, len(cp.ConfigMaps))
	}
	if cp.ExpectedSpec != nil {
		t.Error("manual checkpoint has an expected post-mutation spec")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 600", info.Mode().Perm())
	}
	loaded, loadedPath, err := LoadCheckpoint(dir, prUUID, "last")
	if err != nil {
		t.Fatal(err)
	}
	if loadedPath != path {
		t.Errorf("path = %s, want %s", loadedPath, path)
	}
	same, _ := SameJSON(loaded.ProvisioningRequest.Spec, checkpointSpec(t, pr))
	if !same {
		t.Error("loaded spec does not match the request")
	}
	summaries, err := ListCheckpoints(dir, prUUID)
	if err != nil || len(summaries) != 1 {
		t.Fatalf("summaries = %+v, err = %v", summaries, err)
	}
	if summaries[0].Operation != "manual" || summaries[0].Note != "before upgrade" || summaries[0].Objects != 4 {
		t.Errorf("summary = %+v", summaries[0])
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "kind: Secret") || strings.Contains(string(raw), "dockerconfigjson") {
		t.Error("checkpoint contains Secret payloads")
	}
}

func TestCheckpointRedactsSensitiveValues(t *testing.T) {
	ctx := context.Background()
	clients, _ := checkpointHub(t, PhaseFulfilled)
	live, err := clients.Dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, prUUID, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	params := nestedMap(live.Object, "spec", "templateParameters")
	params["apiToken"] = "super-secret-token"
	params["nested"] = map[string]any{"password": "hunter2"}
	if err := unstructured.SetNestedMap(live.Object, params, "spec", "templateParameters"); err != nil {
		t.Fatal(err)
	}
	if _, err := clients.Dyn.Resource(kube.GVRProvisioningRequest).Update(ctx, live, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	cp, _, err := CreateCheckpoint(ctx, clients.Dyn, prUUID, CheckpointOptions{Dir: t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	red := cp.Redacted()
	flat := FlattenPaths(red.ProvisioningRequest.Spec)
	if flat["templateParameters.apiToken"] != "<redacted>" || flat["templateParameters.nested.password"] != "<redacted>" {
		t.Errorf("redacted = %v", flat)
	}
}

func TestAutomaticCheckpointPrecedesMutation(t *testing.T) {
	ctx := context.Background()
	clients, pr := checkpointHub(t, PhaseFulfilled)
	before := checkpointSpec(t, pr)
	dir := t.TempDir()
	params := map[string]any{"nodeClusterName": "changed"}
	_, _, action, err := UpdateProvision(ctx, clients.Dyn, prUUID, params, false, CheckpointOptions{
		Enabled: true, Dir: dir, Operation: "update", CLIVersion: "test", OCMVersion: "5.1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if action != "updated" {
		t.Fatalf("action = %q", action)
	}
	cp, _, err := LoadCheckpoint(dir, prUUID, "last")
	if err != nil {
		t.Fatal(err)
	}
	same, _ := SameJSON(cp.ProvisioningRequest.Spec, before)
	if !same {
		t.Error("checkpoint did not capture the pre-mutation spec")
	}
	live, err := clients.Dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, prUUID, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	same, _ = SameJSON(cp.ExpectedSpec, nestedMap(live.Object, "spec"))
	if !same {
		t.Error("checkpoint did not record the expected post-mutation spec")
	}
}

func TestCheckpointFailureAbortsMutation(t *testing.T) {
	ctx := context.Background()
	clients, pr := checkpointHub(t, PhaseFulfilled)
	before := checkpointSpec(t, pr)
	dir := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(dir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, _, err := UpdateProvision(ctx, clients.Dyn, prUUID, map[string]any{"nodeClusterName": "changed"}, false, CheckpointOptions{
		Enabled: true, Dir: dir, Operation: "update",
	})
	if err == nil || !strings.Contains(err.Error(), "checkpoint") {
		t.Fatalf("err = %v", err)
	}
	live, err := clients.Dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, prUUID, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	same, _ := SameJSON(nestedMap(live.Object, "spec"), before)
	if !same {
		t.Error("mutation ran despite checkpoint failure")
	}
}

func TestRollbackDryRunAndConfirm(t *testing.T) {
	ctx := context.Background()
	clients, pr := checkpointHub(t, PhaseFulfilled)
	before := checkpointSpec(t, pr)
	params := map[string]any{"nodeClusterName": "changed"}
	expected := expectedAfter(t, pr, params)
	dir := t.TempDir()
	if _, _, err := CreateCheckpoint(ctx, clients.Dyn, prUUID, CheckpointOptions{Dir: dir, Operation: "update"}, expected); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := UpdateProvision(ctx, clients.Dyn, prUUID, params, false); err != nil {
		t.Fatal(err)
	}

	result, err := Rollback(ctx, clients.Dyn, RollbackOptions{ID: prUUID, Dir: dir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != "would rollback" || !result.Plan.HasChanges() {
		t.Fatalf("dry-run = %+v", result)
	}
	live, _ := clients.Dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, prUUID, metav1.GetOptions{})
	same, _ := SameJSON(nestedMap(live.Object, "spec"), expected)
	if !same {
		t.Error("dry-run wrote to the request")
	}

	if _, err := Rollback(ctx, clients.Dyn, RollbackOptions{ID: prUUID, Dir: dir}); err == nil {
		t.Fatal("rollback without --confirm succeeded")
	}
	result, err = Rollback(ctx, clients.Dyn, RollbackOptions{ID: prUUID, Dir: dir, Confirm: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != "rolled back" {
		t.Fatalf("action = %q", result.Action)
	}
	live, _ = clients.Dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, prUUID, metav1.GetOptions{})
	same, _ = SameJSON(nestedMap(live.Object, "spec"), before)
	if !same {
		t.Error("rollback did not restore the checkpoint spec")
	}
}

func TestRollbackRefusesDivergence(t *testing.T) {
	ctx := context.Background()
	clients, _ := checkpointHub(t, PhaseFulfilled)
	dir := t.TempDir()
	if _, _, err := CreateCheckpoint(ctx, clients.Dyn, prUUID, CheckpointOptions{Dir: dir}, nil); err != nil {
		t.Fatal(err)
	}
	// A manual checkpoint has no expected post-mutation spec, so any later
	// declarative change is out-of-band.
	if _, _, _, err := UpdateProvision(ctx, clients.Dyn, prUUID, map[string]any{"nodeClusterName": "changed"}, false); err != nil {
		t.Fatal(err)
	}
	result, err := Rollback(ctx, clients.Dyn, RollbackOptions{ID: prUUID, Dir: dir, DryRun: true})
	if err == nil || !strings.Contains(err.Error(), "diverged") {
		t.Fatalf("err = %v", err)
	}
	if result == nil || result.Plan == nil || !result.Plan.HasChanges() {
		t.Fatalf("divergence plan = %+v", result)
	}
}

func TestRollbackPlanShowsTemplateDivergence(t *testing.T) {
	ctx := context.Background()
	clients, _ := checkpointHub(t, PhaseFulfilled)
	dir := t.TempDir()
	if _, _, err := CreateCheckpoint(ctx, clients.Dyn, prUUID, CheckpointOptions{Dir: dir}, nil); err != nil {
		t.Fatal(err)
	}
	ct, err := clients.Dyn.Resource(kube.GVRClusterTemplate).Namespace(ctNS).Get(ctx, "example.v1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ct.Object["spec"].(map[string]any)["release"] = "9.9.9"
	if _, err := clients.Dyn.Resource(kube.GVRClusterTemplate).Namespace(ctNS).Update(ctx, ct, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	cm, err := clients.Dyn.Resource(kube.GVRConfigMap).Namespace(ctNS).Get(ctx, "example-ci-defaults-v1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cm.Object["data"] = map[string]any{"clusterinstance-defaults": "changed: true\n"}
	if _, err := clients.Dyn.Resource(kube.GVRConfigMap).Namespace(ctNS).Update(ctx, cm, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	result, err := Rollback(ctx, clients.Dyn, RollbackOptions{ID: prUUID, Dir: dir, DryRun: true})
	if err == nil || !strings.Contains(err.Error(), "diverged") {
		t.Fatalf("err = %v", err)
	}
	var paths []string
	for _, entry := range result.Plan.Entries {
		paths = append(paths, entry.Object)
	}
	joined := strings.Join(paths, "\n")
	if !strings.Contains(joined, "ClusterTemplate/example.v1") || !strings.Contains(joined, "ConfigMap/example/example-ci-defaults-v1") {
		t.Errorf("plan objects = %s", joined)
	}
}

func TestRollbackRefusesInFlight(t *testing.T) {
	ctx := context.Background()
	clients, _ := checkpointHub(t, PhaseProgressing)
	dir := t.TempDir()
	if _, _, err := CreateCheckpoint(ctx, clients.Dyn, prUUID, CheckpointOptions{Dir: dir}, nil); err != nil {
		t.Fatal(err)
	}
	_, err := Rollback(ctx, clients.Dyn, RollbackOptions{ID: prUUID, Dir: dir, DryRun: true})
	if err == nil || !strings.Contains(err.Error(), "progressing") {
		t.Fatalf("err = %v", err)
	}
}

func TestCheckpointCorruptAndMissing(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := LoadCheckpoint(dir, prUUID, "last"); err == nil {
		t.Fatal("missing checkpoint loaded")
	}
	idDir := filepath.Join(dir, prUUID)
	if err := os.MkdirAll(idDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if summaries, err := ListCheckpoints(dir, prUUID); err != nil || summaries != nil {
		t.Errorf("empty dir list = %v, %v", summaries, err)
	}
	if _, _, err := LoadCheckpoint(dir, prUUID, "last"); err == nil {
		t.Error("empty dir load accepted")
	}
	if err := os.WriteFile(filepath.Join(idDir, "bad.yaml"), []byte("schema: nope\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadCheckpoint(dir, prUUID, "last"); err == nil || !strings.Contains(err.Error(), "unsupported checkpoint schema") {
		t.Fatalf("err = %v", err)
	}
}

func TestCheckpointDirResolution(t *testing.T) {
	t.Setenv("OCLOUD_CHECKPOINT_DIR", "/tmp/checkpoints-env")
	if got := DefaultCheckpointDir(); got != "/tmp/checkpoints-env" {
		t.Errorf("DefaultCheckpointDir = %q", got)
	}
	if got := checkpointDir(""); got != "/tmp/checkpoints-env" {
		t.Errorf("checkpointDir(empty) = %q", got)
	}
	if got := checkpointDir("explicit"); got != "explicit" {
		t.Errorf("checkpointDir(explicit) = %q", got)
	}
	t.Setenv("OCLOUD_CHECKPOINT_DIR", "")
	if got := DefaultCheckpointDir(); got != filepath.Join(".ocloud", "checkpoints") {
		t.Errorf("fallback = %q", got)
	}
}

func TestCheckpointListAndLoadErrors(t *testing.T) {
	dir := t.TempDir()
	if _, err := ListCheckpoints(dir, ""); err == nil {
		t.Error("empty id accepted")
	}
	if summaries, err := ListCheckpoints(dir, "missing"); err != nil || summaries != nil {
		t.Errorf("missing list = %v, %v", summaries, err)
	}
	if _, _, err := LoadCheckpoint(dir, "", "last"); err == nil {
		t.Error("empty id load accepted")
	}
	if _, _, err := LoadCheckpoint(dir, "missing", "last"); err == nil {
		t.Error("missing load accepted")
	}
	idDir := filepath.Join(dir, prUUID)
	if err := os.MkdirAll(idDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if summaries, err := ListCheckpoints(dir, prUUID); err != nil || summaries != nil {
		t.Errorf("empty dir list = %v, %v", summaries, err)
	}
	if _, _, err := LoadCheckpoint(dir, prUUID, "last"); err == nil {
		t.Error("empty dir load accepted")
	}
	if err := os.WriteFile(filepath.Join(idDir, "bad.yaml"), []byte("schema: nope\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ListCheckpoints(dir, prUUID); err == nil {
		t.Error("corrupt list accepted")
	}
	if _, _, err := LoadCheckpoint(dir, prUUID, "absent"); err == nil {
		t.Error("missing timestamp accepted")
	}
}

func TestCheckpointConfigMapReferences(t *testing.T) {
	ctx := context.Background()
	ct := provisionTemplate("True")
	ci := kubetest.Obj("v1", "ConfigMap", ctNS, "example-ci-defaults-v1", map[string]any{
		"data": map[string]any{"clusterinstance-defaults": "extraManifestsRefs:\n  - name: extra\n"},
	})
	extra := kubetest.Obj("v1", "ConfigMap", ctNS, "extra", map[string]any{
		"data": map[string]any{"key": "value"},
	})
	policy := kubetest.Obj("v1", "ConfigMap", ctNS, "example-pt-defaults-v1", map[string]any{
		"data": map[string]any{"policytemplate-defaults": "x: y\n"},
	})
	clients := kubetest.Clients(nil, ct, ci, extra, policy)
	cms, err := checkpointConfigMaps(ctx, clients.Dyn, ct)
	if err != nil {
		t.Fatal(err)
	}
	if len(cms) != 3 {
		t.Fatalf("configmaps = %d, want 3", len(cms))
	}

	bad := kubetest.Obj("v1", "ConfigMap", ctNS, "example-ci-defaults-v1", map[string]any{
		"data": map[string]any{"clusterinstance-defaults": "extraManifestsRefs: ["},
	})
	clients = kubetest.Clients(nil, ct, bad, policy)
	if _, err := checkpointConfigMaps(ctx, clients.Dyn, ct); err == nil {
		t.Error("bad defaults YAML accepted")
	}

	missing := kubetest.Obj("v1", "ConfigMap", ctNS, "example-pt-defaults-v1", map[string]any{})
	clients = kubetest.Clients(nil, ct, missing)
	if _, err := checkpointConfigMaps(ctx, clients.Dyn, ct); err == nil {
		t.Error("missing ConfigMap accepted")
	}
}

func TestRestoreCheckpointDirect(t *testing.T) {
	ctx := context.Background()
	clients, _ := checkpointHub(t, PhaseFulfilled)
	cp, _, err := CreateCheckpoint(ctx, clients.Dyn, prUUID, CheckpointOptions{Dir: t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Add binary data to a captured ConfigMap so the restore exercises it.
	for i := range cp.ConfigMaps {
		if cp.ConfigMaps[i].Name == "example-ci-defaults-v1" {
			cp.ConfigMaps[i].BinaryData = map[string]string{"binary": "AAEC"}
		}
	}
	if err := restoreCheckpoint(ctx, clients.Dyn, cp); err != nil {
		t.Fatal(err)
	}
	cm, err := clients.Dyn.Resource(kube.GVRConfigMap).Namespace(ctNS).Get(ctx, "example-ci-defaults-v1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if binary, _, _ := unstructured.NestedStringMap(cm.Object, "binaryData"); binary["binary"] != "AAEC" {
		t.Errorf("binaryData = %v", binary)
	}

	// Missing objects are reported, not silently skipped.
	missing := cp
	missing.ClusterTemplate = &CheckpointObject{Namespace: ctNS, Name: "absent"}
	if err := restoreCheckpoint(ctx, clients.Dyn, missing); err == nil {
		t.Error("missing ClusterTemplate restored")
	}
	missingCM := cp
	missingCM.ConfigMaps = []CheckpointConfigMap{{Namespace: ctNS, Name: "absent"}}
	if err := restoreCheckpoint(ctx, clients.Dyn, missingCM); err == nil {
		t.Error("missing ConfigMap restored")
	}
	missingPR := cp
	missingPR.ProvisioningRequest.Name = "absent"
	if err := restoreCheckpoint(ctx, clients.Dyn, missingPR); err == nil {
		t.Error("missing ProvisioningRequest restored")
	}
}

func TestCopyValueVariants(t *testing.T) {
	m := copyValue(map[string]string{"a": "b"}).(map[string]string)
	if m["a"] != "b" {
		t.Errorf("map copy = %v", m)
	}
	list := copyValue([]string{"a"}).([]string)
	if len(list) != 1 || list[0] != "a" {
		t.Errorf("slice copy = %v", list)
	}
	if got := copyValue(nil); got != nil {
		t.Errorf("nil copy = %v", got)
	}
}

func TestWriteCheckpointErrors(t *testing.T) {
	dir := t.TempDir()
	cp := &Checkpoint{Schema: CheckpointSchema, ProvisioningRequest: CheckpointObject{Name: "../escape"}}
	if _, err := writeCheckpoint(dir, cp); err == nil {
		t.Error("invalid id accepted")
	}
	cp.ProvisioningRequest.Name = prUUID
	if err := os.WriteFile(filepath.Join(dir, prUUID), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := writeCheckpoint(dir, cp); err == nil {
		t.Error("directory creation over a file accepted")
	}
	bad := &Checkpoint{
		Schema:              CheckpointSchema,
		ProvisioningRequest: CheckpointObject{Name: prUUID, Spec: map[string]any{"bad": func() {}}},
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Error("unmarshalable checkpoint did not panic")
			}
		}()
		_, _ = writeCheckpoint(t.TempDir(), bad)
	}()
}

func TestCheckpointHelperEdges(t *testing.T) {
	if boolInt(false) != 0 || boolInt(true) != 1 {
		t.Error("boolInt")
	}
	if copyUnstructured(nil) != nil {
		t.Error("copyUnstructured(nil)")
	}
	if got := stringMapToAny(nil); got != nil {
		t.Errorf("stringMapToAny(nil) = %v", got)
	}
}

func TestCheckpointTimestampSelection(t *testing.T) {
	ctx := context.Background()
	clients, _ := checkpointHub(t, PhaseFulfilled)
	dir := t.TempDir()
	first, _, err := CreateCheckpoint(ctx, clients.Dyn, prUUID, CheckpointOptions{Dir: dir, Note: "first"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := CreateCheckpoint(ctx, clients.Dyn, prUUID, CheckpointOptions{Dir: dir, Note: "second"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	summaries, err := ListCheckpoints(dir, prUUID)
	if err != nil || len(summaries) != 2 {
		t.Fatalf("summaries = %+v, %v", summaries, err)
	}
	if summaries[0].Note != "second" {
		t.Errorf("newest first = %+v", summaries)
	}
	stamp := checkpointStamp(first.Created)
	loaded, _, err := LoadCheckpoint(dir, prUUID, stamp)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Note != "first" {
		t.Errorf("loaded = %+v", loaded)
	}
	if second.Note != "second" {
		t.Errorf("second = %+v", second)
	}
}

func TestRestoreCheckpointPatchError(t *testing.T) {
	ctx := context.Background()
	clients, _ := checkpointHub(t, PhaseFulfilled)
	cp, _, err := CreateCheckpoint(ctx, clients.Dyn, prUUID, CheckpointOptions{Dir: t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	cp.ProvisioningRequest.Spec["bad"] = func() {}
	if err := restoreCheckpoint(ctx, clients.Dyn, cp); err == nil {
		t.Error("unmarshalable restore spec accepted")
	}
}

func TestRollbackUnchangedAndLoadError(t *testing.T) {
	ctx := context.Background()
	clients, _ := checkpointHub(t, PhaseFulfilled)
	dir := t.TempDir()
	if _, _, err := CreateCheckpoint(ctx, clients.Dyn, prUUID, CheckpointOptions{Dir: dir}, nil); err != nil {
		t.Fatal(err)
	}
	result, err := Rollback(ctx, clients.Dyn, RollbackOptions{ID: prUUID, Dir: dir, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != "unchanged" {
		t.Errorf("action = %q", result.Action)
	}
	if _, err := Rollback(ctx, clients.Dyn, RollbackOptions{ID: prUUID, Dir: t.TempDir(), DryRun: true}); err == nil {
		t.Error("rollback without a checkpoint succeeded")
	}
	if _, err := readCheckpointFile(filepath.Join(dir, "absent.yaml")); err == nil {
		t.Error("missing checkpoint file read")
	}
}

func TestRollbackRefusesUnobservedGeneration(t *testing.T) {
	ctx := context.Background()
	clients, pr := checkpointHub(t, PhaseFulfilled)
	pr.SetGeneration(2)
	if err := unstructured.SetNestedField(pr.Object, int64(1), "status", "observedGeneration"); err != nil {
		t.Fatal(err)
	}
	if _, err := clients.Dyn.Resource(kube.GVRProvisioningRequest).Update(ctx, pr, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if _, _, err := CreateCheckpoint(ctx, clients.Dyn, prUUID, CheckpointOptions{Dir: dir}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Rollback(ctx, clients.Dyn, RollbackOptions{ID: prUUID, Dir: dir, DryRun: true}); err == nil ||
		!strings.Contains(err.Error(), "has not been observed") {
		t.Fatalf("err = %v", err)
	}
}

func TestCreateCheckpointErrors(t *testing.T) {
	ctx := context.Background()
	clients, _ := checkpointHub(t, PhaseFulfilled)
	if _, _, err := CreateCheckpoint(ctx, clients.Dyn, "../bad", CheckpointOptions{}, nil); err == nil {
		t.Error("invalid id accepted")
	}
	if _, _, err := CreateCheckpoint(ctx, clients.Dyn, "missing", CheckpointOptions{}, nil); err == nil {
		t.Error("missing request accepted")
	}
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	pr.Object["spec"].(map[string]any)["templateName"] = "absent"
	pr.Object["spec"].(map[string]any)["templateVersion"] = "v9"
	clients = kubetest.Clients(nil, pr)
	if _, _, err := CreateCheckpoint(ctx, clients.Dyn, prUUID, CheckpointOptions{}, nil); err == nil {
		t.Error("missing template accepted")
	}
}

func TestCheckpointConfigMapMissingAndDuplicate(t *testing.T) {
	ctx := context.Background()
	ct := provisionTemplate("True")
	// Both defaults keys point at the same ConfigMap; it is captured once.
	ct.Object["spec"].(map[string]any)["templateDefaults"] = map[string]any{
		"clusterInstanceDefaults": "shared",
		"policyTemplateDefaults":  "shared",
	}
	shared := kubetest.Obj("v1", "ConfigMap", ctNS, "shared", map[string]any{
		"data": map[string]any{"clusterinstance-defaults": "extraManifestsRefs:\n  - name: absent-extra\n"},
	})
	clients := kubetest.Clients(nil, ct, shared)
	if _, err := checkpointConfigMaps(ctx, clients.Dyn, ct); err == nil {
		t.Error("missing extra manifest ConfigMap accepted")
	}
	// Missing clusterInstanceDefaults.
	clients = kubetest.Clients(nil, ct)
	if _, err := checkpointConfigMaps(ctx, clients.Dyn, ct); err == nil {
		t.Error("missing defaults ConfigMap accepted")
	}
}

func TestWriteCheckpointCollision(t *testing.T) {
	dir := t.TempDir()
	cp := &Checkpoint{
		Schema:              CheckpointSchema,
		Created:             time.Now().UTC(),
		ProvisioningRequest: CheckpointObject{Name: prUUID},
	}
	first, err := writeCheckpoint(dir, cp)
	if err != nil {
		t.Fatal(err)
	}
	second, err := writeCheckpoint(dir, cp)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Errorf("collision overwrote %s", first)
	}
}

func TestReadCheckpointFileErrors(t *testing.T) {
	if _, err := readCheckpointFile(filepath.Join(t.TempDir(), "absent.yaml")); err == nil {
		t.Error("missing file read")
	}
	path := filepath.Join(t.TempDir(), "no-request.yaml")
	if err := os.WriteFile(path, []byte("schema: ocloud.checkpoint/v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readCheckpointFile(path); err == nil {
		t.Error("checkpoint without request accepted")
	}
	var nilCheckpoint *Checkpoint
	if nilCheckpoint.Redacted() != nil {
		t.Error("nil redaction returned a value")
	}
}

func TestRestoreCheckpointTemplatePatchError(t *testing.T) {
	ctx := context.Background()
	clients, _ := checkpointHub(t, PhaseFulfilled)
	cp, _, err := CreateCheckpoint(ctx, clients.Dyn, prUUID, CheckpointOptions{Dir: t.TempDir()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	cp.ClusterTemplate.Spec["bad"] = func() {}
	if err := restoreCheckpoint(ctx, clients.Dyn, cp); err == nil {
		t.Error("unmarshalable ClusterTemplate restore accepted")
	}
}
