package redfish

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sebrandon1/ocloud-cli/internal/trace"
)

func TestNormalize(t *testing.T) {
	cases := []struct {
		address string
		base    string
		system  string
	}{
		{
			"redfish-virtualmedia+https://192.0.2.10/redfish/v1/Systems/1",
			"https://192.0.2.10", "/redfish/v1/Systems/1",
		},
		{
			"idrac-virtualmedia+https://192.0.2.11/redfish/v1/Systems/System.Embedded.1",
			"https://192.0.2.11", "/redfish/v1/Systems/System.Embedded.1",
		},
		{"https://192.0.2.12", "https://192.0.2.12", ""},
	}
	for _, tc := range cases {
		base, system, err := normalize(tc.address)
		if err != nil {
			t.Fatalf("normalize(%q): %v", tc.address, err)
		}
		if base != tc.base || system != tc.system {
			t.Errorf("normalize(%q) = %q, %q; want %q, %q", tc.address, base, system, tc.base, tc.system)
		}
	}

	if _, _, err := normalize("not-a-url"); err == nil {
		t.Error("expected an error for an invalid address")
	}
}

// fakeBMC serves a minimal Redfish endpoint.
func fakeBMC(t *testing.T, powerState string, requireAuth bool) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requireAuth {
			user, pass, ok := r.BasicAuth()
			if !ok || user != "admin" || pass != "hunter2" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
		switch {
		case r.URL.Path == "/redfish/v1":
			_, _ = w.Write([]byte(`{"RedfishVersion":"1.13"}`))
		case r.URL.Path == "/redfish/v1/Systems":
			_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"/redfish/v1/Systems/1"}]}`))
		case r.URL.Path == "/redfish/v1/Systems/1" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"PowerState":"` + powerState + `"}`))
		case r.URL.Path == "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset" && r.Method == http.MethodPost:
			var body struct {
				ResetType string `json:"ResetType"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.ResetType == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func clientFor(t *testing.T, srv *httptest.Server, systemPath string) *Client {
	t.Helper()
	address := "redfish-virtualmedia+" + srv.URL
	if systemPath != "" {
		address += systemPath
	}
	c, err := New(address, "admin", "hunter2", true)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestPing(t *testing.T) {
	srv := fakeBMC(t, "On", true)
	c := clientFor(t, srv, "/redfish/v1/Systems/1")
	version, err := c.Ping(context.Background())
	if err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if version != "1.13" {
		t.Errorf("version = %q", version)
	}
}

func TestPingUnauthorized(t *testing.T) {
	srv := fakeBMC(t, "On", true)
	c, err := New("redfish-virtualmedia+"+srv.URL, "admin", "wrong", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Ping(context.Background()); err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("err = %v", err)
	}
}

func TestPowerState(t *testing.T) {
	srv := fakeBMC(t, "On", false)
	c := clientFor(t, srv, "/redfish/v1/Systems/1")
	state, err := c.PowerState(context.Background())
	if err != nil {
		t.Fatalf("PowerState: %v", err)
	}
	if state != "On" {
		t.Errorf("state = %q", state)
	}
}

func TestSystemDiscovery(t *testing.T) {
	srv := fakeBMC(t, "Off", false)
	c := clientFor(t, srv, "")
	path, err := c.SystemPath(context.Background())
	if err != nil {
		t.Fatalf("SystemPath: %v", err)
	}
	if path != "/redfish/v1/Systems/1" {
		t.Errorf("path = %q", path)
	}
}

func TestSystemDiscoveryEmpty(t *testing.T) {
	// A BMC with no computer systems, or one whose member has no path, is an
	// error rather than an empty path that later requests would 404 on.
	for _, body := range []string{`{"Members":[]}`, `{"Members":[{}]}`} {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/redfish/v1/Systems" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(srv.Close)
		if _, err := clientFor(t, srv, "").SystemPath(context.Background()); err == nil {
			t.Errorf("%s: expected an error", body)
		}
	}
}

func TestSystemDiscoveryRefusesSeveralSystems(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/redfish/v1/Systems" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"/redfish/v1/Systems/a"},{"@odata.id":"/redfish/v1/Systems/b"}]}`))
	}))
	t.Cleanup(srv.Close)
	err := clientFor(t, srv, "").SetPower(context.Background(), "ForceOff")
	if err == nil || !strings.Contains(err.Error(), "/redfish/v1/Systems/a, /redfish/v1/Systems/b") {
		t.Errorf("err = %v", err)
	}
}

func TestPowerStateError(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	}))
	t.Cleanup(srv.Close)
	if _, err := clientFor(t, srv, "/redfish/v1/Systems/1").PowerState(context.Background()); err == nil {
		t.Error("power state: expected an error")
	}
	// Without a system path the discovery request itself fails.
	if err := clientFor(t, srv, "").SetPower(context.Background(), "On"); err == nil {
		t.Error("system discovery: expected an error")
	}
}

func TestSetPower(t *testing.T) {
	srv := fakeBMC(t, "On", false)
	c := clientFor(t, srv, "/redfish/v1/Systems/1")
	if err := c.SetPower(context.Background(), "GracefulShutdown"); err != nil {
		t.Fatalf("SetPower: %v", err)
	}
}

func TestSetPowerError(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	}))
	t.Cleanup(srv.Close)
	c := clientFor(t, srv, "/redfish/v1/Systems/1")
	if err := c.SetPower(context.Background(), "On"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("err = %v", err)
	}
}

func TestIdentity(t *testing.T) {
	a, err := Identity("idrac-virtualmedia+https://BMC.example.com/redfish/v1/Systems/System.Embedded.1/")
	if err != nil {
		t.Fatal(err)
	}
	b, err := Identity("redfish+https://bmc.example.com/redfish/v1/Systems/System.Embedded.1")
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Errorf("identities differ: %q vs %q", a, b)
	}
	c, _ := Identity("redfish-virtualmedia+https://bmc.example.com/redfish/v1/Systems/other")
	if c == a {
		t.Error("different systems on one emulator must not match")
	}
	if _, err := Identity("not a url"); err == nil {
		t.Error("expected an error")
	}
}

func TestTrace(t *testing.T) {
	t.Cleanup(trace.Disable)
	srv := fakeBMC(t, "On", true)
	c := clientFor(t, srv, "/redfish/v1/Systems/1")
	var b bytes.Buffer
	trace.Enable(&b)
	if _, err := c.Ping(context.Background()); err != nil {
		t.Fatal(err)
	}
	trace.Flush()
	got := b.String()
	if want := "→ GET " + srv.URL + "/redfish/v1\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	for _, secret := range []string{"admin", "hunter2"} {
		if strings.Contains(got, secret) {
			t.Errorf("%q leaked into %q", secret, got)
		}
	}
}
