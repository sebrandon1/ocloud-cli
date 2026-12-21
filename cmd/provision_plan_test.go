package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func TestProvisionPlanUpdate(t *testing.T) {
	c := day2Hub()
	useClients(t, c)
	file := writeParams(t)

	out := mustRun(t, "provision", "plan", "--id", testUUID, "-f", file)
	if !strings.Contains(out, "plan: update") || !strings.Contains(out, "spec.templateParameters.nodeClusterName") {
		t.Errorf("plan:\n%s", out)
	}
	pr, _ := c.Dyn.Resource(kube.GVRProvisioningRequest).Get(context.Background(), testUUID, metav1.GetOptions{})
	params, _, _ := unstructured.NestedMap(pr.Object, "spec", "templateParameters")
	if params["nodeClusterName"] == "changed" {
		t.Error("plan wrote the request")
	}

	out = mustRun(t, "provision", "plan", "--id", testUUID, "-f", file, "-o", "json")
	var plan ocloud.Plan
	if err := json.Unmarshal([]byte(out), &plan); err != nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
	if plan.Schema != ocloud.PlanSchema || plan.Operation != "update" || !plan.HasChanges() {
		t.Errorf("plan = %+v", plan)
	}
}

func TestProvisionPlanExitCode(t *testing.T) {
	c := day2Hub()
	useClients(t, c)
	file := writeParams(t)

	out, errOut, err := runStreams(t, "provision", "plan", "--id", testUUID, "-f", file, "--exit-code")
	if ExitCode(err) != 2 {
		t.Fatalf("exit = %d, err = %v", ExitCode(err), err)
	}
	if !strings.Contains(out, "plan: update") {
		t.Errorf("stdout = %s", out)
	}
	if strings.Contains(errOut, "plan has changes") || strings.Contains(errOut, "Error:") {
		t.Errorf("stderr should not carry the exit-code signal: %s", errOut)
	}

	// The same values as the live request are a successful no-diff plan.
	pr := kubetest.Obj("clcm.openshift.io/v1alpha1", "ProvisioningRequest", "", testUUID, map[string]any{
		"spec": map[string]any{
			"name": "example", "templateName": "example", "templateVersion": "v1",
			"templateParameters": map[string]any{"nodeClusterName": "changed"},
		},
	})
	useClients(t, kubetest.Clients(nil, pr, templateObject()))
	out = mustRun(t, "provision", "plan", "--id", testUUID, "-f", file, "--exit-code")
	if !strings.Contains(out, "No changes.") {
		t.Errorf("no-diff plan = %s", out)
	}
}

func TestProvisionPlanCreate(t *testing.T) {
	useClients(t, templateHub(true))
	values := writeProvisionValues(t, "uuid: "+testUUID+"\n"+provisionValuesYAML)
	statePath := filepathJoin(t, values)

	out := mustRun(t, "provision", "plan", "-f", values)
	if !strings.Contains(out, "+ create ProvisioningRequest/"+testUUID) {
		t.Errorf("plan:\n%s", out)
	}
	if _, err := os.Stat(statePath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("plan wrote state: %v", err)
	}
}

func TestProvisionPlanUpgrade(t *testing.T) {
	v2 := kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "example", "example.v2", map[string]any{
		"spec": map[string]any{
			"name": "example", "version": "v2", "release": "4.22.2",
			"templateDefaults": map[string]any{
				"upgradeDefaults": map[string]any{"imageBasedGroupUpgrade": map[string]any{}},
			},
		},
		"status": map[string]any{"conditions": []any{map[string]any{
			"type": "ClusterTemplateValidated", "status": "True", "reason": "Completed",
		}}},
	})
	useClients(t, kubetest.Clients(nil, append(provisionedObjects("fulfilled"), v2, templateObject())...))

	out := mustRun(t, "provision", "plan", "--id", testUUID, "--template-version", "v2")
	if !strings.Contains(out, "spec.templateVersion: v1 -> v2") || !strings.Contains(out, "upgrade mechanism: IBGU") {
		t.Errorf("plan:\n%s", out)
	}
}

func TestProvisionPlanHardwareProfile(t *testing.T) {
	useClients(t, day2Hub())
	out := mustRun(t, "provision", "plan", "--id", testUUID,
		"--node-group", "controller", "--hwprofile", "p1")
	if !strings.Contains(out, "plan: hwprofile-change") || !strings.Contains(out, "hwMgmtParameters.nodeGroupData") {
		t.Errorf("plan:\n%s", out)
	}
}

func TestProvisionPlanOperationValidation(t *testing.T) {
	for _, args := range [][]string{
		{"provision", "plan"},
		{"provision", "plan", "--template-version", "v2"},
		{"provision", "plan", "--id", testUUID},
		{"provision", "plan", "--id", testUUID, "--node-group", "controller"},
		{"provision", "plan", "--id", testUUID, "--hwprofile", "p1"},
	} {
		if _, err := run(t, args...); err == nil {
			t.Errorf("%v: expected an error", args)
		}
	}
}

func TestExitCode(t *testing.T) {
	if ExitCode(nil) != 0 || ExitCode(errors.New("plain")) != 1 || ExitCode(&exitError{code: 2, err: errPlanChanges}) != 2 {
		t.Errorf("ExitCode mapping is wrong")
	}
	if got := (&exitError{code: 2, err: errors.New("boom")}).Error(); got != "boom" {
		t.Errorf("Error() = %q", got)
	}
}

func TestPlanOperationTable(t *testing.T) {
	cases := []struct {
		name                         string
		file, id, version, grp, prof string
		want                         string
		wantErr                      bool
	}{
		{name: "create", file: "values.yaml", want: "create"},
		{name: "update", file: "params.yaml", id: testUUID, want: "update"},
		{name: "upgrade", id: testUUID, version: "v2", want: "upgrade"},
		{name: "hwprofile", id: testUUID, grp: "controller", prof: "p1", want: "hwprofile-change"},
		{name: "nothing", wantErr: true},
		{name: "version without id", version: "v2", wantErr: true},
		{name: "version with file", id: testUUID, version: "v2", file: "x", wantErr: true},
		{name: "group without id", grp: "controller", wantErr: true},
		{name: "group without profile", id: testUUID, grp: "controller", wantErr: true},
		{name: "profile without group", id: testUUID, prof: "p1", wantErr: true},
		{name: "hwprofile with file", id: testUUID, grp: "controller", prof: "p1", file: "x", wantErr: true},
		{name: "id without file", id: testUUID, wantErr: true},
	}
	for _, tc := range cases {
		got, err := planOperation(tc.file, tc.id, tc.version, tc.grp, tc.prof)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("%s: got %q, %v; want %q, err=%v", tc.name, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestPrintPlanForms(t *testing.T) {
	var out, errOut bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	plan := &ocloud.Plan{
		Operation:           "update",
		ProvisioningRequest: testUUID,
		UpgradeMechanism:    "IBGU",
		Entries: []ocloud.PlanEntry{
			{Action: ocloud.PlanCreate, Object: "ProvisioningRequest/" + testUUID},
			{Action: ocloud.PlanRemove, Object: "ProvisioningRequest/old"},
			{Action: ocloud.PlanCreate, Path: "spec.templateParameters.add", After: "new"},
			{Action: ocloud.PlanRemove, Path: "spec.templateParameters.remove", Before: nil},
			{Action: ocloud.PlanChange, Path: "spec.templateVersion", Before: "v1", After: "v2", Reason: "ClusterTemplate example/example.v2"},
			{Action: ocloud.PlanNoop, Object: "ignored"},
		},
		Warnings: []string{"careful"},
	}
	if err := printPlan(cmd, plan); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"+ create ProvisioningRequest/" + testUUID,
		"- remove ProvisioningRequest/old",
		"+ set spec.templateParameters.add: new",
		"- remove spec.templateParameters.remove (was <nil>)",
		"~ change spec.templateVersion: v1 -> v2 (ClusterTemplate example/example.v2) (upgrade mechanism: IBGU)",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "ignored") {
		t.Errorf("noop entry was printed: %s", out.String())
	}
	if !strings.Contains(errOut.String(), "warning: careful") {
		t.Errorf("warnings = %s", errOut.String())
	}
}

func TestProvisionPlanInputErrors(t *testing.T) {
	useClients(t, templateHub(true))
	if _, err := run(t, "provision", "plan", "-f", filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("missing values file: expected an error")
	}
	if _, err := run(t, "provision", "plan", "--id", testUUID, "-f", filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("missing parameters file: expected an error")
	}

	values := writeProvisionValues(t, provisionValuesYAML)
	state := filepath.Join(filepath.Dir(values), ".ocloud", "state.yaml")
	if err := os.MkdirAll(filepath.Dir(state), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(state, []byte("requests: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "provision", "plan", "-f", values); err == nil {
		t.Error("invalid state: expected an error")
	}
}

func TestProvisionPlanValidationStillPrintsPlan(t *testing.T) {
	pr := kubetest.Obj("clcm.openshift.io/v1alpha1", "ProvisioningRequest", "", testUUID, map[string]any{
		"spec": map[string]any{
			"name": "example", "templateName": "example", "templateVersion": "v1",
			"templateParameters": map[string]any{"nodeClusterName": "example"},
		},
	})
	ct := kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "example", "example.v1", map[string]any{
		"spec": map[string]any{
			"name": "example", "version": "v1",
			"templateParameterSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"replicas": map[string]any{"type": "integer"},
				},
			},
		},
		"status": map[string]any{"conditions": []any{map[string]any{
			"type": "ClusterTemplateValidated", "status": "True", "reason": "Completed",
		}}},
	})
	useClients(t, kubetest.Clients(nil, pr, ct))
	file := writeProvisionValues(t, "templateParameters:\n  replicas: nope\n")
	out, err := run(t, "provision", "plan", "--id", testUUID, "-f", file)
	if err == nil || !strings.Contains(err.Error(), "schema") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(out, "plan: update") || !strings.Contains(out, "spec.templateParameters.replicas") {
		t.Errorf("plan was not printed before the error:\n%s", out)
	}
}

func TestProvisionPlanUpgradeErrorPrintsPlan(t *testing.T) {
	objs := provisionedObjects("fulfilled")
	pr := objs[0].(*unstructured.Unstructured)
	_ = unstructured.SetNestedField(pr.Object, "example", "status", "extensions", "clusterDetails", "name")
	mc := objs[2].(*unstructured.Unstructured)
	mc.SetLabels(map[string]string{"openshiftVersion": "4.22.1"})
	v2 := kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "example", "example.v2", map[string]any{
		"spec": map[string]any{"name": "example", "version": "v2", "release": "4.22.2"},
		"status": map[string]any{"conditions": []any{map[string]any{
			"type": "ClusterTemplateValidated", "status": "True", "reason": "Completed",
		}}},
	})
	useClients(t, kubetest.Clients(nil, append(objs, v2)...))
	out, err := run(t, "provision", "plan", "--id", testUUID, "--template-version", "v2")
	if err == nil || !strings.Contains(err.Error(), "no upgradeDefaults") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(out, "plan: upgrade") || !strings.Contains(out, "spec.templateVersion") {
		t.Errorf("plan was not printed before the error:\n%s", out)
	}
}

func TestProvisionPlanHardwareProfileErrorPrintsPlan(t *testing.T) {
	pr := kubetest.Obj("clcm.openshift.io/v1alpha1", "ProvisioningRequest", "", testUUID, map[string]any{
		"spec": map[string]any{
			"name": "example", "templateName": "example", "templateVersion": "v1",
			"templateParameters": map[string]any{"nodeClusterName": "example"},
		},
	})
	ct := kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "example", "example.v1", map[string]any{
		"spec": map[string]any{
			"name": "example", "version": "v1",
			"templateDefaults": map[string]any{
				"hwMgmtDefaults": map[string]any{
					"nodeGroupData": []any{map[string]any{"name": "controller"}},
				},
			},
			"templateParameterSchema": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"hwMgmtParameters": map[string]any{"type": "string"},
				},
			},
		},
		"status": map[string]any{"conditions": []any{map[string]any{
			"type": "ClusterTemplateValidated", "status": "True", "reason": "Completed",
		}}},
	})
	hp := kubetest.Obj("clcm.openshift.io/v1alpha1", "HardwareProfile", "oran-o2ims", "p1", nil)
	useClients(t, kubetest.Clients(nil, pr, ct, hp))
	out, err := run(t, "provision", "plan", "--id", testUUID, "--node-group", "controller", "--hwprofile", "p1")
	if err == nil || !strings.Contains(err.Error(), "schema") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(out, "plan: hwprofile-change") {
		t.Errorf("plan was not printed before the error:\n%s", out)
	}
}

// filepathJoin is the state path `provision create` would use beside values.
func filepathJoin(t *testing.T, values string) string {
	t.Helper()
	return filepath.Join(filepath.Dir(values), ".ocloud", "state.yaml")
}
