package cmd

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/o2"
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

func TestCheckScenarioToken(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	cache := func(name string, c *o2.TokenCache) string {
		path := filepath.Join(dir, name)
		if err := o2.SaveTokenCache(path, c); err != nil {
			t.Fatal(err)
		}
		return path
	}
	valid := cache("valid.yaml", &o2.TokenCache{Endpoint: "https://o2", Token: "t", ExpiresAt: now.Add(24 * time.Hour)})
	short := cache("short.yaml", &o2.TokenCache{Endpoint: "https://o2", Token: "t", ExpiresAt: now.Add(time.Hour),
		ServiceAccount: "oran-o2ims/test-client"})
	noExpiry := cache("noexpiry.yaml", &o2.TokenCache{Endpoint: "https://o2", Token: "t"})
	missing := filepath.Join(dir, "missing.yaml")

	for _, tc := range []struct {
		name string
		opts o2Options
		want string // empty: accepted
	}{
		{"valid through the timeout", o2Options{cachePath: valid}, ""},
		{"no expiry recorded", o2Options{cachePath: noExpiry}, ""},
		{"explicit token", o2Options{token: "x", cachePath: missing}, ""},
		{"expires during the run", o2Options{cachePath: short}, "o2 login --service-account oran-o2ims/test-client --duration 4h`"},
		{"no saved token", o2Options{cachePath: missing}, "no saved O2 token for the smoke checks: run `ocloud o2 login --duration 4h`"},
		{"saved for another endpoint", o2Options{endpoint: "https://other", cachePath: valid}, "no saved O2 token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkScenarioToken(tc.opts, now, 3*time.Hour)
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("refused: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "--skip-o2")):
				t.Errorf("err = %v, want %q and --skip-o2", err, tc.want)
			}
		})
	}

	unreadable := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(unreadable, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkScenarioToken(o2Options{cachePath: unreadable}, now, 3*time.Hour); err == nil {
		t.Error("an unreadable cache was accepted")
	}
}

func TestScenarioTokenDuration(t *testing.T) {
	for timeout, want := range map[time.Duration]time.Duration{
		3 * time.Hour:    4 * time.Hour,
		90 * time.Minute: 3 * time.Hour,
		40 * time.Hour:   24 * time.Hour,
	} {
		if got := scenarioTokenDuration(timeout); got != want {
			t.Errorf("scenarioTokenDuration(%s) = %s, want %s", timeout, got, want)
		}
	}
}

// Without a usable token, test run stops before it creates anything, instead
// of failing at o2 smoke an hour later.
func TestTestRunRefusesExpiredToken(t *testing.T) {
	c := templateHub(true)
	useClients(t, c)
	cache := filepath.Join(t.TempDir(), "token.yaml")
	if err := o2.SaveTokenCache(cache, &o2.TokenCache{Endpoint: "https://o2", Token: "t",
		ExpiresAt: time.Now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	_, err := run(t, "test", "run", "-f", scenarioValuesFile(t), "--o2-token-cache", cache)
	if err == nil || !strings.Contains(err.Error(), "expires at") {
		t.Fatalf("err = %v", err)
	}
	list, lerr := c.Dyn.Resource(kube.GVRProvisioningRequest).List(context.Background(), metav1.ListOptions{})
	if lerr != nil || len(list.Items) != 0 {
		t.Errorf("requests created = %d, %v", len(list.Items), lerr)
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
