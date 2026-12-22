package cmd

import (
	"context"
	"encoding/json"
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
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func writeDriftDesired(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "desired.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestProvisionDriftCommand(t *testing.T) {
	useClients(t, day2Hub())
	desired := writeDriftDesired(t, `name: example
templateName: example
templateVersion: v1
templateParameters:
  nodeClusterName: changed
`)
	out, err := run(t, "provision", "drift", testUUID, "-f", desired)
	if ExitCode(err) != 2 {
		t.Fatalf("exit = %d, err = %v", ExitCode(err), err)
	}
	if !strings.Contains(out, "spec.templateParameters.nodeClusterName") {
		t.Fatalf("drift output = %s", out)
	}

	jsonOut, err := run(t, "provision", "drift", testUUID, "-f", desired, "-o", "json")
	if ExitCode(err) != 2 {
		t.Fatalf("json exit = %d, err = %v", ExitCode(err), err)
	}
	var report ocloud.DriftReport
	if err := json.Unmarshal([]byte(jsonOut), &report); err != nil {
		t.Fatalf("json: %v\n%s", err, jsonOut)
	}
	if report.Schema != ocloud.DriftSchema || report.Results[testUUID].Request != testUUID {
		t.Errorf("report = %+v", report)
	}

	ignored := mustRun(t, "provision", "drift", testUUID, "-f", desired, "--ignore", "spec.templateParameters")
	if strings.Contains(ignored, "spec.templateParameters.nodeClusterName") {
		t.Errorf("ignored path reported: %s", ignored)
	}
}

func TestProvisionDriftAll(t *testing.T) {
	useClients(t, day2Hub())
	out := mustRun(t, "provision", "drift", "--all", "-o", "json")
	var report ocloud.DriftReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
	if report.Summary.Total != 1 || report.Results[testUUID].Request != testUUID {
		t.Errorf("report = %+v", report)
	}
	if len(report.Results[testUUID].Unknown) == 0 {
		t.Error("missing desired source not reported")
	}
}

func TestProvisionDriftFix(t *testing.T) {
	c := day2Hub()
	useClients(t, c)
	manifest := writeDriftDesired(t, `apiVersion: clcm.openshift.io/v1alpha1
kind: ProvisioningRequest
metadata:
  name: `+testUUID+`
  labels:
    env: prod
spec:
  name: example
  templateName: example
  templateVersion: v1
  templateParameters:
    hwMgmtParameters:
      nodeGroupData:
        - name: controller
          hwProfile: p1
`)
	if _, err := run(t, "provision", "drift", testUUID, "-f", manifest, "--fix"); err == nil {
		t.Fatal("unconfirmed fix succeeded")
	}
	out, err := run(t, "provision", "drift", testUUID, "-f", manifest, "--fix", "--confirm")
	if err != nil {
		t.Fatalf("fix: %v\n%s", err, out)
	}
	pr, err := c.Dyn.Resource(kube.GVRProvisioningRequest).Get(context.Background(), testUUID, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if pr.GetLabels()["env"] != "prod" {
		t.Errorf("labels = %v", pr.GetLabels())
	}
	groups, _, _ := unstructured.NestedSlice(pr.Object, "spec", "templateParameters", "hwMgmtParameters", "nodeGroupData")
	if len(groups) != 1 || groups[0].(map[string]any)["hwProfile"] != "p1" {
		t.Errorf("hwMgmtParameters = %v", groups)
	}
}

func TestDriftHubsCommand(t *testing.T) {
	baseline := fakeHub(t)
	empty := kubetest.Clients(nil)
	prev := newClients
	newClients = func(kubeconfig, _, _ string) (*kube.Clients, error) {
		switch filepath.Base(kubeconfig) {
		case "a":
			return baseline, nil
		case "b":
			return empty, nil
		default:
			return nil, errors.New("unknown kubeconfig")
		}
	}
	t.Cleanup(func() { newClients = prev })
	fleet := writeFleet(t,
		ocloud.Hub{Name: "hub-a", Kubeconfig: "a"},
		ocloud.Hub{Name: "hub-b", Kubeconfig: "b"},
	)
	out, err := run(t, "drift", "hubs", "--baseline", "hub-a", "--fleet-file", fleet, "-o", "json")
	if ExitCode(err) != 2 {
		t.Fatalf("exit = %d, err = %v\n%s", ExitCode(err), err, out)
	}
	var report ocloud.DriftReport
	if jerr := json.Unmarshal([]byte(out), &report); jerr != nil {
		t.Fatalf("json: %v\n%s", jerr, out)
	}
	if report.Summary.Drifted == 0 || len(report.Results["hub-b"].Findings) == 0 {
		t.Errorf("report = %+v", report)
	}
	if len(report.Results["hub-a"].Findings) != 0 {
		t.Errorf("baseline findings = %+v", report.Results["hub-a"].Findings)
	}
}

func TestDriftValidation(t *testing.T) {
	useClients(t, day2Hub())
	for _, args := range [][]string{
		{"provision", "drift"},
		{"provision", "drift", "--all", testUUID},
		{"provision", "drift", "--all", "-f", "x"},
		{"provision", "drift", testUUID, "--fix"},
		{"provision", "drift", testUUID, "--confirm"},
		{"drift", "hubs"},
	} {
		if _, err := run(t, args...); err == nil {
			t.Errorf("%v: expected an error", args)
		}
	}
}

func TestDriftHubsErrors(t *testing.T) {
	fleet := writeFleet(t, ocloud.Hub{Name: "hub-a", Kubeconfig: "a"})
	if _, err := run(t, "drift", "hubs", "--baseline", "missing", "--fleet-file", fleet); err == nil {
		t.Error("missing baseline accepted")
	}

	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no hub") }
	t.Cleanup(func() { newClients = prev })
	if _, err := run(t, "drift", "hubs", "--baseline", "hub-a", "--fleet-file", fleet); err == nil {
		t.Error("baseline collection error accepted")
	}
}

func TestDriftHubsTargetErrors(t *testing.T) {
	baseline := fakeHub(t)
	prev := newClients
	newClients = func(kubeconfig, _, _ string) (*kube.Clients, error) {
		if filepath.Base(kubeconfig) == "a" {
			return baseline, nil
		}
		return nil, errors.New("unreachable")
	}
	t.Cleanup(func() { newClients = prev })
	fleet := writeFleet(t,
		ocloud.Hub{Name: "hub-a", Kubeconfig: "a"},
		ocloud.Hub{Name: "hub-b", Kubeconfig: "b"},
	)
	out, err := run(t, "drift", "hubs", "--baseline", "hub-a", "--fleet-file", fleet)
	if ExitCode(err) != 1 {
		t.Fatalf("exit = %d, err = %v\n%s", ExitCode(err), err, out)
	}
	if !strings.Contains(out, "unreachable") {
		t.Errorf("output = %s", out)
	}
}

func TestProvisionDriftCollectionError(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	out, err := run(t, "provision", "drift", testUUID)
	if ExitCode(err) != 1 {
		t.Fatalf("exit = %d, err = %v\n%s", ExitCode(err), err, out)
	}
	if !strings.Contains(out, "collection") {
		t.Errorf("output = %s", out)
	}
}

func TestDriftExitCodes(t *testing.T) {
	cmd := NewRootCommand("test")
	if err := driftExit(cmd, ocloud.NewDriftReport(nil)); err != nil {
		t.Errorf("clean = %v", err)
	}
	drifted := ocloud.NewDriftReport(map[string]ocloud.DriftResult{
		"a": {Findings: []ocloud.DriftFinding{{Path: "x"}}},
	})
	if err := driftExit(cmd, drifted); ExitCode(err) != 2 {
		t.Errorf("drift exit = %d, %v", ExitCode(err), err)
	}
	errored := ocloud.NewDriftReport(map[string]ocloud.DriftResult{
		"a": {CollectionErrors: []string{"boom"}},
	})
	if err := driftExit(cmd, errored); ExitCode(err) != 1 {
		t.Errorf("error exit = %d, %v", ExitCode(err), err)
	}
}

func TestProvisionDriftFixNoChanges(t *testing.T) {
	c := day2Hub()
	useClients(t, c)
	manifest := writeDriftDesired(t, `apiVersion: clcm.openshift.io/v1alpha1
kind: ProvisioningRequest
metadata:
  name: `+testUUID+`
spec:
  name: example
  templateName: example
  templateVersion: v1
`)
	out, err := run(t, "provision", "drift", testUUID, "-f", manifest, "--fix", "--confirm")
	if err != nil {
		t.Fatalf("fix: %v\n%s", err, out)
	}
}

func TestProvisionDriftAllListError(t *testing.T) {
	c := day2Hub()
	fake := c.Dyn.(*dynfake.FakeDynamicClient)
	fake.PrependReactor("list", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("list failed")
	})
	useClients(t, c)
	out, err := run(t, "provision", "drift", "--all")
	if ExitCode(err) != 1 {
		t.Fatalf("exit = %d, err = %v\n%s", ExitCode(err), err, out)
	}
	if !strings.Contains(err.Error(), "list failed") {
		t.Errorf("err = %v", err)
	}
}
