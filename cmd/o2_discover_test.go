package cmd

import (
	"context"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

// TestO2DiscoversEndpointAndRouterCA runs an o2 command with neither
// --endpoint nor --o2-ca: the endpoint comes from the hub's Inventory and the
// router CA from openshift-config-managed/default-ingress-cert.
func TestO2DiscoversEndpointAndRouterCA(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/locations") {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`[{"globalLocationId":"loc-1","name":"lab"}]`))
	}))
	defer srv.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	host := strings.TrimPrefix(srv.URL, "https://")

	hub := kubetest.Clients(
		[]runtime.Object{&corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: "default-ingress-cert", Namespace: "openshift-config-managed"},
			Data:       map[string]string{"ca-bundle.crt": string(ca)},
		}},
		kubetest.Obj("ocloud.openshift.io/v1alpha1", "Inventory", "oran-o2ims", "default", map[string]any{
			"status": map[string]any{"ingressHost": host},
		}),
	)
	useClients(t, hub)
	cache := filepath.Join(t.TempDir(), "token.yaml")
	out := mustRun(t, "o2", "locations", "--token", "t", "--token-cache", cache)
	if !strings.Contains(out, "loc-1") {
		t.Errorf("locations:\n%s", out)
	}

	// o2 login saves the discovered endpoint.
	mustRun(t, "o2", "login", "--token", "t", "--token-cache", cache)
	if out := mustRun(t, "o2", "locations", "--token-cache", cache); !strings.Contains(out, "loc-1") {
		t.Errorf("after login:\n%s", out)
	}
}

func TestO2NoEndpointHint(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	_, err := run(t, "o2", "locations", "--token", "t", "--token-cache", filepath.Join(t.TempDir(), "c.yaml"))
	if err == nil || !strings.Contains(err.Error(), "point --kubeconfig at the hub") {
		t.Errorf("no endpoint: %v", err)
	}
}

func TestO2HubLookupErrors(t *testing.T) {
	if _, err := discoverO2Endpoint(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "no hub") {
		t.Errorf("nil hub: %v", err)
	}
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no kubeconfig found") }
	t.Cleanup(func() { newClients = prev })
	hub := &options{}
	if _, err := discoverO2Endpoint(context.Background(), hub); err == nil || !strings.Contains(err.Error(), "no kubeconfig") {
		t.Errorf("endpoint: %v", err)
	}
	if _, err := routerCAFrom(hub)(context.Background()); err == nil || !strings.Contains(err.Error(), "no kubeconfig") {
		t.Errorf("router CA: %v", err)
	}
	useClients(t, kubetest.Clients(nil, kubetest.Obj("ocloud.openshift.io/v1alpha1", "Inventory", "oran-o2ims", "default", nil)))
	if _, err := discoverO2Endpoint(context.Background(), hub); err == nil || !strings.Contains(err.Error(), "no status.ingressHost") {
		t.Errorf("no ingress host: %v", err)
	}
}
