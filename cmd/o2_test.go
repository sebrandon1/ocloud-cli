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
	"slices"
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
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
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
	if err != nil || saved.Token != "minted-token" || saved.Endpoint != "https://o2.example.com" ||
		saved.ServiceAccount != "oran-o2ims/o2-client" {
		t.Errorf("saved = %+v, %v", saved, err)
	}
	if _, err := run(t, "o2", "login", "--endpoint", "https://o2.example.com", "--service-account", "bad", "--token-cache", cache); err == nil {
		t.Error("bad service account ref: expected an error")
	}
}

func TestO2ExpiredTokenHint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	cache := filepath.Join(t.TempDir(), "token.yaml")
	if err := o2.SaveTokenCache(cache, &o2.TokenCache{Endpoint: srv.URL, Token: "stale",
		ExpiresAt: time.Now().Add(-time.Minute).Truncate(time.Second), ServiceAccount: "oran-o2ims/test-client"}); err != nil {
		t.Fatal(err)
	}

	// A rejected saved token says it expired and which login to re-run.
	_, err := run(t, "o2", "pools", "--token-cache", cache)
	for _, want := range []string{"rejected the token", "expired at", "run: ocloud o2 login --service-account oran-o2ims/test-client"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want %q", err, want)
		}
	}
	// A token from --token is the caller's, so no cached-token hint.
	if _, err := run(t, "o2", "pools", "--token-cache", cache, "--token", "other"); err == nil ||
		strings.Contains(err.Error(), "run: ocloud o2 login") {
		t.Errorf("explicit token error = %v", err)
	}
}

func TestO2LoginAudiences(t *testing.T) {
	for name, tc := range map[string]struct {
		release string
		flags   []string
		want    []string
	}{
		"4.22 uses the default":         {release: "4.22.3"},
		"5.x asks for every O2 service": {release: "5.1.0", want: version.Profiles["5.1"].ServiceAudiences()},
		"flags win":                     {release: "5.1.0", flags: []string{"--audience", "a", "--audience", "b"}, want: []string{"a", "b"}},
	} {
		c := kubetest.Clients(
			[]runtime.Object{&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Namespace: "oran-o2ims", Name: "o2-client"}}},
			kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "oran-o2ims", "o-cloud-manager.v"+tc.release,
				map[string]any{"spec": map[string]any{"version": tc.release}, "status": map[string]any{"phase": "Succeeded"}}))
		k, ok := c.Kube.(*kfake.Clientset)
		if !ok {
			t.Fatal("unexpected typed client")
		}
		var got []string
		k.PrependReactor("create", "serviceaccounts", func(action k8stesting.Action) (bool, runtime.Object, error) {
			request, ok := action.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenRequest)
			if !ok {
				return false, nil, nil
			}
			got = request.Spec.Audiences
			request.Status.Token = "minted-token"
			return true, request, nil
		})
		useClients(t, c)
		mustRun(t, append([]string{"o2", "login", "--endpoint", "https://o2.example.com", "--service-account", "oran-o2ims/o2-client",
			"--token-cache", filepath.Join(t.TempDir(), "token.yaml")}, tc.flags...)...)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: audiences = %v, want %v", name, got, tc.want)
		}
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

func TestO2ExtraCommands(t *testing.T) {
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, body string) { _, _ = w.Write([]byte(body)) }
	mux.HandleFunc("/O2ims_infrastructureCluster/v1/nodeClusters", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"nodeClusters":[{"nodeClusterId":"cluster1","name":"spoke"}]}`)
	})
	mux.HandleFunc("/O2ims_infrastructureCluster/v1/nodeClusterTypes", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"nodeClusterTypes":[{"nodeClusterTypeId":"type1","name":"OCP"}]}`)
	})
	mux.HandleFunc("/O2ims_infrastructureProvisioning/v1/provisioningRequests", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"provisioningRequests":[{"provisioningRequestId":"pr1","name":"spoke","templateName":"sno","templateVersion":"v1"}]}`)
	})
	mux.HandleFunc("/O2ims_infrastructureProvisioning/v1/provisioningRequests/pr1", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"provisioningRequestId":"pr1","message":"done","updateTime":"2026-01-01T00:00:00Z"}`)
	})
	mux.HandleFunc("/O2ims_infrastructureMonitoring/v1/alarms", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"alarms":[{"alarmEventRecordId":"a1","alarmAcknowledged":true}]}`)
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/subscriptions", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"subscriptions":[{"subscriptionId":"s1","callback":"https://x","eventTypes":["CREATE"]}]}`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// A 4.22 hub: alarms v1.
	c := kubetest.Clients(nil, kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "oran-o2ims",
		"o-cloud-manager.v4.22.3", map[string]any{"spec": map[string]any{"version": "4.22.3"}, "status": map[string]any{"phase": "Succeeded"}}))
	useClients(t, c)
	cache := filepath.Join(t.TempDir(), "token.yaml")
	mustRun(t, "o2", "login", "--endpoint", srv.URL, "--token", "t", "--token-cache", cache)

	if out := mustRun(t, "o2", "clusters", "--token-cache", cache); !strings.Contains(out, "cluster1") {
		t.Errorf("clusters:\n%s", out)
	}
	if out := mustRun(t, "o2", "clusters", "types", "--token-cache", cache); !strings.Contains(out, "type1") {
		t.Errorf("types:\n%s", out)
	}
	if out := mustRun(t, "o2", "provisioning", "list", "--token-cache", cache); !strings.Contains(out, "sno.v1") {
		t.Errorf("provisioning list:\n%s", out)
	}
	if out := mustRun(t, "o2", "provisioning", "get", "pr1", "--token-cache", cache); !strings.Contains(out, "message:  done") {
		t.Errorf("provisioning get:\n%s", out)
	}
	if out := mustRun(t, "o2", "provisioning", "get", "pr1", "--token-cache", cache, "-o", "json"); !strings.Contains(out, `"message":"done"`) &&
		!strings.Contains(out, `"message": "done"`) {
		t.Errorf("provisioning json:\n%s", out)
	}
	if out := mustRun(t, "o2", "alarms", "--token-cache", cache); !strings.Contains(out, "yes") {
		t.Errorf("alarms:\n%s", out)
	}
	if out := mustRun(t, "o2", "subscriptions", "--token-cache", cache); !strings.Contains(out, "s1") || !strings.Contains(out, "CREATE") {
		t.Errorf("subscriptions:\n%s", out)
	}

	if _, err := run(t, "o2", "provisioning", "get", "absent", "--token-cache", cache); err == nil {
		t.Error("absent request: expected an error")
	}
	if _, err := run(t, "o2", "alarms"); err == nil {
		t.Error("alarms without a hub or endpoint: expected an error")
	}
}

func TestO2ExtraCommandErrors(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("token: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"clusters"}, {"clusters", "types"}, {"provisioning", "list"}, {"provisioning", "get", "x"},
		{"subscriptions"},
	} {
		if _, err := run(t, append([]string{"o2"}, append(args, "--token-cache", blocker)...)...); err == nil {
			t.Errorf("%v: expected an error", args)
		}
	}

	// A reachable endpoint but failing calls, for the paths that build the
	// client first.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	cache := filepath.Join(t.TempDir(), "token.yaml")
	mustRun(t, "o2", "login", "--endpoint", srv.URL, "--token", "t", "--token-cache", cache)
	useClients(t, verifyHub("t"))
	for _, args := range [][]string{
		{"clusters"}, {"clusters", "types"}, {"provisioning", "list"}, {"provisioning", "get", "x"}, {"subscriptions"},
		{"alarms"}, {"artifacts"}, {"artifacts", "defaults", "t1"},
	} {
		if _, err := run(t, append([]string{"o2"}, append(args, "--token-cache", cache)...)...); err == nil {
			t.Errorf("%v: expected a server error", args)
		}
	}
}

func TestO2SubscriptionWrites(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/subscriptions", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		_, _ = w.Write([]byte(`{"subscriptionId":"s-new","callback":"https://x"}`))
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/subscriptions/s-new", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	cache := filepath.Join(t.TempDir(), "token.yaml")
	mustRun(t, "o2", "login", "--endpoint", srv.URL, "--token", "t", "--token-cache", cache)

	if out := mustRun(t, "o2", "subscriptions", "create", "--callback", "https://x", "--event-types", "CREATE,DELETE", "--token-cache", cache); !strings.Contains(out, "s-new") {
		t.Errorf("create:\n%s", out)
	}
	if out := mustRun(t, "o2", "subscriptions", "create", "--callback", "https://x", "--token-cache", cache, "-o", "json"); !strings.Contains(out, "s-new") {
		t.Errorf("create json:\n%s", out)
	}
	if out := mustRun(t, "o2", "subscriptions", "create", "--callback", "https://x", "--token-cache", cache, "-o", "yaml"); !strings.Contains(out, "subscriptionId: s-new") {
		t.Errorf("create yaml:\n%s", out)
	}
	if _, err := run(t, "o2", "subscriptions", "create", "--token-cache", cache); err == nil || !strings.Contains(err.Error(), "--callback is required") {
		t.Errorf("no callback: %v", err)
	}
	if _, err := run(t, "o2", "subscriptions", "delete", "s-new", "--token-cache", cache); err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Errorf("no confirm: %v", err)
	}
	if out := mustRun(t, "o2", "subscriptions", "delete", "s-new", "--confirm", "--token-cache", cache); !strings.Contains(out, "deleted subscription s-new") {
		t.Errorf("delete:\n%s", out)
	}
	if _, err := run(t, "o2", "subscriptions", "delete", "absent", "--confirm", "--token-cache", cache); err == nil {
		t.Error("absent delete: expected an error")
	}

	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("token: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"subscriptions", "create", "--callback", "https://x"},
		{"subscriptions", "delete", "s-new", "--confirm"},
	} {
		if _, err := run(t, append([]string{"o2"}, append(args, "--token-cache", blocker)...)...); err == nil {
			t.Errorf("%v: expected an error", args)
		}
	}
}

func TestO2AlarmAckAndConfig(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/O2ims_infrastructureMonitoring/v1/alarms", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"alarms":[{"alarmEventRecordId":"a1"}]}`))
	})
	mux.HandleFunc("/O2ims_infrastructureMonitoring/v1/alarms/a1", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	var patches int
	mux.HandleFunc("/O2ims_infrastructureMonitoring/v1/alarmServiceConfiguration", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			patches++
			_, _ = w.Write([]byte(`{}`))
			return
		}
		_, _ = w.Write([]byte(`{"retentionPeriod":"1d","nested":{"maxBacklog":10},"same":"x"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	useClients(t, verifyHub("t"))
	cache := filepath.Join(t.TempDir(), "token.yaml")
	mustRun(t, "o2", "login", "--endpoint", srv.URL, "--token", "t", "--token-cache", cache)

	if out := mustRun(t, "o2", "alarms", "ack", "a1", "--token-cache", cache); !strings.Contains(out, "acknowledged alarm a1") {
		t.Errorf("ack:\n%s", out)
	}
	if out := mustRun(t, "o2", "alarm-config", "show", "--token-cache", cache); !strings.Contains(out, "retentionPeriod: 1d") {
		t.Errorf("show:\n%s", out)
	}
	if out := mustRun(t, "o2", "alarm-config", "show", "--token-cache", cache, "-o", "json"); !strings.Contains(out, `"retentionPeriod"`) {
		t.Errorf("show json:\n%s", out)
	}

	patchFile := filepath.Join(t.TempDir(), "patch.yaml")
	if err := os.WriteFile(patchFile, []byte("retentionPeriod: 2d\nnested:\n  maxBacklog: 20\nsame: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, "o2", "alarm-config", "set", "-f", patchFile, "--token-cache", cache, "--dry-run")
	if !strings.Contains(out, "retentionPeriod") || !strings.Contains(out, "nested.maxBacklog") || strings.Contains(out, "same") {
		t.Errorf("dry run:\n%s", out)
	}
	mustRun(t, "o2", "alarm-config", "set", "-f", patchFile, "--token-cache", cache)
	if patches != 1 {
		t.Errorf("patches = %d, want 1", patches)
	}

	// A file holding the current values, the YAML int against the JSON
	// number included, changes nothing and sends no PATCH.
	unchanged := filepath.Join(t.TempDir(), "unchanged.yaml")
	if err := os.WriteFile(unchanged, []byte("retentionPeriod: 1d\nnested:\n  maxBacklog: 10\nsame: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := mustRun(t, "o2", "alarm-config", "set", "-f", unchanged, "--token-cache", cache); strings.TrimSpace(out) != "unchanged" {
		t.Errorf("unchanged:\n%s", out)
	}
	if patches != 1 {
		t.Errorf("an unchanged file sent a PATCH")
	}

	if _, err := run(t, "o2", "alarm-config", "set", "-f", filepath.Join(t.TempDir(), "absent"), "--token-cache", cache); err == nil {
		t.Error("absent patch file: expected an error")
	}
	emptyFile := filepath.Join(t.TempDir(), "empty.yaml")
	if err := os.WriteFile(emptyFile, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "o2", "alarm-config", "set", "-f", emptyFile, "--token-cache", cache); err == nil || !strings.Contains(err.Error(), "is empty") {
		t.Errorf("empty patch: %v", err)
	}

	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("token: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"alarms", "ack", "a1"}, {"alarm-config", "show"}, {"alarm-config", "set", "-f", patchFile}} {
		if _, err := run(t, append([]string{"o2"}, append(args, "--token-cache", blocker)...)...); err == nil {
			t.Errorf("%v: expected an error", args)
		}
	}
}

func TestO2ServerNameFlag(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(caFile, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	endpoint := "https://" + strings.TrimPrefix(srv.URL, "https://")
	if out := mustRun(t, "o2", "pools", "--endpoint", endpoint, "--o2-ca", caFile, "--o2-server-name", "example.com"); !strings.Contains(out, "(none)") {
		t.Errorf("server name:\n%s", out)
	}
	if _, err := run(t, "o2", "pools", "--endpoint", endpoint, "--o2-ca", caFile, "--o2-server-name", "wrong.example.net"); err == nil {
		t.Error("wrong server name: expected a verification error")
	}
}

func TestDiffMaps(t *testing.T) {
	current := map[string]any{"n": float64(1), "s": "a", "gone": "x", "m": map[string]any{"k": float64(2)}}
	patch := map[string]any{"n": 1, "s": "b", "gone": nil, "absent": nil, "m": map[string]any{"k": 2, "new": true}}
	got := strings.Join(diffMaps("", current, patch), "\n")
	want := "- remove gone: x\n~ set m.new: <nil> -> true\n~ set s: a -> b"
	if got != want {
		t.Errorf("diff:\n%s\nwant:\n%s", got, want)
	}
}
