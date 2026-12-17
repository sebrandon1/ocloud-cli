package kube_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/trace"
)

// writeCA writes a valid self-signed certificate: the clientset loads the CA
// at construction, so it must parse.
func writeCA(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "ocloud-test-ca"},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const testKubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: one
  cluster:
    server: https://one.example.com
    certificate-authority-data: Y2Etb25l
- name: two
  cluster:
    server: https://two.example.com
contexts:
- name: one
  context: {cluster: one, user: one}
- name: two
  context: {cluster: two, user: two}
current-context: one
users:
- name: one
  user: {token: one}
- name: two
  user: {token: two}
`

func writeKubeconfig(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, []byte(testKubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestNewSelectsContext(t *testing.T) {
	path := writeKubeconfig(t)

	c, err := kube.New(path, "two", "")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.Context != "two" {
		t.Errorf("Context = %q, want two", c.Context)
	}
	if c.Config.Host != "https://two.example.com" {
		t.Errorf("Host = %q", c.Config.Host)
	}
	if c.Config.WrapTransport == nil {
		t.Error("the transport is not wrapped for tracing")
	}
}

func TestNewCAFileOverride(t *testing.T) {
	path := writeKubeconfig(t)
	caPath := writeCA(t)

	c, err := kube.New(path, "", caPath)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if c.Config.CAFile != caPath {
		t.Errorf("CAFile = %q, want %q", c.Config.CAFile, caPath)
	}
	if len(c.Config.CAData) != 0 {
		t.Errorf("CAData still set; the kubeconfig CA would win over --ca-file")
	}
	if c.Config.Insecure {
		t.Error("Insecure must stay false")
	}
}

func TestNewCAFileErrors(t *testing.T) {
	path := writeKubeconfig(t)
	missing := filepath.Join(t.TempDir(), "missing.pem")
	if _, err := kube.New(path, "", missing); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("missing CA error = %v, want it to name the path", err)
	}

	empty := filepath.Join(t.TempDir(), "empty.pem")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := kube.New(path, "", empty); err == nil || !strings.Contains(err.Error(), "is empty") {
		t.Errorf("empty CA error = %v", err)
	}
}

func TestNewBadKubeconfig(t *testing.T) {
	if _, err := kube.New(filepath.Join(t.TempDir(), "absent"), "", ""); err == nil {
		t.Fatal("expected an error for a missing kubeconfig")
	}
}

func TestServerVersion(t *testing.T) {
	c := kubetest.Clients(nil)
	got, err := c.ServerVersion()
	if err != nil {
		t.Fatalf("ServerVersion: %v", err)
	}
	if got != "v1.35.9" {
		t.Errorf("ServerVersion = %q, want v1.35.9", got)
	}
}

// versionServer answers the discovery request Traced uses.
func versionServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/version" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"major":"1","minor":"35","gitVersion":"v1.35.0"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestTracedTransport(t *testing.T) {
	t.Cleanup(trace.Disable)
	srv := versionServer(t)
	cfg := &rest.Config{Host: srv.URL}
	kube.Traced(cfg)
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}

	// Disabled: the request works and nothing is traced.
	if _, err := client.Discovery().ServerVersion(); err != nil {
		t.Fatalf("ServerVersion: %v", err)
	}

	var b bytes.Buffer
	trace.Enable(&b)
	if _, err := client.Discovery().ServerVersion(); err != nil {
		t.Fatalf("ServerVersion: %v", err)
	}
	trace.Flush()
	if got := b.String(); got != "→ GET /version\n" {
		t.Errorf("got %q", got)
	}
}

func TestTracedTransportKeepsAnExistingWrapper(t *testing.T) {
	t.Cleanup(trace.Disable)
	srv := versionServer(t)
	chained := false
	cfg := &rest.Config{
		Host: srv.URL,
		WrapTransport: func(rt http.RoundTripper) http.RoundTripper {
			chained = true
			return rt
		},
	}
	kube.Traced(cfg)
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	trace.Enable(&b)
	if _, err := client.Discovery().ServerVersion(); err != nil {
		t.Fatalf("ServerVersion: %v", err)
	}
	trace.Flush()
	if !chained {
		t.Error("the wrapper already on the config was replaced")
	}
	if !strings.Contains(b.String(), "→ GET /version") {
		t.Errorf("got %q", b.String())
	}
}

func TestHasAPIGroup(t *testing.T) {
	ok, err := kube.HasAPIGroup(kubetest.Clients(nil).Discovery, "ocloud.openshift.io")
	if err != nil {
		t.Fatalf("HasAPIGroup: %v", err)
	}
	if ok {
		t.Error("the empty fake cluster should not serve the group")
	}

	// A group the server serves.
	fd := &fakediscovery.FakeDiscovery{Fake: &k8stesting.Fake{}}
	fd.Resources = []*metav1.APIResourceList{{GroupVersion: "ocloud.openshift.io/v1"}}
	if ok, err := kube.HasAPIGroup(fd, "ocloud.openshift.io"); err != nil || !ok {
		t.Errorf("served group: ok=%v, err=%v", ok, err)
	}

	// Discovery failing is not the group being absent: a 4.x hub refuses the
	// O-Cloud group cleanly, an unreachable one must not look the same.
	fd = &fakediscovery.FakeDiscovery{Fake: &k8stesting.Fake{}}
	fd.PrependReactor("get", "group", failedDiscovery)
	if _, err := kube.HasAPIGroup(fd, "ocloud.openshift.io"); err == nil {
		t.Error("discovery error: expected an error")
	}
}

func TestServerVersionError(t *testing.T) {
	fd := &fakediscovery.FakeDiscovery{Fake: &k8stesting.Fake{}}
	fd.PrependReactor("get", "version", failedDiscovery)
	c := &kube.Clients{Discovery: fd}
	if _, err := c.ServerVersion(); err == nil || !strings.Contains(err.Error(), "cluster version") {
		t.Errorf("err = %v", err)
	}
}

func failedDiscovery(k8stesting.Action) (bool, runtime.Object, error) {
	return true, nil, errors.New("discovery unavailable")
}

func TestNewNoKubeconfig(t *testing.T) {
	// client-go resolves the default path once at package init, so setting
	// HOME here would not hide the developer's own ~/.kube/config. Point the
	// default at a directory that has none.
	defaultKubeconfig := clientcmd.RecommendedHomeFile
	clientcmd.RecommendedHomeFile = filepath.Join(t.TempDir(), "config")
	t.Cleanup(func() { clientcmd.RecommendedHomeFile = defaultKubeconfig })

	t.Setenv("KUBECONFIG", "")
	_, err := kube.New("", "", "")
	if err == nil || strings.Contains(err.Error(), "KUBERNETES_MASTER") || !strings.Contains(err.Error(), "pass --kubeconfig or set KUBECONFIG") {
		t.Errorf("no kubeconfig: %v", err)
	}
	if err != nil && !strings.Contains(err.Error(), clientcmd.RecommendedHomeFile) {
		t.Errorf("no kubeconfig: error does not name the default path: %v", err)
	}
	t.Setenv("KUBECONFIG", "/nonexistent/kc")
	_, err = kube.New("", "", "")
	if err == nil || !strings.Contains(err.Error(), "KUBECONFIG names /nonexistent/kc, which does not exist") {
		t.Errorf("missing KUBECONFIG: %v", err)
	}
	_, err = kube.New("/nonexistent/explicit", "", "")
	if err == nil || !strings.Contains(err.Error(), "/nonexistent/explicit") {
		t.Errorf("missing --kubeconfig: %v", err)
	}
}
