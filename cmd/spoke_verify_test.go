package cmd

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/o2"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

const spokeKubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: spoke
  cluster:
    server: https://api.spoke.example.com:6443
contexts:
- name: admin
  context: {cluster: spoke, user: admin}
current-context: admin
users:
- name: admin
  user: {token: abc}
`

// verifyHub is a spoke the operator provisioned and ACM imported.
func verifyHub(label string) *kube.Clients {
	mc := kubetest.Obj("cluster.open-cluster-management.io/v1", "ManagedCluster", "", "spoke", map[string]any{
		"status": map[string]any{"conditions": []any{map[string]any{
			"type": "ManagedClusterConditionAvailable", "status": "True",
		}}},
	})
	if label != "" {
		mc.SetLabels(map[string]string{"clustertemplates.clcm.openshift.io/templateId": label})
	}
	typed := []runtime.Object{
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "spoke", Name: "spoke-admin-kubeconfig"},
			Data: map[string][]byte{"kubeconfig": []byte(spokeKubeconfig)}},
	}
	dynamic := []runtime.Object{
		mc,
		kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "spoke", "host-a", map[string]any{
			"status": map[string]any{"provisioning": map[string]any{"state": "provisioned"}},
		}),
		kubetest.Obj("siteconfig.open-cluster-management.io/v1alpha1", "ClusterInstance", "spoke", "spoke", map[string]any{
			"spec": map[string]any{"baseDomain": "example.com"},
		}),
	}
	return kubetest.Clients(typed, dynamic...)
}

func TestSpokeKubeconfig(t *testing.T) {
	useClients(t, verifyHub("t"))
	out := filepath.Join(t.TempDir(), "nested", "kubeconfig")
	if _, err := run(t, "spoke", "kubeconfig", "spoke"); err == nil || !strings.Contains(err.Error(), "--out is required") {
		t.Errorf("no --out: %v", err)
	}
	if _, err := run(t, "spoke", "kubeconfig", "spoke", "--out", out); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(out)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v", info.Mode().Perm(), err)
	}
	if data, err := os.ReadFile(out); err != nil || !strings.Contains(string(data), "api.spoke.example.com") {
		t.Errorf("contents = %q, %v", data, err)
	}

	if _, err := run(t, "spoke", "kubeconfig", "spoke", "--out", out, "--server-ip", "10.0.0.5"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(out)
	if !strings.Contains(string(data), "https://10.0.0.5:6443") || !strings.Contains(string(data), "tls-server-name: api.spoke.example.com") {
		t.Errorf("rewritten:\n%s", data)
	}
	if _, err := run(t, "spoke", "kubeconfig", "spoke", "--out", out, "--server-ip", "nope"); err == nil {
		t.Error("bad ip: expected an error")
	}
	if _, err := run(t, "spoke", "kubeconfig", "absent", "--out", out); err == nil {
		t.Error("absent secret: expected an error")
	}
}

func TestVerifyClusterCommand(t *testing.T) {
	useClients(t, verifyHub("tmpl-1"))
	probe, get := ocloud.DefaultTLSProbe, ocloud.DefaultHTTPProbe
	t.Cleanup(func() {
		ocloud.DefaultTLSProbe, ocloud.DefaultHTTPProbe = probe, get
	})
	ocloud.DefaultTLSProbe = func(context.Context, string, string) (ocloud.CertInfo, error) {
		return ocloud.CertInfo{Issuer: "CN=api"}, nil
	}
	ocloud.DefaultHTTPProbe = func(context.Context, string) (int, error) { return 200, nil }

	out := mustRun(t, "verify", "cluster", "spoke")
	if strings.Contains(out, "FAIL") || !strings.Contains(out, "managed cluster") || !strings.Contains(out, "console") {
		t.Errorf("verify:\n%s", out)
	}
	var checks []ocloud.Check
	if err := json.Unmarshal([]byte(mustRun(t, "verify", "cluster", "spoke", "-o", "json")), &checks); err != nil || len(checks) == 0 {
		t.Errorf("json = %v, %v", checks, err)
	}

	// A cluster without the operator's label fails, and the command exits 1.
	useClients(t, verifyHub(""))
	out, err := run(t, "verify", "cluster", "spoke")
	if err == nil || !errors.Is(err, errChecksFailed) || !strings.Contains(out, "FAIL") {
		t.Errorf("no label: out=%s err=%v", out, err)
	}
}

func TestVerifyMetricsCommand(t *testing.T) {
	useClients(t, verifyHub("t"))
	if _, err := run(t, "verify", "metrics", "spoke"); err == nil || !strings.Contains(err.Error(), "--token") {
		t.Errorf("no token: %v", err)
	}
	// An unreachable endpoint fails the check, and the command exits 1.
	if out, err := run(t, "verify", "metrics", "spoke", "--token", "t", "--endpoint", "http://127.0.0.1:1"); err == nil ||
		!strings.Contains(out, "FAIL") {
		t.Errorf("out=%s err=%v", out, err)
	}
}

func TestSpokeVerifyClientErrors(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no hub") }
	t.Cleanup(func() { newClients = prev })
	for _, args := range [][]string{
		{"spoke", "kubeconfig", "spoke", "--out", filepath.Join(t.TempDir(), "k")},
		{"verify", "cluster", "spoke"},
		{"verify", "metrics", "spoke", "--token", "t"},
	} {
		if _, err := run(t, args...); err == nil || !strings.Contains(err.Error(), "no hub") {
			t.Errorf("%v: err = %v", args, err)
		}
	}
}

func TestSpokeKubeconfigWriteErrors(t *testing.T) {
	useClients(t, verifyHub("t"))
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "spoke", "kubeconfig", "spoke", "--out", filepath.Join(file, "kubeconfig")); err == nil ||
		!strings.Contains(err.Error(), "creating") {
		t.Errorf("mkdir: %v", err)
	}
	if _, err := run(t, "spoke", "kubeconfig", "spoke", "--out", t.TempDir()); err == nil ||
		!strings.Contains(err.Error(), "writing") {
		t.Errorf("write: %v", err)
	}
}

func TestVerifyClusterConsoleCA(t *testing.T) {
	useClients(t, verifyHub("tmpl-1"))
	prev := ocloud.DefaultHTTPProbe
	t.Cleanup(func() { ocloud.DefaultHTTPProbe = prev })
	ocloud.DefaultHTTPProbe = func(context.Context, string) (int, error) { return 200, nil }

	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, []byte("not a cert"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "verify", "cluster", "spoke", "--console-ca", caFile); err == nil ||
		!strings.Contains(err.Error(), "no certificates") {
		t.Errorf("bad CA: %v", err)
	}
	if _, err := run(t, "verify", "cluster", "spoke", "--console-ca", filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Error("absent CA: expected an error")
	}
}

func TestVerifyClusterWithO2(t *testing.T) {
	useClients(t, verifyHub("tmpl-1"))
	prevProbe, prevGet := ocloud.DefaultTLSProbe, ocloud.DefaultHTTPProbe
	t.Cleanup(func() { ocloud.DefaultTLSProbe, ocloud.DefaultHTTPProbe = prevProbe, prevGet })
	ocloud.DefaultTLSProbe = func(context.Context, string, string) (ocloud.CertInfo, error) {
		return ocloud.CertInfo{Issuer: "CN=api"}, nil
	}
	ocloud.DefaultHTTPProbe = func(context.Context, string) (int, error) { return 200, nil }

	mux := http.NewServeMux()
	mux.HandleFunc("/O2ims_infrastructureCluster/v1/nodeClusters", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"nodeClusters":[{"nodeClusterId":"id-1","name":"spoke"}]}`))
	})
	mux.HandleFunc("/O2ims_infrastructureCluster/v1/clusterResources", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"clusterResources":[]}`))
	})
	mux.HandleFunc("/O2ims_infrastructureMonitoring/v1/alarms", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"alarms":[]}`))
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/subscriptions", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"subscriptions":[]}`))
	})
	var auth string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		mux.ServeHTTP(w, r)
	})
	srv := httptest.NewServer(handler)
	defer srv.Close()

	out := mustRun(t, "verify", "cluster", "spoke", "--o2-endpoint", srv.URL, "--o2-token", "t")
	if strings.Contains(out, "FAIL") || !strings.Contains(out, "o2 node cluster") {
		t.Errorf("verify:\n%s", out)
	}

	// The token can come from the cache `o2 login` wrote.
	cache := filepath.Join(t.TempDir(), "token.yaml")
	if err := o2.SaveTokenCache(cache, &o2.TokenCache{Endpoint: srv.URL, Token: "cached"}); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "verify", "cluster", "spoke", "--o2-endpoint", srv.URL, "--o2-token-cache", cache); err != nil {
		t.Errorf("cached token: %v", err)
	}

	// A trailing slash on either side still finds the token.
	if err := o2.SaveTokenCache(cache, &o2.TokenCache{Endpoint: srv.URL + "/", Token: "slashed"}); err != nil {
		t.Fatal(err)
	}
	if mustRun(t, "verify", "cluster", "spoke", "--o2-endpoint", srv.URL, "--o2-token-cache", cache); auth != "Bearer slashed" {
		t.Errorf("Authorization = %q", auth)
	}

	// A cache that does not parse is reported, not skipped.
	corrupt := filepath.Join(t.TempDir(), "corrupt.yaml")
	if err := os.WriteFile(corrupt, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "verify", "cluster", "spoke", "--o2-endpoint", srv.URL, "--o2-token-cache", corrupt); err == nil ||
		!strings.Contains(err.Error(), "corrupt.yaml") {
		t.Errorf("corrupt cache: %v", err)
	}

	// A lab CA and a server name, as through a port-forward.
	tlsSrv := httptest.NewTLSServer(handler)
	defer tlsSrv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsSrv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--o2-ca", "--o2-ca-file"} {
		out = mustRun(t, "verify", "cluster", "spoke", "--o2-endpoint", tlsSrv.URL, "--o2-token", "t",
			flag, ca, "--o2-server-name", "example.com")
		if strings.Contains(out, "FAIL") {
			t.Errorf("%s:\n%s", flag, out)
		}
	}
	out, _ = run(t, "verify", "cluster", "spoke", "--o2-endpoint", tlsSrv.URL, "--o2-token", "t",
		"--o2-ca", ca, "--o2-server-name", "wrong.example.net")
	if !strings.Contains(out, "FAIL") {
		t.Errorf("wrong server name passed:\n%s", out)
	}

	// A bad CA file is reported before any request.
	if _, err := run(t, "verify", "cluster", "spoke", "--o2-endpoint", srv.URL, "--o2-ca-file", filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Error("bad CA file: expected an error")
	}
}
