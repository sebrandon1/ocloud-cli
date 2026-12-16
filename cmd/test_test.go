package cmd

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

// scenarioHub is templateHub whose new request reads as fulfilled with every
// stage done. The hub has no ManagedCluster, so `verify cluster` fails
// without touching the network.
func scenarioHub(t *testing.T) *dynfake.FakeDynamicClient {
	t.Helper()
	c := templateHub(true)
	useClients(t, c)
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("get", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		pr, _ := provisionedObjects("fulfilled")[0].DeepCopyObject().(*unstructured.Unstructured)
		status, _ := pr.Object["status"].(map[string]any)
		status["conditions"] = []any{
			condTrue("ProvisioningRequestValidated"), condTrue("HardwareProvisioned"),
			condTrue("ClusterProvisioned"), condTrue("ConfigurationApplied"),
		}
		return true, pr, nil
	})
	return d
}

func scenarioValuesFile(t *testing.T) string {
	t.Helper()
	return writeProvisionValues(t, "uuid: "+testUUID+"\n"+provisionValuesYAML)
}

func TestTestRunStopsAtFailedVerify(t *testing.T) {
	d := scenarioHub(t)
	save := filepath.Join(t.TempDir(), "run.yaml")

	out, errOut, err := runStreams(t, "test", "run", "-f", scenarioValuesFile(t), "--skip-o2",
		"--interval", "1ms", "--save", save)
	if !errors.Is(err, errScenarioFailed) {
		t.Fatalf("err = %v\n%s", err, out)
	}
	for _, want := range []string{
		"Scenario example (template example.v1)", "request: " + testUUID,
		"STEP", "post-provisioning", "PASS", "verify cluster", "FAIL", "reading ManagedCluster example",
		"kept for debugging", "FAILED in",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if !strings.Contains(errOut, "created ProvisioningRequest "+testUUID) || !strings.Contains(errOut, "saved the report in "+save) {
		t.Errorf("stderr:\n%s", errOut)
	}
	body, err := os.ReadFile(save)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "name: verify cluster") || !strings.Contains(string(body), "result: FAIL") {
		t.Errorf("saved report:\n%s", body)
	}

	// The failed run keeps the labeled request for debugging.
	list, err := d.Resource(kube.GVRProvisioningRequest).List(context.Background(), metav1.ListOptions{})
	if err != nil || len(list.Items) != 1 || list.Items[0].GetLabels()[ocloud.ScenarioLabel] != "true" {
		t.Errorf("requests = %+v, %v", list, err)
	}
}

func TestTestRunJSON(t *testing.T) {
	scenarioHub(t)
	out, err := run(t, "test", "run", "-f", scenarioValuesFile(t), "--skip-o2", "--interval", "1ms", "-o", "json")
	if !errors.Is(err, errScenarioFailed) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(out, `"name": "o2 smoke"`) || !strings.Contains(out, `"uuid": "`+testUUID+`"`) {
		t.Errorf("json:\n%s", out)
	}
}

func TestTestRunYAML(t *testing.T) {
	scenarioHub(t)
	out, err := run(t, "test", "run", "-f", scenarioValuesFile(t), "--skip-o2", "--interval", "1ms", "-o", "yaml")
	if !errors.Is(err, errScenarioFailed) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(out, "name: o2 smoke") || !strings.Contains(out, "uuid: "+testUUID) || strings.Contains(out, "FAILED in") {
		t.Errorf("yaml:\n%s", out)
	}
}

func TestTestRunSaveError(t *testing.T) {
	scenarioHub(t)
	// A directory cannot be written as a file.
	_, err := run(t, "test", "run", "-f", scenarioValuesFile(t), "--skip-o2", "--interval", "1ms", "--save", t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "writing --save") {
		t.Errorf("err = %v", err)
	}
}

func TestTestRunRefusesExistingRequest(t *testing.T) {
	useClients(t, kubetest.Clients(nil, provisionedObjects("fulfilled")...))
	out, err := run(t, "test", "run", "-f", scenarioValuesFile(t), "--skip-o2")
	if !errors.Is(err, errScenarioFailed) || !strings.Contains(out, "already has ProvisioningRequest") || !strings.Contains(out, "nothing was created") {
		t.Errorf("err = %v\n%s", err, out)
	}
}

func TestTestRunArgumentErrors(t *testing.T) {
	useClients(t, templateHub(true))
	if _, err := run(t, "test", "run"); err == nil || !strings.Contains(err.Error(), `"file" not set`) {
		t.Errorf("no file: %v", err)
	}
	if _, err := run(t, "test", "run", "-f", filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Error("a missing values file was accepted")
	}
	_, err := run(t, "test", "run", "-f", scenarioValuesFile(t), "--console-ca", filepath.Join(t.TempDir(), "missing.pem"))
	if err == nil || !strings.Contains(err.Error(), "--console-ca") {
		t.Errorf("missing console CA: %v", err)
	}
	bad := filepath.Join(t.TempDir(), "bad.pem")
	if err := os.WriteFile(bad, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "test", "run", "-f", scenarioValuesFile(t), "--console-ca", bad); err == nil || !strings.Contains(err.Error(), "--console-ca") {
		t.Errorf("bad console CA: %v", err)
	}
}

func TestScenarioSmoke(t *testing.T) {
	ctx := context.Background()
	missingCache := filepath.Join(t.TempDir(), "missing.json")

	srv := smokeServer(t, nil)
	failed, total, err := scenarioSmoke(o2Options{endpoint: srv.URL, token: "t", cachePath: missingCache}, "")(ctx)
	if err != nil || failed != 0 || total != 16 {
		t.Errorf("healthy endpoint: failed=%d total=%d err=%v", failed, total, err)
	}

	broken := smokeServer(t, map[string]http.HandlerFunc{
		"/O2ims_infrastructureCluster/v1/nodeClusters": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		},
	})
	failed, total, err = scenarioSmoke(o2Options{endpoint: broken.URL, token: "t", cachePath: missingCache}, "v1")(ctx)
	if err != nil || failed != 1 || total != 16 {
		t.Errorf("one failing list: failed=%d total=%d err=%v", failed, total, err)
	}

	// No endpoint, no login and no hub to discover one on.
	hub := &options{}
	_, _, err = scenarioSmoke(o2Options{cachePath: missingCache, hub: hub}, "")(ctx)
	if err == nil || !strings.Contains(err.Error(), "o2 login") || !strings.Contains(err.Error(), "--skip-o2") {
		t.Errorf("no endpoint: %v", err)
	}
}

func TestTestCleanup(t *testing.T) {
	labeled := kubetest.Obj("clcm.openshift.io/v1alpha1", "ProvisioningRequest", "", testUUID, map[string]any{
		"spec": map[string]any{"name": "ci-a", "templateName": "example", "templateVersion": "v1"},
	})
	labeled.SetLabels(map[string]string{ocloud.ScenarioLabel: "true"})
	c := kubetest.Clients(nil, labeled,
		kubetest.Obj("clcm.openshift.io/v1alpha1", "NodeAllocationRequest", "oran-o2ims", "orphan", nil))
	useClients(t, c)

	if _, err := run(t, "test", "cleanup"); err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Errorf("no --confirm: %v", err)
	}

	out := mustRun(t, "test", "cleanup", "--dry-run")
	for _, want := range []string{"would delete", "ProvisioningRequest", testUUID, "created by ocloud test run", "NodeAllocationRequest", "orphan"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run missing %q:\n%s", want, out)
		}
	}

	out = mustRun(t, "test", "cleanup", "--confirm")
	if strings.Count(out, "deleted") != 2 {
		t.Errorf("cleanup:\n%s", out)
	}
	_, err := c.Dyn.Resource(kube.GVRProvisioningRequest).Get(context.Background(), testUUID, metav1.GetOptions{})
	if !apierrors.IsNotFound(err) {
		t.Errorf("request still there: %v", err)
	}

	// A clean hub has nothing to do.
	if out := mustRun(t, "test", "cleanup", "--dry-run"); !strings.Contains(out, "(none)") {
		t.Errorf("clean hub:\n%s", out)
	}
}

func TestTestCleanupListError(t *testing.T) {
	c := kubetest.Clients(nil)
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("list", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewInternalError(errors.New("boom"))
	})
	useClients(t, c)
	if _, err := run(t, "test", "cleanup", "--dry-run"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("err = %v", err)
	}
}
