package ocloud

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func driftHub(t *testing.T) *kube.Clients {
	t.Helper()
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	ct := provisionTemplate("True")
	ci := kubetest.Obj("v1", "ConfigMap", ctNS, "example-ci-defaults-v1", map[string]any{
		"data": map[string]any{"clusterinstance-defaults": goodDefaults},
	})
	policy := kubetest.Obj("v1", "ConfigMap", ctNS, "example-pt-defaults-v1", map[string]any{
		"data": map[string]any{"policytemplate-defaults": "x: y\n"},
	})
	nar := kubetest.Obj("clcm.openshift.io/v1alpha1", "NodeAllocationRequest", "oran-o2ims", prUUID, nil)
	return kubetest.Clients(nil, pr, ct, ci, policy, nar)
}

func writeDesired(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "desired.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadDesiredRequest(t *testing.T) {
	values := writeDesired(t, `name: example
templateName: example
templateVersion: v1
templateParameters:
  nodeClusterName: changed
`)
	desired, err := LoadDesiredRequest(values, prUUID)
	if err != nil {
		t.Fatal(err)
	}
	if desired.GetName() != prUUID || nestedString(desired, "spec", "templateParameters", "nodeClusterName") != "changed" {
		t.Errorf("desired = %v", desired.Object)
	}

	manifest := writeDesired(t, `apiVersion: clcm.openshift.io/v1alpha1
kind: ProvisioningRequest
metadata:
  name: `+prUUID+`
  labels:
    env: prod
spec:
  name: example
  templateName: example
  templateVersion: v1
  templateParameters:
    nodeClusterName: example
`)
	desired, err = LoadDesiredRequest(manifest, prUUID)
	if err != nil {
		t.Fatal(err)
	}
	if nestedString(desired, "metadata", "labels", "env") != "prod" {
		t.Errorf("manifest labels = %v", desired.Object["metadata"])
	}

	bad := writeDesired(t, `apiVersion: clcm.openshift.io/v1alpha1
kind: ProvisioningRequest
metadata:
  name: other
spec: {}
`)
	if _, err := LoadDesiredRequest(bad, prUUID); err == nil {
		t.Error("mismatched manifest name accepted")
	}
}

func TestCollectLocalDrift(t *testing.T) {
	ctx := context.Background()
	clients := driftHub(t)
	desired, err := LoadDesiredRequest(writeDesired(t, `name: example
templateName: example
templateVersion: v1
templateParameters:
  nodeClusterName: changed
`), prUUID)
	if err != nil {
		t.Fatal(err)
	}
	result := CollectLocalDrift(ctx, clients.Dyn, prUUID, desired, nil)
	if len(result.CollectionErrors) != 0 {
		t.Fatalf("collection errors = %v", result.CollectionErrors)
	}
	if !hasDriftFinding(result.Findings, "spec.templateParameters.nodeClusterName", "changed", "example") {
		t.Errorf("findings = %+v", result.Findings)
	}
	ignored := CollectLocalDrift(ctx, clients.Dyn, prUUID, desired, []string{"spec.templateParameters"})
	if hasDriftFinding(ignored.Findings, "spec.templateParameters.nodeClusterName", "changed", "example") {
		t.Errorf("ignored path still reported: %+v", ignored.Findings)
	}
	noDesired := CollectLocalDrift(ctx, clients.Dyn, prUUID, nil, nil)
	if len(noDesired.Unknown) == 0 {
		t.Error("missing desired source not reported as unknown")
	}
}

func TestDriftTemplateAndHardwareChecks(t *testing.T) {
	ctx := context.Background()
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	if err := unstructured.SetNestedSlice(pr.Object, []any{
		map[string]any{"name": "controller", "hwProfile": "p1"},
	}, "spec", "templateParameters", "hwMgmtParameters", "nodeGroupData"); err != nil {
		t.Fatal(err)
	}
	profile := hwProfileObj("p1")
	node := kubetest.Obj("clcm.openshift.io/v1alpha1", "AllocatedNode", "oran-o2ims", "node-a", map[string]any{
		"spec": map[string]any{
			"nodeAllocationRequest": prUUID,
			"groupName":             "controller",
			"hwProfile":             "p1",
		},
		"status": map[string]any{"hwProfile": "p2"},
	})
	clients := kubetest.Clients(nil, pr, profile, node)
	result := CollectLocalDrift(ctx, clients.Dyn, prUUID, nil, nil)
	if !hasDriftFinding(result.Findings, "status.hwProfile", "p1", "p2") {
		t.Errorf("hardware findings = %+v", result.Findings)
	}
	if !hasDriftFinding(result.Findings, "spec.templateName", "example.v1", "missing") {
		t.Errorf("missing template not reported: %+v", result.Findings)
	}

	// A missing NodeAllocationRequest for a fulfilled request is drift.
	noNAR := CollectLocalDrift(ctx, clients.Dyn, prUUID, nil, nil)
	if !hasDriftFinding(noNAR.Findings, "metadata.name", "present", "missing") {
		t.Errorf("infra findings = %+v", noNAR.Findings)
	}
}

func TestDriftFixAllowlist(t *testing.T) {
	ctx := context.Background()
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	pr.SetLabels(map[string]string{"env": "dev"})
	if err := unstructured.SetNestedSlice(pr.Object, []any{
		map[string]any{"name": "controller", "hwProfile": "p1"},
	}, "spec", "templateParameters", "hwMgmtParameters", "nodeGroupData"); err != nil {
		t.Fatal(err)
	}
	clients := kubetest.Clients(nil, pr)
	desired := pr.DeepCopy()
	desired.SetLabels(map[string]string{"env": "prod"})
	desired.Object["spec"].(map[string]any)["templateParameters"].(map[string]any)["clusterInstanceParameters"] = map[string]any{
		"clusterName": "should-not-be-applied",
	}
	if err := unstructured.SetNestedSlice(desired.Object, []any{
		map[string]any{"name": "controller", "hwProfile": "p2"},
	}, "spec", "templateParameters", "hwMgmtParameters", "nodeGroupData"); err != nil {
		t.Fatal(err)
	}

	plan, err := FixPlan(ctx, clients.Dyn, prUUID, desired, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, entry := range plan.Entries {
		paths = append(paths, entry.Path)
	}
	joined := strings.Join(paths, "\n")
	if !strings.Contains(joined, "metadata.labels.env") || !strings.Contains(joined, "hwMgmtParameters.nodeGroupData[0].hwProfile") {
		t.Errorf("fix plan paths = %s", joined)
	}
	if strings.Contains(joined, "clusterInstanceParameters") {
		t.Errorf("fix plan includes unapproved fields: %s", joined)
	}

	if _, err := ApplyFixPlan(ctx, clients.Dyn, prUUID, desired, "", nil, false); err == nil {
		t.Fatal("unconfirmed fix succeeded")
	}
	if _, err := ApplyFixPlan(ctx, clients.Dyn, prUUID, desired, "", nil, true); err != nil {
		t.Fatal(err)
	}
	live, _ := clients.Dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, prUUID, metav1.GetOptions{})
	if live.GetLabels()["env"] != "prod" {
		t.Errorf("labels = %v", live.GetLabels())
	}
	groups, _, _ := unstructured.NestedSlice(live.Object, "spec", "templateParameters", "hwMgmtParameters", "nodeGroupData")
	if len(groups) != 1 || groups[0].(map[string]any)["hwProfile"] != "p2" {
		t.Errorf("hwMgmtParameters = %v", groups)
	}
	if _, found, _ := unstructured.NestedMap(live.Object, "spec", "templateParameters", "clusterInstanceParameters"); found {
		t.Error("fix applied clusterInstanceParameters")
	}
}

func TestDriftFixResourceVersion(t *testing.T) {
	ctx := context.Background()
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	pr.SetResourceVersion("1")
	clients := kubetest.Clients(nil, pr)
	desired := pr.DeepCopy()
	desired.SetLabels(map[string]string{"env": "prod"})
	if _, err := FixPlan(ctx, clients.Dyn, prUUID, desired, "2", nil); err == nil ||
		!strings.Contains(err.Error(), "changed after collection") {
		t.Fatalf("err = %v", err)
	}
}

func TestCompareHubSnapshots(t *testing.T) {
	baseline := map[string]string{
		"ocm.version":           "5.1",
		"inventory.ingressHost": "baseline.example.com",
		"inventory.ready":       "true",
	}
	targets := map[string]map[string]string{
		"hub-a": {
			"ocm.version":           "5.1",
			"inventory.ingressHost": "hub-a.example.com",
			"inventory.ready":       "true",
		},
		"hub-b": {
			"ocm.version":           "5.0",
			"inventory.ingressHost": "hub-b.example.com",
			"inventory.ready":       "false",
		},
	}
	report := CompareHubSnapshots("hub-a", baseline, targets, nil)
	if report.Summary.Total != 2 || report.Summary.Drifted != 1 {
		t.Fatalf("summary = %+v", report.Summary)
	}
	if len(report.Results["hub-a"].Findings) != 0 {
		t.Errorf("baseline findings = %+v", report.Results["hub-a"].Findings)
	}
	if !hasDriftFinding(report.Results["hub-b"].Findings, "ocm.version", "5.1", "5.0") {
		t.Errorf("hub-b findings = %+v", report.Results["hub-b"].Findings)
	}
	if !hasDriftFinding(report.Results["hub-b"].Findings, "inventory.ready", "true", "false") {
		t.Errorf("hub-b readiness = %+v", report.Results["hub-b"].Findings)
	}
	if report.ExitCode() != 2 {
		t.Errorf("exit = %d", report.ExitCode())
	}
	clean := CompareHubSnapshots("hub-a", baseline, map[string]map[string]string{"hub-a": baseline}, nil)
	if clean.ExitCode() != 0 {
		t.Errorf("clean exit = %d", clean.ExitCode())
	}
}

func TestCollectHubSnapshot(t *testing.T) {
	ctx := context.Background()
	csv := kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "oran-o2ims", "o-cloud-manager.v5.1.0", map[string]any{
		"spec":   map[string]any{"version": "5.1.0"},
		"status": map[string]any{"phase": "Succeeded"},
	})
	inventory := kubetest.Obj("ocloud.openshift.io/v1alpha1", "Inventory", "oran-o2ims", "inventory", map[string]any{
		"spec": map[string]any{
			"cloudID": "cloud-1",
			"smo":     map[string]any{"url": "https://smo.example.com"},
		},
		"status": map[string]any{"conditions": []any{
			map[string]any{"type": "Ready", "status": "True"},
		}},
	})
	clients := kubetest.Clients(nil, csv, inventory)
	snapshot, err := CollectHubSnapshot(ctx, clients)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot["ocm.version"] != "5.1.0" || snapshot["inventory.smo.url"] != "https://smo.example.com" {
		t.Errorf("snapshot = %v", snapshot)
	}
}

func hasDriftFinding(findings []DriftFinding, path string, desired, live any) bool {
	for _, finding := range findings {
		if finding.Path == path && finding.Desired == desired && finding.Live == live {
			return true
		}
	}
	return false
}

func nestedString(u *unstructured.Unstructured, fields ...string) string {
	value, _, _ := unstructured.NestedString(u.Object, fields...)
	return value
}

func TestDriftHelpers(t *testing.T) {
	if !(DriftResult{Findings: []DriftFinding{{Path: "x"}}}).HasDrift() {
		t.Error("findings should count as drift")
	}
	if (DriftResult{}).HasDrift() {
		t.Error("empty result should not drift")
	}
	report := NewDriftReport(map[string]DriftResult{
		"b": {Findings: []DriftFinding{{Path: "x"}}},
		"a": {},
	})
	if keys := report.SortedResultKeys(); len(keys) != 2 || keys[0] != "a" || keys[1] != "b" {
		t.Errorf("keys = %v", keys)
	}
	if report.ExitCode() != 2 {
		t.Errorf("exit = %d", report.ExitCode())
	}
	if driftSeverity("spec.templateParameters.clusterInstanceParameters.clusterName") != DriftError ||
		driftSeverity("spec.templateName") != DriftError ||
		driftSeverity("metadata.labels.env") != DriftInfo ||
		driftSeverity("spec.other") != DriftWarn {
		t.Error("driftSeverity mapping")
	}
	if hubDriftSeverity("ocm.version") != DriftError || hubDriftSeverity("inventory.reason") != DriftWarn {
		t.Error("hubDriftSeverity mapping")
	}
	if driftCopyUnstructured(nil) != nil || driftCopyMap(nil) != nil || driftStringMapToAny(nil) != nil {
		t.Error("nil helpers")
	}
	if groupProfile(nil, "controller") != "" {
		t.Error("empty groupProfile")
	}
	u := &unstructured.Unstructured{Object: map[string]any{}}
	setNestedStringMap(u, []string{"metadata", "labels"}, map[string]string{"env": "prod"})
	if nestedString(u, "metadata", "labels", "env") != "prod" {
		t.Errorf("setNestedStringMap = %v", u.Object)
	}
}

func TestMetadataDriftAndIgnore(t *testing.T) {
	live := provisioningRequest(prUUID, PhaseFulfilled)
	live.SetLabels(map[string]string{"env": "dev", "keep": "same"})
	desired := live.DeepCopy()
	desired.SetLabels(map[string]string{"env": "prod", "keep": "same"})
	findings := metadataDrift(live, desired, "labels", nil)
	if len(findings) != 1 || findings[0].Path != "metadata.labels.env" {
		t.Fatalf("findings = %+v", findings)
	}
	if got := metadataDrift(live, desired, "labels", []string{"metadata.labels.env"}); len(got) != 0 {
		t.Errorf("ignored = %+v", got)
	}
}

func TestLoadDesiredRequestBranches(t *testing.T) {
	manifest := writeDesired(t, `metadata:
  name: `+prUUID+`
spec:
  name: example
  templateName: example
  templateVersion: v1
`)
	if _, err := LoadDesiredRequest(manifest, prUUID); err != nil {
		t.Errorf("manifest without kind: %v", err)
	}
	bad := writeDesired(t, "not: [valid")
	if _, err := LoadDesiredRequest(bad, prUUID); err == nil {
		t.Error("invalid YAML accepted")
	}
}

func TestDriftFixNoChanges(t *testing.T) {
	ctx := context.Background()
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	clients := kubetest.Clients(nil, pr)
	desired := pr.DeepCopy()
	plan, err := FixPlan(ctx, clients.Dyn, prUUID, desired, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if plan.HasChanges() {
		t.Errorf("plan = %+v", plan)
	}
	if _, err := ApplyFixPlan(ctx, clients.Dyn, prUUID, desired, "", nil, true); err != nil {
		t.Fatal(err)
	}
}

func TestDriftHardwareAndTemplateEdges(t *testing.T) {
	ctx := context.Background()
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	if err := unstructured.SetNestedSlice(pr.Object, []any{
		map[string]any{"name": "controller", "hwProfile": "missing-profile"},
	}, "spec", "templateParameters", "hwMgmtParameters", "nodeGroupData"); err != nil {
		t.Fatal(err)
	}
	node := kubetest.Obj("clcm.openshift.io/v1alpha1", "AllocatedNode", "oran-o2ims", "node-a", map[string]any{
		"spec": map[string]any{
			"nodeAllocationRequest": prUUID,
			"groupName":             "worker",
			"hwProfile":             "p1",
		},
	})
	clients := kubetest.Clients(nil, pr, node)
	result := CollectLocalDrift(ctx, clients.Dyn, prUUID, nil, nil)
	if !hasDriftFinding(result.Findings, "spec.templateParameters.hwMgmtParameters.nodeGroupData[0].hwProfile", "missing-profile", "missing") {
		t.Errorf("missing profile not reported: %+v", result.Findings)
	}
	empty := provisioningRequest(prUUID, PhaseFulfilled)
	empty.Object["spec"].(map[string]any)["templateName"] = ""
	if got := checkTemplateDrift(ctx, clients.Dyn, empty); len(got) != 0 {
		t.Errorf("empty template name = %+v", got)
	}
}

func TestCollectHubSnapshotNoInventory(t *testing.T) {
	ctx := context.Background()
	clients := kubetest.Clients(nil)
	snapshot, err := CollectHubSnapshot(ctx, clients)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot["inventory.present"] != "false" {
		t.Errorf("snapshot = %v", snapshot)
	}
}

func TestCompareHubSnapshotsMissingKeys(t *testing.T) {
	baseline := map[string]string{"ocm.version": "5.1", "extra": "base"}
	targets := map[string]map[string]string{
		"hub-b": {"ocm.version": "5.1", "targetOnly": "x"},
	}
	report := CompareHubSnapshots("hub-a", baseline, targets, []string{"extra", "targetOnly"})
	if len(report.Results["hub-b"].Findings) != 0 {
		t.Errorf("ignored keys reported: %+v", report.Results["hub-b"].Findings)
	}
	report = CompareHubSnapshots("hub-a", baseline, targets, nil)
	if !hasDriftFinding(report.Results["hub-b"].Findings, "extra", "base", "<missing>") {
		t.Errorf("missing key = %+v", report.Results["hub-b"].Findings)
	}
	if !hasDriftFinding(report.Results["hub-b"].Findings, "targetOnly", "<missing>", "x") {
		t.Errorf("extra key = %+v", report.Results["hub-b"].Findings)
	}
}

func TestApplyFixPlanPatchError(t *testing.T) {
	ctx := context.Background()
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	pr.SetLabels(map[string]string{"env": "dev"})
	clients := kubetest.Clients(nil, pr)
	desired := pr.DeepCopy()
	desired.SetLabels(map[string]string{"env": "prod"})
	fake := clients.Dyn.(*dynfake.FakeDynamicClient)
	fake.PrependReactor("patch", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("patch failed")
	})
	if _, err := ApplyFixPlan(ctx, clients.Dyn, prUUID, desired, "", nil, true); err == nil ||
		!strings.Contains(err.Error(), "patch failed") {
		t.Fatalf("err = %v", err)
	}
}
