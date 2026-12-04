package kube_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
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

func TestHasAPIGroup(t *testing.T) {
	ok, err := kube.HasAPIGroup(kubetest.Clients(nil).Discovery, "ocloud.openshift.io")
	if err != nil {
		t.Fatalf("HasAPIGroup: %v", err)
	}
	if ok {
		t.Error("the empty fake cluster should not serve the group")
	}
}
