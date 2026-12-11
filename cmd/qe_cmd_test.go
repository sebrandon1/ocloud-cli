package cmd

import (
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

// qeO2Server serves the two O2 lists precheck reads, and only to the token
// the fake hub mints.
func qeO2Server(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer qe-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/clusterResourceTypes"):
			_, _ = w.Write([]byte(`[{"clusterResourceTypeId":"t1","name":"type-1"}]`))
		case strings.HasSuffix(r.URL.Path, "/clusterResources"):
			_, _ = w.Write([]byte(`[{"clusterResourceId":"r1","clusterResourceTypeId":"t1"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// qeHub is a hub the suite could run against: the test client, an Inventory
// whose ingress host is srv (when given), the router CA that signs srv, a
// template family, and one fulfilled ProvisioningRequest with its spoke's
// admin kubeconfig.
func qeHub(t *testing.T, srv *httptest.Server) *kube.Clients {
	t.Helper()
	spec := map[string]any{"cloudID": "cloud-1"}
	caFrom := srv
	if srv != nil {
		spec["ingress"] = map[string]any{"ingressHost": strings.TrimPrefix(srv.URL, "https://")}
	} else {
		caFrom = httptest.NewTLSServer(http.NotFoundHandler())
		caFrom.Close()
	}
	typed := []runtime.Object{
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: ocloud.QEDefaultTestClient, Namespace: "oran-o2ims"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "spoke-a-admin-kubeconfig", Namespace: "spoke-a"},
			Data: map[string][]byte{"kubeconfig": []byte("apiVersion: v1\nkind: Config\n")}},
	}
	typed = append(typed, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "default-ingress-cert", Namespace: "openshift-config-managed"},
		Data: map[string]string{"ca-bundle.crt": string(pem.EncodeToMemory(
			&pem.Block{Type: "CERTIFICATE", Bytes: caFrom.Certificate().Raw}))},
	})
	c := kubetest.Clients(typed,
		kubetest.Obj("ocloud.openshift.io/v1alpha1", "Inventory", "oran-o2ims", "default", map[string]any{
			"spec": spec,
		}),
		kubetest.Obj("config.openshift.io/v1", "Ingress", "", "cluster", map[string]any{
			"spec": map[string]any{"domain": "apps.hub.example.com"},
		}),
		kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "sno-v4-22", "sno.v4-22-v1", map[string]any{
			"spec":   map[string]any{"name": "sno", "version": "v4-22-v1"},
			"status": map[string]any{"conditions": []any{map[string]any{"type": "ClusterTemplateValidated", "status": "True"}}},
		}),
		kubetest.Obj("clcm.openshift.io/v1alpha1", "ProvisioningRequest", "", "pr-a", map[string]any{
			"spec": map[string]any{
				"name": "spoke-a", "templateName": "sno", "templateVersion": "v4-22-v1",
				"templateParameters": map[string]any{"clusterInstanceParameters": map[string]any{"clusterName": "spoke-a"}},
			},
			"status": map[string]any{"provisioningStatus": map[string]any{"provisioningPhase": "fulfilled"}},
		}),
	)
	c.Kube.(*kfake.Clientset).PrependReactor("create", "serviceaccounts", func(action k8stesting.Action) (bool, runtime.Object, error) {
		request, ok := action.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenRequest)
		if !ok {
			return false, nil, nil
		}
		request.Status.Token = "qe-token"
		return true, request, nil
	})
	return c
}

func TestQEPrecheckCommand(t *testing.T) {
	srv := qeO2Server(t)
	useClients(t, qeHub(t, srv))

	// The endpoint and its CA both come from the hub, so the O2 check runs.
	out, _ := run(t, "qe", "precheck", "-o", "json")
	var result ocloud.QEResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("precheck -o json: %v\n%s", err, out)
	}
	if result.Env.TemplateAffix != "v4-22" || result.Env.AppsDomain != "apps.hub.example.com" {
		t.Errorf("env = %+v", result.Env)
	}
	o2Checked := false
	for _, check := range result.Checks {
		if check.Name == "O2 IMS API" {
			o2Checked = true
			if check.Status != ocloud.CheckOK {
				t.Errorf("O2 check = %+v", check)
			}
		}
	}
	if !o2Checked {
		t.Errorf("no O2 check in %+v", result.Checks)
	}

	// The table, then the environment instead of the report.
	if out, err := run(t, "qe", "precheck", "--skip-o2", "--spoke-kubeconfig", "/k/spoke"); err != nil && !errors.Is(err, errChecksFailed) {
		t.Errorf("table: %v", err)
	} else if !strings.Contains(out, "--skip-o2") {
		t.Errorf("skipped O2 not reported:\n%s", out)
	}
	env := mustRun(t, "qe", "precheck", "--skip-o2", "--print-env", "--spoke-kubeconfig", "/k/spoke")
	for _, want := range []string{"export ECO_CNF_RAN_CLUSTER_TEMPLATE_AFFIX=v4-22", "export KUBECONFIG=/k/spoke", "qe token"} {
		if !strings.Contains(env, want) {
			t.Errorf("missing %q in:\n%s", want, env)
		}
	}

	// A CA file that cannot be read skips the O2 check and says why.
	out, _ = run(t, "qe", "precheck", "--endpoint", srv.URL, "--o2-ca", filepath.Join(t.TempDir(), "missing.pem"))
	if !strings.Contains(out, "reading --o2-ca") {
		t.Errorf("unreadable --o2-ca:\n%s", out)
	}
}

func TestQEPrecheckNoEndpoint(t *testing.T) {
	// No Inventory ingress host and no apps domain: nothing to call.
	useClients(t, kubetest.Clients(nil))
	out, _ := run(t, "qe", "precheck")
	if !strings.Contains(out, "no endpoint: pass --endpoint") {
		t.Errorf("no endpoint:\n%s", out)
	}
	// With only an apps domain, the default route is used.
	c := kubetest.Clients(nil, kubetest.Obj("config.openshift.io/v1", "Ingress", "", "cluster", map[string]any{
		"spec": map[string]any{"domain": "apps.hub.example.com"},
	}))
	if got := qeDefaultEndpoint(t.Context(), c, "oran-o2ims"); got != "https://o2ims.apps.hub.example.com" {
		t.Errorf("default endpoint = %q", got)
	}
}

func TestQETokenCommand(t *testing.T) {
	useClients(t, qeHub(t, nil))
	if out := mustRun(t, "qe", "token"); strings.TrimSpace(out) != "qe-token" {
		t.Errorf("token = %q", out)
	}
	if out := mustRun(t, "qe", "token", "-n", "oran-o2ims", "--test-client", ocloud.QEDefaultTestClient); strings.TrimSpace(out) != "qe-token" {
		t.Errorf("token with -n = %q", out)
	}
	useClients(t, kubetest.Clients(nil))
	if _, err := run(t, "qe", "token", "-n", "oran-o2ims"); err == nil || !strings.Contains(err.Error(), "minting a token") {
		t.Errorf("no service account: %v", err)
	}
}

func TestQEEnvCommand(t *testing.T) {
	useClients(t, qeHub(t, nil))
	if _, err := run(t, "qe", "env"); err == nil || !strings.Contains(err.Error(), "--dir is required") {
		t.Errorf("no --dir: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "qe")
	_, stderr, err := runStreams(t, "--kubeconfig", "hub.kubeconfig", "qe", "env", "--dir", dir)
	if err != nil {
		t.Fatalf("qe env: %v\n%s", err, stderr)
	}
	for _, name := range []string{"spoke-a.kubeconfig", "provisioningrequest.yaml", "oran.env"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Errorf("%s: %v", name, err)
		} else if info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %v", name, info.Mode().Perm())
		}
	}
	env, _ := os.ReadFile(filepath.Join(dir, "oran.env"))
	for _, want := range []string{"ECO_CNF_RAN_PROVISIONING_REQUEST_PATH=", "spoke-a.kubeconfig", "qe token"} {
		if !strings.Contains(string(env), want) {
			t.Errorf("missing %q in oran.env:\n%s", want, env)
		}
	}
	if strings.Contains(string(env), "qe-token") {
		t.Error("oran.env holds a token value")
	}
	if !strings.Contains(stderr, "source ") {
		t.Errorf("no next steps:\n%s", stderr)
	}
	if !strings.Contains(string(env), "export ECO_CNF_RAN_SPOKE1_NAME=spoke-a\n") {
		t.Errorf("spoke name not exported:\n%s", env)
	}

	// --spoke-kubeconfig is exported as it is, and no copy is written.
	own := filepath.Join(t.TempDir(), "my spoke.kubeconfig")
	if err := os.WriteFile(own, []byte("apiVersion: v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ownDir := filepath.Join(t.TempDir(), "qe")
	if _, stderr, err := runStreams(t, "qe", "env", "--dir", ownDir, "--spoke-kubeconfig", own); err != nil {
		t.Fatalf("qe env --spoke-kubeconfig: %v\n%s", err, stderr)
	}
	if _, err := os.Stat(filepath.Join(ownDir, "spoke-a.kubeconfig")); !os.IsNotExist(err) {
		t.Errorf("hub's spoke kubeconfig written anyway: %v", err)
	}
	env, _ = os.ReadFile(filepath.Join(ownDir, "oran.env"))
	if !strings.Contains(string(env), "export KUBECONFIG="+shellQuote(own)+"\n") {
		t.Errorf("KUBECONFIG is not --spoke-kubeconfig:\n%s", env)
	}
	if got, _ := os.ReadFile(own); string(got) != "apiVersion: v1\n" {
		t.Errorf("--spoke-kubeconfig changed: %q", got)
	}
	if _, err := run(t, "qe", "env", "--dir", ownDir, "--spoke-kubeconfig", filepath.Join(t.TempDir(), "absent")); err == nil ||
		!strings.Contains(err.Error(), "--spoke-kubeconfig") {
		t.Errorf("missing --spoke-kubeconfig: %v", err)
	}

	// No ProvisioningRequest for the family, and no spoke kubeconfig.
	useClients(t, kubetest.Clients(nil))
	if _, err := run(t, "qe", "env", "--dir", dir); err == nil {
		t.Error("no request: expected an error")
	}
	useClients(t, qeHub(t, nil))
	if _, err := run(t, "qe", "env", "--dir", dir, "--spoke", "missing"); err == nil {
		t.Error("no admin kubeconfig: expected an error")
	}
}

func TestQEInitAndTeardownCommands(t *testing.T) {
	useClients(t, qeHub(t, nil))
	out := mustRun(t, "qe", "init", "--dry-run", "--wait")
	if !strings.Contains(out, "would") {
		t.Errorf("init --dry-run:\n%s", out)
	}
	mustRun(t, "qe", "init", "--skip-smo", "--skip-template", "--wait", "-n", "oran-o2ims")
	if out := mustRun(t, "qe", "init", "--skip-smo", "--skip-template", "--skip-test-client", "--skip-cloud-id"); strings.Contains(out, "ServiceAccount") {
		t.Errorf("--skip-test-client still created the test client:\n%s", out)
	}
	if out := mustRun(t, "qe", "init", "--dry-run", "--skip-smo", "--skip-template", "--test-client", "other"); !strings.Contains(out, "oran-o2ims-other-binding") {
		t.Errorf("--test-client not used:\n%s", out)
	}
	if out := mustRun(t, "qe", "teardown", "--dry-run", "--test-client", "other"); !strings.Contains(out, "oran-o2ims-other-binding") {
		t.Errorf("teardown --test-client not used:\n%s", out)
	}
	if out := mustRun(t, "qe", "teardown", "--dry-run"); out == "" {
		t.Error("teardown --dry-run printed nothing")
	}
}

func TestQECommandsClientErrors(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no kubeconfig found") }
	t.Cleanup(func() { newClients = prev })
	for _, args := range [][]string{
		{"qe", "precheck"}, {"qe", "init"}, {"qe", "teardown"}, {"qe", "token"}, {"qe", "env", "--dir", t.TempDir()},
	} {
		if _, err := run(t, args...); err == nil || !strings.Contains(err.Error(), "no kubeconfig") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestQEPaths(t *testing.T) {
	t.Setenv("KUBECONFIG", "rel.kubeconfig")
	if got := hubKubeconfigPath(&options{}); !filepath.IsAbs(got) || filepath.Base(got) != "rel.kubeconfig" {
		t.Errorf("from KUBECONFIG = %q", got)
	}
	list := "a" + string(os.PathListSeparator) + "b"
	if got := absPath(list); got != list {
		t.Errorf("a list is kept as given: %q", got)
	}
	if got := absPath(""); got != "" {
		t.Errorf("empty = %q", got)
	}
}
