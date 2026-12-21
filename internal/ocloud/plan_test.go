package ocloud

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

func planTestRequest(params map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "clcm.openshift.io/v1alpha1",
		"kind":       "ProvisioningRequest",
		"metadata":   map[string]any{"name": prUUID},
		"spec": map[string]any{
			"name":               "example",
			"templateName":       "example",
			"templateVersion":    "v1",
			"templateParameters": params,
		},
	}}
}

func TestBuildPlanLifecycle(t *testing.T) {
	current := planTestRequest(map[string]any{
		"keep":   "same",
		"change": "old",
		"remove": "gone",
		"nested": []any{map[string]any{"value": "a"}},
	})
	desired := current.DeepCopy()
	spec := desired.Object["spec"].(map[string]any)
	spec["templateParameters"] = map[string]any{
		"keep":   "same",
		"change": "new",
		"add":    "fresh",
		"nested": []any{map[string]any{"value": "b"}},
	}

	plan := BuildPlan("update", prUUID, current, desired)
	if !plan.HasChanges() {
		t.Fatal("expected changes")
	}
	got := map[string]PlanAction{}
	for _, entry := range plan.Entries {
		got[entry.Path] = entry.Action
	}
	want := map[string]PlanAction{
		"spec.templateParameters.add":             PlanCreate,
		"spec.templateParameters.change":          PlanChange,
		"spec.templateParameters.remove":          PlanRemove,
		"spec.templateParameters.nested[0].value": PlanChange,
	}
	for path, action := range want {
		if got[path] != action {
			t.Errorf("%s action = %q, want %q (all: %v)", path, got[path], action, got)
		}
	}

	noop := BuildPlan("update", prUUID, current, current.DeepCopy())
	if noop.HasChanges() || len(noop.Entries) != 1 || noop.Entries[0].Action != PlanNoop {
		t.Errorf("noop = %+v", noop)
	}

	create := BuildPlan("create", prUUID, nil, desired)
	if len(create.Entries) != 1 || create.Entries[0].Action != PlanCreate || create.Entries[0].Path != "" {
		t.Errorf("create = %+v", create)
	}
	remove := BuildPlan("delete", prUUID, current, nil)
	if len(remove.Entries) != 1 || remove.Entries[0].Action != PlanRemove || remove.Entries[0].Path != "" {
		t.Errorf("remove = %+v", remove)
	}
}

func TestPlanRedactsSensitiveValues(t *testing.T) {
	current := planTestRequest(map[string]any{
		"pullSecret": "old-secret",
		"nested":     map[string]any{"apiToken": "old-token"},
	})
	desired := current.DeepCopy()
	desired.Object["spec"].(map[string]any)["templateParameters"] = map[string]any{
		"pullSecret": "new-secret",
		"nested":     map[string]any{"apiToken": "new-token"},
	}
	plan := BuildPlan("update", prUUID, current, desired)
	for _, entry := range plan.Entries {
		if entry.Before != "<redacted>" || entry.After != "<redacted>" {
			t.Errorf("%s was not redacted: %+v", entry.Path, entry)
		}
	}
	diff := strings.Join(plan.LegacyDiff(), "\n")
	if strings.Contains(diff, "old-secret") || strings.Contains(diff, "new-token") {
		t.Errorf("legacy diff leaked a secret: %s", diff)
	}
}

func TestPlanUpdateProvisionUsesTemplateValidation(t *testing.T) {
	ctx := context.Background()
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	ct := provisionTemplate("True")
	c := kubetest.Clients(nil, pr, ct)

	plan, err := PlanUpdateProvision(ctx, c.Dyn, prUUID, map[string]any{"nodeClusterName": "new"})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Operation != "update" || !plan.HasChanges() {
		t.Fatalf("plan = %+v", plan)
	}
	if diff := strings.Join(plan.LegacyDiff(), "\n"); !strings.Contains(diff, "templateParameters.nodeClusterName: example -> new") {
		t.Errorf("diff = %s", diff)
	}

	plan, err = PlanUpdateProvision(ctx, c.Dyn, prUUID, map[string]any{"replicas": int64(9)})
	if err == nil || !strings.Contains(err.Error(), "schema") {
		t.Fatalf("schema error = %v", err)
	}
	if plan == nil || !plan.HasChanges() {
		t.Errorf("a rejected plan should still show its diff: %+v", plan)
	}
}

func TestPlanCreateProvision(t *testing.T) {
	ctx := context.Background()
	ct := provisionTemplate("True")
	c := kubetest.Clients(nil, ct)
	values := provisionValues()
	values.UUID = prUUID

	id, fresh, plan, err := PlanCreateProvision(ctx, c.Dyn, values, "")
	if err != nil || id != prUUID || fresh {
		t.Fatalf("id=%q fresh=%v err=%v", id, fresh, err)
	}
	if len(plan.Entries) != 1 || plan.Entries[0].Action != PlanCreate {
		t.Fatalf("plan = %+v", plan)
	}

	existing := provisioningRequest(prUUID, PhaseFulfilled)
	c = kubetest.Clients(nil, ct, existing)
	values = provisionValues()
	values.UUID = prUUID
	values.TemplateParameters["nodeClusterName"] = "different"
	_, _, plan, err = PlanCreateProvision(ctx, c.Dyn, values, "")
	if err != nil {
		t.Fatal(err)
	}
	if !plan.HasChanges() || len(plan.Warnings) == 0 || !strings.Contains(plan.Warnings[0], "refuses") {
		t.Errorf("existing request plan = %+v", plan)
	}
}

func TestPlanUpgradeMechanism(t *testing.T) {
	ctx := context.Background()
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	_ = unstructured.SetNestedField(pr.Object, "spoke", "status", "extensions", "clusterDetails", "name")
	v2 := clusterTemplate("True", nil)
	v2.SetName("example.v2")
	_ = unstructured.SetNestedField(v2.Object, "v2", "spec", "version")
	_ = unstructured.SetNestedField(v2.Object, "4.22.2", "spec", "release")
	_ = unstructured.SetNestedMap(v2.Object, map[string]any{
		"imageBasedGroupUpgrade": map[string]any{},
	}, "spec", "templateDefaults", "upgradeDefaults")
	mc := kubetest.Obj("cluster.open-cluster-management.io/v1", "ManagedCluster", "", "spoke", nil)
	mc.SetLabels(map[string]string{labelOpenShiftVersion: "4.22.1"})
	c := kubetest.Clients(nil, pr, v2, mc)

	plan, err := PlanUpgradeProvision(ctx, c.Dyn, version.Profiles["4.22"], prUUID, "v2")
	if err != nil {
		t.Fatal(err)
	}
	if plan.UpgradeMechanism != "IBGU" {
		t.Errorf("mechanism = %q", plan.UpgradeMechanism)
	}
	found := false
	for _, entry := range plan.Entries {
		if entry.Path == "spec.templateVersion" {
			found = true
			if entry.Before != "v1" || entry.After != "v2" || !strings.Contains(entry.Reason, "ClusterTemplate") {
				t.Errorf("entry = %+v", entry)
			}
		}
	}
	if !found {
		t.Errorf("entries = %+v", plan.Entries)
	}
}

func TestPlanChangeHardwareProfile(t *testing.T) {
	ctx := context.Background()
	c := hwHub(t, map[string]any{"nodeClusterName": "a"})
	plan, err := PlanChangeHardwareProfile(ctx, c.Dyn, prUUID, "controller", "p2")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Operation != "hwprofile-change" || !plan.HasChanges() {
		t.Fatalf("plan = %+v", plan)
	}
	found := false
	for _, entry := range plan.Entries {
		if strings.Contains(entry.Path, "hwMgmtParameters.nodeGroupData") {
			found = true
		}
	}
	if !found {
		t.Errorf("entries = %+v", plan.Entries)
	}
}

func TestPlanNilAndEmptyObjects(t *testing.T) {
	var nilPlan *Plan
	if nilPlan.HasChanges() {
		t.Error("nil plan has changes")
	}
	empty := &unstructured.Unstructured{Object: map[string]any{}}
	if got := planObject(empty); got != "ProvisioningRequest/" {
		t.Errorf("empty object = %q", got)
	}
	var nilUpdate *mutationPlan
	if _, _, _, err := nilUpdate.apply(context.Background(), nil, "id", false); err == nil {
		t.Error("nil update plan: expected an error")
	}
}

func TestPlanUpdateWithoutSpec(t *testing.T) {
	pr := kubetest.Obj("clcm.openshift.io/v1alpha1", "ProvisioningRequest", "", prUUID, nil)
	c := kubetest.Clients(nil, pr)
	plan, err := PlanUpdateProvision(context.Background(), c.Dyn, prUUID, map[string]any{"x": "y"})
	if err == nil {
		t.Error("expected the missing template to fail")
	}
	if plan == nil || !plan.HasChanges() {
		t.Errorf("plan = %+v", plan)
	}
}

func TestPlanCreateErrors(t *testing.T) {
	ctx := context.Background()
	values := provisionValues()
	values.UUID = prUUID
	if _, _, plan, err := PlanCreateProvision(ctx, kubetest.Clients(nil).Dyn, values, ""); err == nil || plan != nil {
		t.Errorf("missing template: plan=%+v err=%v", plan, err)
	}

	existing := provisioningRequest(otherUUID, PhaseFulfilled)
	c := kubetest.Clients(nil, provisionTemplate("True"), existing)
	values = provisionValues()
	values.UUID = prUUID
	if _, _, plan, err := PlanCreateProvision(ctx, c.Dyn, values, ""); err == nil || plan != nil {
		t.Errorf("conflicting UUID: plan=%+v err=%v", plan, err)
	}
}

func TestPlanCreateNoChanges(t *testing.T) {
	ctx := context.Background()
	existing := provisioningRequest(prUUID, PhaseFulfilled)
	c := kubetest.Clients(nil, provisionTemplate("True"), existing)
	values := provisionValues()
	values.UUID = prUUID
	_, _, plan, err := PlanCreateProvision(ctx, c.Dyn, values, "")
	if err != nil {
		t.Fatal(err)
	}
	if plan.HasChanges() || len(plan.Warnings) != 0 {
		t.Errorf("identical request should be a clean no-op: %+v", plan)
	}
}

func TestPlanCreateReadError(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil, provisionTemplate("True"))
	fake := c.Dyn.(*dynfake.FakeDynamicClient)
	fake.PrependReactor("get", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("API unavailable")
	})
	values := provisionValues()
	values.UUID = prUUID
	_, _, plan, err := PlanCreateProvision(ctx, c.Dyn, values, "")
	if err == nil || !strings.Contains(err.Error(), "reading ProvisioningRequest") {
		t.Fatalf("err = %v", err)
	}
	if plan != nil {
		t.Errorf("plan = %+v", plan)
	}
}

func TestLegacyDiffNilPlan(t *testing.T) {
	var plan *Plan
	if diff := plan.LegacyDiff(); diff != nil {
		t.Errorf("nil plan diff = %v", diff)
	}
}

func TestPlanLegacyDiffForms(t *testing.T) {
	current := planTestRequest(map[string]any{"change": "old", "remove": "gone"})
	desired := current.DeepCopy()
	desired.Object["spec"].(map[string]any)["templateParameters"] = map[string]any{
		"change": "new",
		"add":    "fresh",
	}
	plan := BuildPlan("update", prUUID, current, desired)
	diff := strings.Join(plan.LegacyDiff(), "\n")
	for _, want := range []string{
		"+ set templateParameters.add: fresh",
		"- remove templateParameters.remove (was gone)",
		"~ change templateParameters.change: old -> new",
	} {
		if !strings.Contains(diff, want) {
			t.Errorf("diff missing %q:\n%s", want, diff)
		}
	}
	if got := BuildPlan("create", prUUID, nil, desired).LegacyDiff(); len(got) != 1 || got[0] != "+ create ProvisioningRequest/"+prUUID {
		t.Errorf("create diff = %v", got)
	}
	if got := BuildPlan("delete", prUUID, current, nil).LegacyDiff(); len(got) != 1 || got[0] != "- remove ProvisioningRequest/"+prUUID {
		t.Errorf("remove diff = %v", got)
	}
	if fmt.Sprint(nil) != "<nil>" {
		t.Errorf("nil format = %q", fmt.Sprint(nil))
	}
	if planObject(nil) != "ProvisioningRequest" {
		t.Errorf("nil object = %q", planObject(nil))
	}
}

func TestUpgradeMechanismVariants(t *testing.T) {
	ct := clusterTemplate("True", nil)
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	if got := upgradeMechanism(ct, pr); got != "" {
		t.Errorf("none = %q", got)
	}
	_ = unstructured.SetNestedMap(ct.Object, map[string]any{"clusterVersion": map[string]any{}},
		"spec", "templateDefaults", "upgradeDefaults")
	if got := upgradeMechanism(ct, pr); got != "ClusterVersion" {
		t.Errorf("clusterVersion = %q", got)
	}
	_ = unstructured.SetNestedMap(ct.Object, map[string]any{
		"clusterVersion":         map[string]any{},
		"imageBasedGroupUpgrade": map[string]any{},
	}, "spec", "templateDefaults", "upgradeDefaults")
	if got := upgradeMechanism(ct, pr); got != "" {
		t.Errorf("ambiguous = %q", got)
	}
}

func TestPlanCreateWarnsAboutGeneratedUUID(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil, provisionTemplate("True"))
	values := provisionValues()
	values.UUID = ""
	_, fresh, plan, err := PlanCreateProvision(ctx, c.Dyn, values, "")
	if err != nil || !fresh {
		t.Fatalf("fresh=%v err=%v", fresh, err)
	}
	if len(plan.Warnings) == 0 || !strings.Contains(plan.Warnings[0], "generate") {
		t.Errorf("warnings = %v", plan.Warnings)
	}
}

// The mutation commands and `provision plan` must render the same diff. This
// is the guard against a future command growing a second, divergent renderer.
func TestMutationAndPlanShareRendering(t *testing.T) {
	ctx := context.Background()

	updateHub := func() *kube.Clients {
		return kubetest.Clients(nil, provisioningRequest(prUUID, PhaseFulfilled), provisionTemplate("True"))
	}
	params := map[string]any{"nodeClusterName": "new"}
	plan, err := PlanUpdateProvision(ctx, updateHub().Dyn, prUUID, params)
	if err != nil {
		t.Fatal(err)
	}
	diff, _, _, err := UpdateProvision(ctx, updateHub().Dyn, prUUID, params, true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(plan.LegacyDiff(), "|") != strings.Join(diff, "|") {
		t.Errorf("update plan %v != mutation %v", plan.LegacyDiff(), diff)
	}

	pr := provisioningRequest(prUUID, PhaseFulfilled)
	v2 := clusterTemplate("True", nil)
	v2.SetName("example.v2")
	_ = unstructured.SetNestedField(v2.Object, "v2", "spec", "version")
	upgradeHub := func() *kube.Clients { return kubetest.Clients(nil, pr, v2) }
	upgrade, err := PlanUpgradeProvision(ctx, upgradeHub().Dyn, version.Profiles["4.22"], prUUID, "v2")
	if err != nil {
		t.Fatal(err)
	}
	diff, _, _, err = UpgradeProvision(ctx, upgradeHub().Dyn, version.Profiles["4.22"], prUUID, "v2", true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(upgrade.LegacyDiff(), "|") != strings.Join(diff, "|") {
		t.Errorf("upgrade plan %v != mutation %v", upgrade.LegacyDiff(), diff)
	}

	hwPlan, err := PlanChangeHardwareProfile(ctx, hwHub(t, map[string]any{"nodeClusterName": "a"}).Dyn, prUUID, "controller", "p2")
	if err != nil {
		t.Fatal(err)
	}
	diff, _, _, err = ChangeHardwareProfile(ctx, hwHub(t, map[string]any{"nodeClusterName": "a"}).Dyn, prUUID, "controller", "p2", true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(hwPlan.LegacyDiff(), "|") != strings.Join(diff, "|") {
		t.Errorf("hwprofile plan %v != mutation %v", hwPlan.LegacyDiff(), diff)
	}
}
