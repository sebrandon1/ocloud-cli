package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

// fakeBMCServer is a minimal Redfish endpoint for the BMC command tests.
func fakeBMCServer(t *testing.T, powerState string) (*httptest.Server, *[]string) {
	t.Helper()
	var resets []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/redfish/v1":
			_, _ = w.Write([]byte(`{"RedfishVersion":"1.13"}`))
		case r.URL.Path == "/redfish/v1/Systems/1" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"PowerState":"` + powerState + `"}`))
		case r.URL.Path == "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset":
			var body struct {
				ResetType string `json:"ResetType"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			resets = append(resets, body.ResetType)
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &resets
}

func bmhWithBMC(address string) runtime.Object {
	return kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "example-pool", "example-server-1", map[string]any{
		"spec": map[string]any{
			"bmc": map[string]any{
				"address":         address,
				"credentialsName": "bmc-secret-example-server-1",
			},
		},
	})
}

func bmcSecret() runtime.Object {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "bmc-secret-example-server-1", Namespace: "example-pool"},
		Data:       map[string][]byte{"username": []byte("admin"), "password": []byte("hunter2")},
	}
}

func TestBMCPing(t *testing.T) {
	srv, _ := fakeBMCServer(t, "On")
	useClients(t, kubetest.Clients([]runtime.Object{bmcSecret()},
		bmhWithBMC("redfish-virtualmedia+"+srv.URL+"/redfish/v1/Systems/1")))

	out := mustRun(t, "server", "bmc", "ping", "example-server-1", "--bmc-insecure-tls")
	for _, want := range []string{"example-server-1", "1.13", "On"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestBMCPingError(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(srv.Close)
	useClients(t, kubetest.Clients([]runtime.Object{bmcSecret()},
		bmhWithBMC("redfish-virtualmedia+"+srv.URL+"/redfish/v1/Systems/1")))

	if _, err := run(t, "server", "bmc", "ping", "example-server-1", "--bmc-insecure-tls"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("err = %v", err)
	}
}

func TestBMCPowerNeedsConfirm(t *testing.T) {
	srv, resets := fakeBMCServer(t, "On")
	useClients(t, kubetest.Clients([]runtime.Object{bmcSecret()},
		bmhWithBMC("redfish-virtualmedia+"+srv.URL+"/redfish/v1/Systems/1")))

	_, err := run(t, "server", "bmc", "power", "example-server-1", "--state", "off", "--bmc-insecure-tls")
	if err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Errorf("err = %v", err)
	}
	if len(*resets) != 0 {
		t.Error("power must not be sent without --confirm")
	}
}

func TestBMCPowerOff(t *testing.T) {
	srv, resets := fakeBMCServer(t, "On")
	useClients(t, kubetest.Clients([]runtime.Object{bmcSecret()},
		bmhWithBMC("redfish-virtualmedia+"+srv.URL+"/redfish/v1/Systems/1")))

	out := mustRun(t, "server", "bmc", "power", "example-server-1", "--state", "off", "--confirm", "--bmc-insecure-tls")
	if !strings.Contains(out, "power off") {
		t.Errorf("output = %s", out)
	}
	if len(*resets) != 1 || (*resets)[0] != "GracefulShutdown" {
		t.Errorf("resets = %v", *resets)
	}
}

func TestBMCPowerOn(t *testing.T) {
	srv, resets := fakeBMCServer(t, "Off")
	useClients(t, kubetest.Clients([]runtime.Object{bmcSecret()},
		bmhWithBMC("redfish-virtualmedia+"+srv.URL+"/redfish/v1/Systems/1")))

	// Powering on is not destructive and needs no --confirm.
	mustRun(t, "server", "bmc", "power", "example-server-1", "--state", "on", "--bmc-insecure-tls")
	if len(*resets) != 1 || (*resets)[0] != "On" {
		t.Errorf("resets = %v", *resets)
	}
}

func TestBMCPowerDryRun(t *testing.T) {
	srv, resets := fakeBMCServer(t, "On")
	useClients(t, kubetest.Clients([]runtime.Object{bmcSecret()},
		bmhWithBMC("redfish-virtualmedia+"+srv.URL+"/redfish/v1/Systems/1")))

	out := mustRun(t, "server", "bmc", "power", "example-server-1", "--state", "reset", "--force", "--dry-run", "--bmc-insecure-tls")
	if !strings.Contains(out, "would force reset") || !strings.Contains(out, "ForceRestart") {
		t.Errorf("output = %s", out)
	}
	if len(*resets) != 0 {
		t.Error("dry run must not send a reset")
	}
}

func TestBMCPowerBadState(t *testing.T) {
	_, err := run(t, "server", "bmc", "power", "example-server-1", "--state", "explode")
	if err == nil || !strings.Contains(err.Error(), "on, off or reset") {
		t.Errorf("err = %v", err)
	}
}

func TestBMCPowerStateIgnoresCase(t *testing.T) {
	for _, tc := range []struct {
		state, reset string
		extra        []string
		wantErr      string
	}{
		{state: "OFF", extra: []string{"--force", "--confirm"}, reset: "ForceOff"},
		{state: "Reset", extra: []string{"--force", "--confirm"}, reset: "ForceRestart"},
		{state: "ON", reset: "On"},
		{state: "OFF", wantErr: "--confirm"},
	} {
		t.Run(tc.state+strings.Join(tc.extra, ""), func(t *testing.T) {
			srv, resets := fakeBMCServer(t, "On")
			useClients(t, kubetest.Clients([]runtime.Object{bmcSecret()},
				bmhWithBMC("redfish-virtualmedia+"+srv.URL+"/redfish/v1/Systems/1")))

			args := append([]string{"server", "bmc", "power", "example-server-1", "--state", tc.state, "--bmc-insecure-tls"}, tc.extra...)
			_, err := run(t, args...)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || len(*resets) != 0 {
					t.Errorf("err = %v, resets = %v", err, *resets)
				}
				return
			}
			if err != nil || len(*resets) != 1 || (*resets)[0] != tc.reset {
				t.Errorf("err = %v, resets = %v, want %s", err, *resets, tc.reset)
			}
		})
	}
}

func TestBMCStructuredOutput(t *testing.T) {
	srv, _ := fakeBMCServer(t, "On")
	useClients(t, kubetest.Clients([]runtime.Object{bmcSecret()},
		bmhWithBMC("redfish-virtualmedia+"+srv.URL+"/redfish/v1/Systems/1")))

	var status bmcStatus
	out := mustRun(t, "server", "bmc", "ping", "example-server-1", "--bmc-insecure-tls", "-o", "json")
	if err := json.Unmarshal([]byte(out), &status); err != nil || status.Redfish != "1.13" || status.Power != "On" {
		t.Errorf("ping: %v\n%s", err, out)
	}
	for _, tc := range []struct {
		flag   string
		dryRun bool
	}{{"--dry-run", true}, {"--confirm", false}} {
		var got bmcPowerResult
		out = mustRun(t, "server", "bmc", "power", "example-server-1", "--state", "off", tc.flag, "--bmc-insecure-tls", "-o", "json")
		want := bmcPowerResult{Server: "example-server-1", Action: "power off", ResetType: "GracefulShutdown", DryRun: tc.dryRun}
		if err := json.Unmarshal([]byte(out), &got); err != nil || got != want {
			t.Errorf("power %s: %v\n%s", tc.flag, err, out)
		}
	}
}

func TestBMCPingWithoutPowerState(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/redfish/v1" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"RedfishVersion":"1.13"}`))
	}))
	t.Cleanup(srv.Close)
	useClients(t, kubetest.Clients([]runtime.Object{bmcSecret()},
		bmhWithBMC("redfish-virtualmedia+"+srv.URL+"/redfish/v1/Systems/1")))
	args := []string{"server", "bmc", "ping", "example-server-1", "--bmc-insecure-tls"}

	// The ping still reports; the unknown state is a dash, or absent.
	if out := mustRun(t, args...); !strings.HasSuffix(strings.TrimSpace(out), "-") {
		t.Errorf("table:\n%s", out)
	}
	if out := mustRun(t, append(args, "-o", "json")...); strings.Contains(out, `"power"`) {
		t.Errorf("json:\n%s", out)
	}
}
