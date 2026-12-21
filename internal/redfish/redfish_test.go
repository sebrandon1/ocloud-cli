package redfish

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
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

func fakeBootBMC(t *testing.T) (*httptest.Server, *map[string]any) {
	t.Helper()
	var patched map[string]any
	inserted := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/redfish/v1/Systems/1" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"PowerState":"On","Boot":{"BootSourceOverrideTarget":"None","BootSourceOverrideEnabled":"Disabled"},"Links":{"ManagedBy":[{"@odata.id":"/redfish/v1/Managers/1"}]}}`))
		case r.URL.Path == "/redfish/v1/Systems/1" && r.Method == http.MethodPatch:
			if err := json.NewDecoder(r.Body).Decode(&patched); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Path == "/redfish/v1/Managers/1/VirtualMedia" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"/redfish/v1/Managers/1/VirtualMedia/1"}]}`))
		case r.URL.Path == "/redfish/v1/Managers/1/VirtualMedia/1" && r.Method == http.MethodGet:
			_, _ = fmt.Fprintf(w, `{"Name":"Virtual CD","Image":"","Inserted":%s,"MediaTypes":["CD","DVD"],"Actions":{"#VirtualMedia.InsertMedia":{"target":"/redfish/v1/Managers/1/VirtualMedia/1/Actions/VirtualMedia.InsertMedia"},"#VirtualMedia.EjectMedia":{"target":"/redfish/v1/Managers/1/VirtualMedia/1/Actions/VirtualMedia.EjectMedia"}}}`, strconv.FormatBool(inserted))
		case r.URL.Path == "/redfish/v1/Managers/1/VirtualMedia/1/Actions/VirtualMedia.InsertMedia" && r.Method == http.MethodPost:
			inserted = true
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Path == "/redfish/v1/Managers/1/VirtualMedia/1/Actions/VirtualMedia.EjectMedia" && r.Method == http.MethodPost:
			inserted = false
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &patched
}

func TestBootOverride(t *testing.T) {
	srv, patched := fakeBootBMC(t)
	client := clientFor(t, srv, "/redfish/v1/Systems/1")
	boot, err := client.BootOverride(context.Background())
	if err != nil || boot.Target != "None" || boot.Enabled != "Disabled" {
		t.Fatalf("boot = %+v, %v", boot, err)
	}
	if err := client.SetBootOverride(context.Background(), "Pxe", "Once"); err != nil {
		t.Fatal(err)
	}
	bootBody, _ := (*patched)["Boot"].(map[string]any)
	if bootBody["BootSourceOverrideTarget"] != "Pxe" || bootBody["BootSourceOverrideEnabled"] != "Once" {
		t.Errorf("patch = %+v", *patched)
	}
}

func TestVirtualMedia(t *testing.T) {
	srv, _ := fakeBootBMC(t)
	client := clientFor(t, srv, "/redfish/v1/Systems/1")
	media, err := client.VirtualMedia(context.Background())
	if err != nil || len(media) != 1 {
		t.Fatalf("media = %+v, %v", media, err)
	}
	if media[0].Name != "Virtual CD" || len(media[0].MediaTypes) != 2 {
		t.Errorf("media = %+v", media[0])
	}
	if err := client.InsertVirtualMedia(context.Background(), "https://images.example.com/boot.iso"); err != nil {
		t.Fatal(err)
	}
	if err := client.EjectVirtualMedia(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestVirtualMediaNoManager(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redfish/v1/Systems/1":
			_, _ = w.Write([]byte(`{"PowerState":"On"}`))
		case "/redfish/v1/Managers":
			_, _ = w.Write([]byte(`{"Members":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := clientFor(t, srv, "/redfish/v1/Systems/1")
	if _, err := client.VirtualMedia(context.Background()); err == nil {
		t.Error("expected an error")
	}
}

func TestBootOverrideErrors(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	}))
	t.Cleanup(srv.Close)
	client := clientFor(t, srv, "/redfish/v1/Systems/1")
	if _, err := client.BootOverride(context.Background()); err == nil {
		t.Error("BootOverride: expected an error")
	}
	if err := client.SetBootOverride(context.Background(), "Pxe", "Once"); err == nil {
		t.Error("SetBootOverride: expected an error")
	}
	// No system path forces discovery, which also fails.
	if _, err := clientFor(t, srv, "").BootOverride(context.Background()); err == nil {
		t.Error("discovery: expected an error")
	}
}

func TestVirtualMediaErrors(t *testing.T) {
	// The manager's VirtualMedia collection fails.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redfish/v1/Systems/1":
			_, _ = w.Write([]byte(`{"Links":{"ManagedBy":[{"@odata.id":"/redfish/v1/Managers/1"}]}}`))
		case "/redfish/v1/Managers/1/VirtualMedia":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := clientFor(t, srv, "/redfish/v1/Systems/1")
	if _, err := client.VirtualMedia(context.Background()); err == nil {
		t.Error("collection: expected an error")
	}

	// A member cannot be read.
	srv2 := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redfish/v1/Systems/1":
			_, _ = w.Write([]byte(`{"Links":{"ManagedBy":[{"@odata.id":"/redfish/v1/Managers/1"}]}}`))
		case "/redfish/v1/Managers/1/VirtualMedia":
			_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"/redfish/v1/Managers/1/VirtualMedia/1"}]}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv2.Close)
	client = clientFor(t, srv2, "/redfish/v1/Systems/1")
	if _, err := client.VirtualMedia(context.Background()); err == nil {
		t.Error("member: expected an error")
	}
}

func TestIdempotentBootAndMedia(t *testing.T) {
	const image = "https://images.example.com/boot.iso"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redfish/v1/Systems/1":
			if r.Method == http.MethodPatch {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{"Boot":{"BootSourceOverrideTarget":"Pxe","BootSourceOverrideEnabled":"Once"},"Links":{"ManagedBy":[{"@odata.id":"/redfish/v1/Managers/1"}]}}`))
		case "/redfish/v1/Managers/1/VirtualMedia":
			_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"/redfish/v1/Managers/1/VirtualMedia/1"}]}`))
		case "/redfish/v1/Managers/1/VirtualMedia/1":
			_, _ = w.Write([]byte(`{"Name":"Virtual CD","Image":"` + image + `","Inserted":true,"MediaTypes":["CD"],"Actions":{"#VirtualMedia.InsertMedia":{"target":"/redfish/v1/Managers/1/VirtualMedia/1/Actions/VirtualMedia.InsertMedia"}}}`))
		case "/redfish/v1/Managers/1/VirtualMedia/1/Actions/VirtualMedia.InsertMedia":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := clientFor(t, srv, "/redfish/v1/Systems/1")
	if err := client.SetBootOverride(context.Background(), "Pxe", "Once"); err != nil {
		t.Errorf("idempotent boot override: %v", err)
	}
	if err := client.InsertVirtualMedia(context.Background(), image); err != nil {
		t.Errorf("idempotent insert: %v", err)
	}
}

func TestVirtualMediaSkipsEmptyMember(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redfish/v1/Systems/1":
			_, _ = w.Write([]byte(`{"Links":{"ManagedBy":[{"@odata.id":"/redfish/v1/Managers/1"}]}}`))
		case "/redfish/v1/Managers/1/VirtualMedia":
			_, _ = w.Write([]byte(`{"Members":[{}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := clientFor(t, srv, "/redfish/v1/Systems/1")
	media, err := client.VirtualMedia(context.Background())
	if err != nil || len(media) != 0 {
		t.Errorf("media = %+v, %v", media, err)
	}
}

func TestVirtualMediaNoUsableMedia(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redfish/v1/Systems/1":
			_, _ = w.Write([]byte(`{"Links":{"ManagedBy":[{"@odata.id":"/redfish/v1/Managers/1"}]}}`))
		case "/redfish/v1/Managers/1/VirtualMedia":
			_, _ = w.Write([]byte(`{"Members":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := clientFor(t, srv, "/redfish/v1/Systems/1")
	if err := client.InsertVirtualMedia(context.Background(), "https://images.example.com/boot.iso"); err == nil {
		t.Error("insert: expected an error")
	}
	if err := client.EjectVirtualMedia(context.Background()); err != nil {
		t.Errorf("eject with nothing inserted should be a no-op: %v", err)
	}
}

func TestVirtualMediaMissingAction(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redfish/v1/Systems/1":
			_, _ = w.Write([]byte(`{"Links":{"ManagedBy":[{"@odata.id":"/redfish/v1/Managers/1"}]}}`))
		case "/redfish/v1/Managers/1/VirtualMedia":
			_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"/redfish/v1/Managers/1/VirtualMedia/1"}]}`))
		case "/redfish/v1/Managers/1/VirtualMedia/1":
			_, _ = w.Write([]byte(`{"Name":"Virtual CD","Inserted":true,"MediaTypes":["CD"]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := clientFor(t, srv, "/redfish/v1/Systems/1")
	if err := client.InsertVirtualMedia(context.Background(), "https://images.example.com/boot.iso"); err == nil {
		t.Error("insert action: expected an error")
	}
	if err := client.EjectVirtualMedia(context.Background()); err == nil {
		t.Error("eject action: expected an error")
	}
}

func TestChooseVirtualMedia(t *testing.T) {
	media := []VirtualMediaInfo{
		{Path: "usb", MediaTypes: []string{"USB"}},
		{Path: "cd", MediaTypes: []string{"CD"}},
	}
	got, err := chooseVirtualMedia(media, false)
	if err != nil || got.Path != "cd" {
		t.Errorf("cd = %+v, %v", got, err)
	}
	got, err = chooseVirtualMedia(media[:1], false)
	if err != nil || got.Path != "usb" {
		t.Errorf("fallback = %+v, %v", got, err)
	}
	if _, err := chooseVirtualMedia(nil, false); err == nil {
		t.Error("empty: expected an error")
	}
	if _, err := chooseVirtualMedia(media, true); err == nil {
		t.Error("inserted: expected an error")
	}
}

func TestManagerPathErrors(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redfish/v1/Systems/1":
			_, _ = w.Write([]byte(`{}`))
		case "/redfish/v1/Managers":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	client := clientFor(t, srv, "/redfish/v1/Systems/1")
	if _, err := client.VirtualMedia(context.Background()); err == nil {
		t.Error("managers: expected an error")
	}

	srv2 := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redfish/v1/Systems/1":
			_, _ = w.Write([]byte(`{}`))
		case "/redfish/v1/Managers":
			_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"/redfish/v1/Managers/1"},{"@odata.id":"/redfish/v1/Managers/2"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv2.Close)
	client = clientFor(t, srv2, "/redfish/v1/Systems/1")
	if _, err := client.VirtualMedia(context.Background()); err == nil {
		t.Error("multiple managers: expected an error")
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
