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
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	fakediscovery "k8s.io/client-go/discovery/fake"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

// doctorHub is a healthy hub, except for the checks a test cares about.
func doctorHub() *kube.Clients {
	ready := func(name string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "oran-o2ims", Name: name},
			Status: corev1.PodStatus{Phase: corev1.PodRunning,
				Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}}
	}
	typed := []runtime.Object{
		ready("hardwaremanager-server-abc"),
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "openshift-config", Name: "pull-secret"},
			Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)}},
		&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "standard",
			Annotations: map[string]string{"storageclass.kubernetes.io/is-default-class": "true"}}},
	}
	dynamic := []runtime.Object{
		kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "oran-o2ims", "o-cloud-manager.v4.22.3", map[string]any{
			"spec": map[string]any{"version": "4.22.3"}, "status": map[string]any{"phase": "Succeeded"},
		}),
		kubetest.Obj("metal3.io/v1alpha1", "Provisioning", "", "provisioning-configuration", map[string]any{
			"spec": map[string]any{"prometheusExporter": map[string]any{"enabled": true}, "provisioningNetwork": "Managed"},
		}),
		kubetest.Obj("hive.openshift.io/v1", "ClusterImageSet", "", "img", map[string]any{
			"spec": map[string]any{"releaseImage": "quay.io/openshift-release-dev/ocp-release@sha256:abc"},
		}),
		kubetest.Obj("operator.open-cluster-management.io/v1", "MultiClusterHub", "open-cluster-management", "hub", map[string]any{
			"spec": map[string]any{"overrides": map[string]any{"components": []any{
				map[string]any{"name": "siteconfig", "enabled": true},
			}}},
		}),
	}
	for name, v := range map[string]string{"advanced-cluster-management": "2.15.0",
		"openshift-gitops-operator": "1.13.3", "topology-aware-lifecycle-manager": "4.22.1"} {
		dynamic = append(dynamic, kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion",
			"openshift-operators", name+".v"+v, map[string]any{"spec": map[string]any{"version": v}}))
	}
	c := kubetest.Clients(typed, dynamic...)
	fd, ok := c.Discovery.(*fakediscovery.FakeDiscovery)
	if !ok {
		panic("unexpected discovery client")
	}
	for _, gv := range ocloud.RequiredCRDs {
		fd.Resources = append(fd.Resources, &metav1.APIResourceList{GroupVersion: gv.String(), APIResources: []metav1.APIResource{{Name: "x"}}})
	}
	return c
}

func TestHubDoctor(t *testing.T) {
	useClients(t, doctorHub())
	useImageChecker(t, func(context.Context, string, []byte) error { return nil })

	out := mustRun(t, "hub", "doctor")
	if strings.Contains(out, "FAIL") || !strings.Contains(out, "version profile") {
		t.Errorf("doctor:\n%s", out)
	}
	var checks []ocloud.Check
	if err := json.Unmarshal([]byte(mustRun(t, "hub", "doctor", "-o", "json")), &checks); err != nil || len(checks) < 5 {
		t.Errorf("json = %d checks, %v", len(checks), err)
	}

	// A missing CRD fails, and the command exits 1.
	broken := doctorHub()
	fd := broken.Discovery.(*fakediscovery.FakeDiscovery)
	fd.Resources = fd.Resources[1:]
	useClients(t, broken)
	out, err := run(t, "hub", "doctor")
	if err == nil || !errors.Is(err, errChecksFailed) || !strings.Contains(out, "required CRDs") {
		t.Errorf("out=%s err=%v", out, err)
	}
}

func TestHubDoctorNoPullSecret(t *testing.T) {
	c := doctorHub()
	_ = c.Kube.CoreV1().Secrets("openshift-config").Delete(context.Background(), "pull-secret", metav1.DeleteOptions{})
	useClients(t, c)
	out := mustRun(t, "hub", "doctor")
	if !strings.Contains(out, "not checked") {
		t.Errorf("doctor:\n%s", out)
	}
}

func TestSplitServer(t *testing.T) {
	cases := map[string][2]string{
		"https://api.example.com:6443": {"api.example.com:6443", "api.example.com"},
		"https://api.example.com":      {"api.example.com:6443", "api.example.com"},
		"api.example.com:6443/":        {"api.example.com:6443", "api.example.com"},
	}
	for in, want := range cases {
		address, name, err := splitServer(in)
		if err != nil || address != want[0] || name != want[1] {
			t.Errorf("splitServer(%q) = %q %q %v", in, address, name, err)
		}
	}
	for _, bad := range []string{"https://", "192.0.2.10"} {
		if _, _, err := splitServer(bad); err == nil {
			t.Errorf("splitServer(%q): expected an error", bad)
		}
	}
}

func TestServerFromKubeconfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, []byte(spokeKubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := &options{kubeconfig: path}
	if got, err := serverFromKubeconfig(opts, ""); err != nil || got != "https://api.spoke.example.com:6443" {
		t.Errorf("got %q, %v", got, err)
	}
	if got, err := serverFromKubeconfig(opts, "https://other:6443"); err != nil || got != "https://other:6443" {
		t.Errorf("override %q, %v", got, err)
	}
	if _, err := serverFromKubeconfig(&options{kubeconfig: filepath.Join(t.TempDir(), "absent")}, ""); err == nil {
		t.Error("absent: expected an error")
	}
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, []byte("apiVersion: v1\nkind: Config\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := serverFromKubeconfig(&options{kubeconfig: empty}, ""); err == nil || !strings.Contains(err.Error(), "no current kubeconfig context") {
		t.Errorf("no context: %v", err)
	}
}

func TestHubCAFetch(t *testing.T) {
	out := filepath.Join(t.TempDir(), "ca.pem")
	if _, err := run(t, "hub", "ca", "fetch"); err == nil || !strings.Contains(err.Error(), "--out is required") {
		t.Errorf("no --out: %v", err)
	}
	// An unreachable server fails cleanly.
	if _, err := run(t, "hub", "ca", "fetch", "--out", out, "--server", "127.0.0.1:1"); err == nil {
		t.Error("unreachable: expected an error")
	}
	if _, err := run(t, "hub", "ca", "fetch", "--out", out, "--server", "https://"); err == nil {
		t.Error("bad server: expected an error")
	}
}

func TestHubCAFetchSuccess(t *testing.T) {
	// Collect the chain from a local TLS server, as from any hub.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	out := filepath.Join(t.TempDir(), "nested", "ca.pem")
	server := "https://" + srv.Listener.Addr().String()
	if _, err := run(t, "hub", "ca", "fetch", "--out", out, "--server", server); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(out)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v", info.Mode().Perm(), err)
	}
	data, err := os.ReadFile(out)
	if err != nil || !strings.Contains(string(data), "BEGIN CERTIFICATE") {
		t.Errorf("contents = %q, %v", data, err)
	}
}

func TestHubDoctorErrors(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no hub") }
	t.Cleanup(func() { newClients = prev })
	if _, err := run(t, "hub", "doctor"); err == nil || !strings.Contains(err.Error(), "no hub") {
		t.Errorf("doctor: %v", err)
	}
}

func TestHubPullSecret(t *testing.T) {
	c := doctorHub()
	ctx := context.Background()
	if data, err := hubPullSecret(ctx, c); err != nil || len(data) == 0 {
		t.Errorf("data = %q, %v", data, err)
	}
	empty := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "openshift-config", Name: "pull-secret"}}
	useClients(t, kubetest.Clients([]runtime.Object{empty}))
	if _, err := hubPullSecret(ctx, kubetest.Clients([]runtime.Object{empty})); err == nil || !strings.Contains(err.Error(), "has no .dockerconfigjson") {
		t.Errorf("no key: %v", err)
	}
}

func TestHubCAFetchErrors(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	server := "https://" + srv.Listener.Addr().String()
	if _, err := run(t, "hub", "ca", "fetch", "--out", filepath.Join(file, "ca.pem"), "--server", server); err == nil ||
		!strings.Contains(err.Error(), "creating") {
		t.Errorf("mkdir: %v", err)
	}
	if _, err := run(t, "hub", "ca", "fetch", "--out", dir, "--server", server); err == nil ||
		!strings.Contains(err.Error(), "writing") {
		t.Errorf("write: %v", err)
	}
	// A kubeconfig whose context names a missing cluster.
	noServer := filepath.Join(dir, "noserver")
	if err := os.WriteFile(noServer, []byte("apiVersion: v1\nkind: Config\ncurrent-context: x\ncontexts:\n- name: x\n  context: {cluster: absent}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "--kubeconfig", noServer, "hub", "ca", "fetch", "--out", filepath.Join(dir, "ca.pem")); err == nil ||
		!strings.Contains(err.Error(), "has no server") {
		t.Errorf("no server: %v", err)
	}
}

func TestHubCAFetchRouter(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	useClients(t, kubetest.Clients([]runtime.Object{&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "default-ingress-cert", Namespace: "openshift-config-managed"},
		Data:       map[string]string{"ca-bundle.crt": ca},
	}}))
	out := filepath.Join(t.TempDir(), "router-ca.pem")
	mustRun(t, "hub", "ca", "fetch", "--router", "--out", out)
	if got, err := os.ReadFile(out); err != nil || string(got) != ca {
		t.Errorf("router CA = %q, %v", got, err)
	}
	if _, err := run(t, "hub", "ca", "fetch", "--router", "--server", "x", "--out", out); err == nil {
		t.Error("--router with --server: expected an error")
	}
	useClients(t, kubetest.Clients(nil))
	if _, err := run(t, "hub", "ca", "fetch", "--router", "--out", out); err == nil || !strings.Contains(err.Error(), "default-ingress-cert") {
		t.Errorf("no router CA: %v", err)
	}
}
