package ocloud

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func TestFetchCA(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	fetched, err := FetchCA(context.Background(), srv.Listener.Addr().String(), "example.com")
	if err != nil {
		t.Fatal(err)
	}
	block, rest := pem.Decode(fetched.PEM)
	if block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 {
		t.Fatalf("PEM = %q", fetched.PEM)
	}
	if len(fetched.Fingerprints) != 1 || !strings.HasPrefix(fetched.Fingerprints[0], "SHA256:") ||
		len(strings.Split(strings.TrimPrefix(fetched.Fingerprints[0], "SHA256:"), ":")) != 32 {
		t.Errorf("fingerprints = %v", fetched.Fingerprints)
	}
	if _, err := FetchCA(context.Background(), "127.0.0.1:1", "x"); err == nil {
		t.Error("closed port: expected an error")
	}
}

func TestFetchRouterCA(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	cert := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	routerCM := func(bundle string) *corev1.ConfigMap {
		return &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: qeRouterCAConfigMap, Namespace: qeRouterCANamespace},
			Data:       map[string]string{qeCABundleKey: bundle},
		}
	}
	ctx := context.Background()

	got, err := FetchRouterCA(ctx, kubetest.Clients([]runtime.Object{routerCM(cert + cert)}))
	if err != nil || len(got.Fingerprints) != 2 || string(got.PEM) != cert+cert {
		t.Errorf("two certificates: %+v, %v", got, err)
	}
	if _, err := FetchRouterCA(ctx, kubetest.Clients([]runtime.Object{routerCM("not pem")})); err == nil ||
		!strings.Contains(err.Error(), "holds no certificate") {
		t.Errorf("no certificate: %v", err)
	}
	if _, err := FetchRouterCA(ctx, kubetest.Clients(nil)); err == nil || !strings.Contains(err.Error(), "reading the router CA") {
		t.Errorf("missing ConfigMap: %v", err)
	}
}
