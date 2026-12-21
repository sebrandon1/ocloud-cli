package cmd

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func teardownBMH() runtime.Object {
	return kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "pool", "host-a", map[string]any{
		"spec": map[string]any{"bmc": map[string]any{"credentialsName": "bmc-secret"}},
		"status": map[string]any{
			"provisioning": map[string]any{"state": "available"},
		},
	})
}

func teardownObjects(t *testing.T) []runtime.Object {
	t.Helper()
	objects := append(provisionedObjects("fulfilled"), templateObject(), teardownBMH())
	return append(objects,
		kubetest.Obj("v1", "Secret", "pool", "bmc-secret", nil),
		kubetest.Obj("policy.open-cluster-management.io/v1", "Policy", "example", "policy-1", map[string]any{
			"status": map[string]any{"compliant": "Compliant"},
		}),
	)
}

func TestTeardownPlan(t *testing.T) {
	useClients(t, kubetest.Clients(nil, teardownObjects(t)...))
	out := mustRun(t, "teardown", "plan", testUUID)
	for _, want := range []string{
		"Teardown plan for cluster example",
		"ProvisioningRequest/" + testUUID,
		"BareMetalHost/pool/host-a",
		"Secret/pool/bmc-secret",
		"Deletion order:",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("plan missing %q:\n%s", want, out)
		}
	}
}

func TestTeardownPlanJSONAndOrphans(t *testing.T) {
	objects := append(teardownObjects(t),
		kubetest.Obj("clcm.openshift.io/v1alpha1", "NodeAllocationRequest", "oran-o2ims", "orphan-nar", nil))
	useClients(t, kubetest.Clients(nil, objects...))
	out := mustRun(t, "teardown", "plan", testUUID, "--orphans", "-o", "json")
	var plan ocloud.TeardownPlan
	if err := json.Unmarshal([]byte(out), &plan); err != nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
	if plan.Schema != ocloud.TeardownSchema || plan.UUID != testUUID {
		t.Errorf("plan = %+v", plan)
	}
	if len(plan.Nodes) == 0 || len(plan.Steps) == 0 {
		t.Errorf("nodes=%d steps=%d", len(plan.Nodes), len(plan.Steps))
	}
	found := false
	for _, orphan := range plan.Orphans {
		if orphan.Kind == "NodeAllocationRequest" && orphan.Name == "orphan-nar" {
			found = true
		}
	}
	if !found {
		t.Errorf("orphans = %+v", plan.Orphans)
	}
}

func TestTeardownPlanSharedTemplate(t *testing.T) {
	objects := teardownObjects(t)
	other := kubetest.Obj("clcm.openshift.io/v1alpha1", "ProvisioningRequest", "", "other-uuid", map[string]any{
		"spec": map[string]any{"name": "other", "templateName": "example", "templateVersion": "v1"},
	})
	objects = append(objects, other)
	useClients(t, kubetest.Clients(nil, objects...))
	out := mustRun(t, "teardown", "plan", testUUID)
	if !strings.Contains(out, "ClusterTemplate/example/example.v1 [shared]") {
		t.Errorf("shared template not retained:\n%s", out)
	}
}

func TestTeardownApplyRequiresConfirm(t *testing.T) {
	useClients(t, kubetest.Clients(nil, teardownObjects(t)...))
	if _, err := run(t, "teardown", "plan", testUUID, "--apply"); err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Errorf("err = %v", err)
	}
}

func TestTeardownApply(t *testing.T) {
	useClients(t, kubetest.Clients(nil, teardownObjects(t)...))
	out := mustRun(t, "teardown", "plan", testUUID, "--orphans", "--apply", "--confirm", "--interval", "1ms", "--timeout", "1s")
	if !strings.Contains(out, "deleted") || !strings.Contains(out, "released") {
		t.Errorf("apply output:\n%s", out)
	}
}

func TestTeardownApplyJSON(t *testing.T) {
	useClients(t, kubetest.Clients(nil, teardownObjects(t)...))
	out := mustRun(t, "teardown", "plan", testUUID, "--apply", "--confirm", "--interval", "1ms", "--timeout", "1s", "-o", "json")
	var result struct {
		Plan    ocloud.TeardownPlan `json:"plan"`
		Results []ocloud.Result     `json:"results"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
	if result.Plan.UUID != testUUID || len(result.Results) == 0 {
		t.Errorf("result = %+v", result)
	}
}

func TestTeardownApplyRefusesBlockers(t *testing.T) {
	objects := teardownObjects(t)
	pr := objects[0].(*unstructured.Unstructured)
	now := metav1.Now()
	pr.SetDeletionTimestamp(&now)
	useClients(t, kubetest.Clients(nil, objects...))
	_, err := run(t, "teardown", "plan", testUUID, "--apply", "--confirm", "--interval", "1ms", "--timeout", "1s")
	if err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Errorf("err = %v", err)
	}
}

func TestTeardownPlanMissingTarget(t *testing.T) {
	useClients(t, kubetest.Clients(nil, teardownObjects(t)...))
	if _, err := run(t, "teardown", "plan", "missing"); err == nil {
		t.Error("expected an error")
	}
}

func TestPrintTeardownPlanDetails(t *testing.T) {
	var out, errOut bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	plan := &ocloud.TeardownPlan{
		Cluster: "example",
		UUID:    testUUID,
		Nodes: []ocloud.TeardownNode{
			{Kind: "ProvisioningRequest", Name: testUUID, Action: "delete"},
			{Kind: "Secret", Namespace: "pool", Name: "bmc", Action: "retain", Shared: true, Reason: "shared"},
		},
		Steps: []ocloud.TeardownStep{
			{Order: 1, Action: "delete", Kind: "ProvisioningRequest", Name: testUUID},
		},
		Blockers:         []ocloud.TeardownBlocker{{Object: "x", Reason: "blocked"}},
		Orphans:          []ocloud.TeardownNode{{Kind: "AllocatedNode", Namespace: "ns", Name: "orphan", Reason: "owner gone"}},
		CollectionErrors: []string{"events denied"},
	}
	if err := printTeardownPlan(cmd, plan); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Objects:", "[shared]", "Deletion order:", "Blockers:", "Orphan candidates:"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
	if !strings.Contains(errOut.String(), "collection: events denied") {
		t.Errorf("stderr = %s", errOut.String())
	}

	out.Reset()
	if err := printTeardownPlan(cmd, &ocloud.TeardownPlan{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "No objects found.") {
		t.Errorf("empty output = %s", out.String())
	}
}
