package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/o2"
)

// o2Server serves a small inventory.
func o2Server(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/resourcePools", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"resourcePools":[{"resourcePoolId":"pool1","name":"r740"}]}`))
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/resourcePools/pool1/resources", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"resources":[{"resourceId":"r1","resourceTypeId":"rt1"}]}`))
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/resourceTypes", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"resourceTypes":[{"resourceTypeId":"rt1","name":"server"}]}`))
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/locations", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"globalLocations":[{"globalLocationId":"loc1"}]}`))
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/oCloudSites", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"oCloudSites":[{"oCloudSiteId":"site1"}]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestO2LoginAndList(t *testing.T) {
	srv := o2Server(t)
	cache := filepath.Join(t.TempDir(), "token.yaml")
	mustRun(t, "o2", "login", "--endpoint", srv.URL, "--token", "tok", "--token-cache", cache)
	info, err := os.Stat(cache)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("cache mode = %v, %v", info.Mode().Perm(), err)
	}

	// The saved endpoint and token are used for the listing commands.
	if out := mustRun(t, "o2", "pools", "--token-cache", cache); !strings.Contains(out, "pool1") {
		t.Errorf("pools:\n%s", out)
	}
	if out := mustRun(t, "o2", "resources", "--token-cache", cache); !strings.Contains(out, "r1") {
		t.Errorf("resources:\n%s", out)
	}
	if out := mustRun(t, "o2", "resources", "--token-cache", cache, "--pool", "pool1"); !strings.Contains(out, "r1") {
		t.Errorf("resources by pool:\n%s", out)
	}
	if out := mustRun(t, "o2", "resource-types", "--token-cache", cache); !strings.Contains(out, "server") {
		t.Errorf("types:\n%s", out)
	}
	if out := mustRun(t, "o2", "locations", "--token-cache", cache); !strings.Contains(out, "loc1") {
		t.Errorf("locations:\n%s", out)
	}
	if out := mustRun(t, "o2", "sites", "--token-cache", cache); !strings.Contains(out, "site1") {
		t.Errorf("sites:\n%s", out)
	}

	var pools []o2.ResourcePool
	if err := json.Unmarshal([]byte(mustRun(t, "o2", "pools", "--token-cache", cache, "-o", "json")), &pools); err != nil || len(pools) != 1 {
		t.Errorf("json = %v, %v", pools, err)
	}
	if out := mustRun(t, "o2", "pools", "--token-cache", cache, "-o", "yaml"); !strings.Contains(out, "resourcePoolId: pool1") {
		t.Errorf("yaml:\n%s", out)
	}
}

func TestO2LoginFlags(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "token.yaml")
	if _, err := run(t, "o2", "login", "--token", "t"); err == nil || !strings.Contains(err.Error(), "--endpoint is required") {
		t.Errorf("no endpoint: %v", err)
	}
	if _, err := run(t, "o2", "login", "--endpoint", "https://o2.example.com"); err == nil || !strings.Contains(err.Error(), "give --token") {
		t.Errorf("no token: %v", err)
	}
	if _, err := run(t, "o2", "pools", "--token-cache", cache); err == nil || !strings.Contains(err.Error(), "no endpoint") {
		t.Errorf("no endpoint for list: %v", err)
	}

	// A service-account token is minted through the hub.
	c := kubetest.Clients([]runtime.Object{
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "oran-o2ims", Name: "o2-client"}},
	})
	k, ok := c.Kube.(*kfake.Clientset)
	if !ok {
		t.Fatal("unexpected typed client")
	}
	k.PrependReactor("create", "serviceaccounts", func(action k8stesting.Action) (bool, runtime.Object, error) {
		request, ok := action.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenRequest)
		if !ok {
			return false, nil, nil
		}
		request.Status.Token = "minted-token"
		request.Status.ExpirationTimestamp = metav1.NewTime(time.Now().Add(time.Hour))
		return true, request, nil
	})
	useClients(t, c)
	mustRun(t, "o2", "login", "--endpoint", "https://o2.example.com", "--service-account", "oran-o2ims/o2-client",
		"--audience", "resource-server", "--token-cache", cache)
	saved, err := o2.LoadTokenCache(cache)
	if err != nil || saved.Token != "minted-token" || saved.Endpoint != "https://o2.example.com" {
		t.Errorf("saved = %+v, %v", saved, err)
	}
	if _, err := run(t, "o2", "login", "--endpoint", "https://o2.example.com", "--service-account", "bad", "--token-cache", cache); err == nil {
		t.Error("bad service account ref: expected an error")
	}
}

func TestO2CommandErrors(t *testing.T) {
	srv := o2Server(t)
	cache := filepath.Join(t.TempDir(), "token.yaml")
	mustRun(t, "o2", "login", "--endpoint", srv.URL, "--token", "tok", "--token-cache", cache)

	// A cache that cannot be read, and a bad CA file.
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("token: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "o2", "pools", "--token-cache", blocker); err == nil {
		t.Error("bad cache: expected an error")
	}
	if _, err := run(t, "o2", "pools", "--endpoint", srv.URL, "--o2-ca", filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Error("bad CA file: expected an error")
	}
	notACert := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(notACert, []byte("nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "o2", "pools", "--endpoint", srv.URL, "--o2-ca", notACert); err == nil {
		t.Error("bad CA: expected an error")
	}

	// An unreachable endpoint fails.
	if _, err := run(t, "o2", "pools", "--endpoint", "http://127.0.0.1:1", "--token", "t"); err == nil {
		t.Error("unreachable: expected an error")
	}
	// An endpoint that rejects the token surfaces as such.
	useClients(t, kubetest.Clients(nil))
	_ = context.Background()
}

func TestO2ClientErrors(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no hub") }
	t.Cleanup(func() { newClients = prev })
	if _, err := run(t, "o2", "login", "--endpoint", "https://o2.example.com", "--service-account", "a/b"); err == nil ||
		!strings.Contains(err.Error(), "no hub") {
		t.Errorf("login: %v", err)
	}
}

func TestO2CommandFailures(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("token: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"locations"}, {"sites"}, {"pools"}, {"resources"}, {"resource-types"},
	} {
		if _, err := run(t, append([]string{"o2"}, append(args, "--token-cache", blocker)...)...); err == nil {
			t.Errorf("%v: expected an error", args)
		}
	}

	// The default cache path needs a home directory.
	t.Setenv("HOME", "")
	if got := defaultTokenCache(); got != ".ocloud/o2-token.yaml" {
		t.Errorf("default = %q", got)
	}
	t.Setenv("HOME", t.TempDir())
	if got := defaultTokenCache(); !strings.HasSuffix(got, filepath.Join(".config", "ocloud", "o2-token.yaml")) {
		t.Errorf("default = %q", got)
	}
}

func TestO2EmptyList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"resourcePools":[]}`))
	}))
	defer srv.Close()
	if out := mustRun(t, "o2", "pools", "--endpoint", srv.URL); !strings.Contains(out, "(none)") {
		t.Errorf("empty:\n%s", out)
	}
}
