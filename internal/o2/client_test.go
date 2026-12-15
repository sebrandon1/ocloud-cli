package o2

import (
	"bytes"
	"context"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sebrandon1/ocloud-cli/internal/trace"
)

// server serves the inventory paths and records the auth header.
func server(t *testing.T) (*httptest.Server, *string) {
	t.Helper()
	token := ""
	mux := http.NewServeMux()
	fail := func(w http.ResponseWriter, code int) {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"error":"nope"}`))
	}
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/deploymentManagers", func(w http.ResponseWriter, r *http.Request) {
		token = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"deploymentManagers":[{"deploymentManagerId":"dm1","name":"hub","serviceUri":"https://x"}]}`))
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/oCloudSites", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"oCloudSites":[{"oCloudSiteId":"site1","globalLocationId":"loc1"}]}`))
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/resourcePools", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"resourcePools":[{"resourcePoolId":"pool1","name":"r740"}]}`))
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/resourcePools/pool1/resources", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"resources":[{"resourceId":"r1","resourceTypeId":"rt1"},{"resourceId":"r2","resourceTypeId":"rt1"}]}`))
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/resourceTypes", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"resourceTypes":[{"resourceTypeId":"rt1","name":"server"}]}`))
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/locations", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"globalLocations":[{"globalLocationId":"loc1"}]}`))
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/subscriptions", func(w http.ResponseWriter, _ *http.Request) {
		fail(w, http.StatusUnauthorized)
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/alarmDictionaries", func(w http.ResponseWriter, _ *http.Request) {
		fail(w, http.StatusInternalServerError)
	})
	mux.HandleFunc("/bad", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`not json`))
	})
	mux.HandleFunc("/nokey", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"other":[]}`))
	})
	mux.HandleFunc("/stringkey", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"x":"not a list"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &token
}

func TestInventoryGetters(t *testing.T) {
	ctx := context.Background()
	srv, token := server(t)
	c, err := New(srv.URL, "tok")
	if err != nil {
		t.Fatal(err)
	}
	if dms, err := c.DeploymentManagers(ctx); err != nil || len(dms) != 1 || dms[0].DeploymentManagerID != "dm1" {
		t.Errorf("dms = %v, %v", dms, err)
	}
	if *token != "Bearer tok" {
		t.Errorf("auth = %q", *token)
	}
	if sites, err := c.OCloudSites(ctx); err != nil || sites[0].OCloudSiteID != "site1" {
		t.Errorf("sites = %v, %v", sites, err)
	}
	if pools, err := c.ResourcePools(ctx); err != nil || pools[0].ResourcePoolID != "pool1" {
		t.Errorf("pools = %v, %v", pools, err)
	}
	if res, err := c.Resources(ctx, "pool1"); err != nil || len(res) != 2 || res[1].ResourceID != "r2" {
		t.Errorf("resources = %v, %v", res, err)
	}
	if types, err := c.ResourceTypes(ctx); err != nil || types[0].Name != "server" {
		t.Errorf("types = %v, %v", types, err)
	}
	if locs, err := c.Locations(ctx); err != nil || locs[0].GlobalLocationID != "loc1" {
		t.Errorf("locations = %v, %v", locs, err)
	}
}

func TestClientUnauthorizedHint(t *testing.T) {
	srv, _ := server(t)
	c, _ := New(srv.URL, "t")
	c.TokenHint = "the saved token expired at 2026-12-15T11:00:00Z; run: ocloud o2 login --service-account oran-o2ims/test-client"

	err := c.getList(context.Background(), InventoryPrefix+"/subscriptions", "subscriptions", &[]any{})
	if !errors.Is(err, ErrUnauthorized) {
		t.Errorf("401 = %v, want ErrUnauthorized", err)
	}
	for _, want := range []string{"expired at 2026-12-15T11:00:00Z", "run: ocloud o2 login --service-account oran-o2ims/test-client"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("401 = %v, want %q", err, want)
		}
	}
}

func TestClientErrors(t *testing.T) {
	ctx := context.Background()
	srv, _ := server(t)
	c, _ := New(srv.URL, "")

	// 401 is reported as ErrUnauthorized.
	err := c.getList(ctx, InventoryPrefix+"/subscriptions", "subscriptions", &[]any{})
	if !errors.Is(err, ErrUnauthorized) {
		t.Errorf("401 = %v", err)
	}
	if err := c.getList(ctx, InventoryPrefix+"/alarmDictionaries", "alarmDictionaries", &[]any{}); err == nil ||
		!strings.Contains(err.Error(), "500") {
		t.Errorf("500 = %v", err)
	}
	if err := c.getList(ctx, "/bad", "x", &[]any{}); err == nil || !strings.Contains(err.Error(), "decoding") {
		t.Errorf("bad json = %v", err)
	}
	if err := c.getList(ctx, "/nokey", "x", &[]any{}); err == nil || !strings.Contains(err.Error(), `no "x" field`) {
		t.Errorf("no key = %v", err)
	}
	if err := c.getList(ctx, "/stringkey", "x", &[]string{}); err == nil || !strings.Contains(err.Error(), "decoding") {
		t.Errorf("wrong shape = %v", err)
	}

	if _, err := New("", ""); err == nil {
		t.Error("empty endpoint: expected an error")
	}
	if _, err := New("not a url", ""); err == nil {
		t.Error("bad endpoint: expected an error")
	}
	unreachable, _ := New("http://127.0.0.1:1", "")
	if _, err := unreachable.ResourcePools(ctx); err == nil {
		t.Error("unreachable: expected an error")
	}

	if _, err := New("http://[", ""); err == nil {
		t.Error("unparsable endpoint: expected an error")
	}
}

func TestNewWithCA(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"resourcePools":[]}`))
	}))
	defer srv.Close()
	if _, err := NewWithCA(srv.URL, "", []byte("not a cert")); err == nil {
		t.Error("bad CA: expected an error")
	}
	// The system does not know this test CA.
	plain, _ := New(srv.URL, "")
	if _, err := plain.ResourcePools(context.Background()); err == nil {
		t.Error("without the CA: expected a verification error")
	}
	withCA, err := NewWithCA(srv.URL, "", pemFor(srv))
	if err != nil {
		t.Fatal(err)
	}
	if pools, err := withCA.ResourcePools(context.Background()); err != nil || len(pools) != 0 {
		t.Errorf("with CA = %v, %v", pools, err)
	}
}

// pemFor returns the server's certificate as a PEM trust anchor.
func pemFor(srv *httptest.Server) []byte {
	return pemEncode(srv.Certificate().Raw)
}

func pemEncode(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestListShapes(t *testing.T) {
	// The O2 API returns a bare array; a wrapped object is also accepted.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/array":
			_, _ = w.Write([]byte(`[{"resourcePoolId":"p1"}]`))
		case "/wrapped":
			_, _ = w.Write([]byte(`{"resourcePools":[{"resourcePoolId":"p2"}]}`))
		case "/notalist":
			_, _ = w.Write([]byte(`{"other":1}`))
		}
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "")
	var out []ResourcePool
	if err := c.getList(context.Background(), "/array", "resourcePools", &out); err != nil || len(out) != 1 || out[0].ResourcePoolID != "p1" {
		t.Errorf("array = %v, %v", out, err)
	}
	out = nil
	if err := c.getList(context.Background(), "/wrapped", "resourcePools", &out); err != nil || out[0].ResourcePoolID != "p2" {
		t.Errorf("wrapped = %v, %v", out, err)
	}
	if err := c.getList(context.Background(), "/notalist", "resourcePools", &out); err == nil || !strings.Contains(err.Error(), `no "resourcePools" field`) {
		t.Errorf("not a list = %v", err)
	}
}

func TestWithServerName(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	c, err := NewWithCA(srv.URL, "", pemFor(srv))
	if err != nil {
		t.Fatal(err)
	}
	// The httptest certificate carries example.com; the override is what
	// lets a service reached by IP verify under its own name.
	named := c.WithServerName("example.com")
	if named.ServerName != "example.com" {
		t.Errorf("ServerName = %q", named.ServerName)
	}
	if _, err := named.ResourcePools(context.Background()); err != nil {
		t.Errorf("named: %v", err)
	}
	// A name the certificate does not carry must fail verification.
	if _, err := c.WithServerName("wrong.example.net").ResourcePools(context.Background()); err == nil {
		t.Error("wrong server name: expected a verification error")
	}
}

func TestWithServerNameWithoutNewTransport(t *testing.T) {
	srv, _ := server(t)
	// A Client built by hand has no stored transport; WithServerName falls
	// back to the default one instead of panicking.
	c := &Client{BaseURL: srv.URL, HTTP: &http.Client{}}
	if _, err := c.WithServerName("example.com").ResourcePools(context.Background()); err != nil {
		t.Errorf("hand-built client: %v", err)
	}
}

func TestTrace(t *testing.T) {
	t.Cleanup(trace.Disable)
	srv, _ := server(t)
	c, err := New(srv.URL, "tok")
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	trace.Enable(&b)
	if _, err := c.ResourcePools(context.Background()); err != nil {
		t.Fatal(err)
	}
	trace.Flush()
	got := b.String()
	if want := "→ GET " + srv.URL + InventoryPrefix + "/resourcePools\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if strings.Contains(got, "tok") {
		t.Errorf("the token appears in %q", got)
	}
}

func TestTraceSurvivesServerName(t *testing.T) {
	t.Cleanup(trace.Disable)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	c, err := NewWithCA(srv.URL, "", pemFor(srv))
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	trace.Enable(&b)
	// WithServerName replaces the transport; the CA and the trace must both
	// survive, or the request fails verification.
	if _, err := c.WithServerName("example.com").ResourcePools(context.Background()); err != nil {
		t.Fatalf("named: %v", err)
	}
	trace.Flush()
	if !strings.Contains(b.String(), "→ GET "+srv.URL+InventoryPrefix+"/resourcePools") {
		t.Errorf("got %q", b.String())
	}
}

// tlsLocations serves an empty location list over TLS with httptest's own
// CA, which the system does not trust, and returns that CA as PEM.
func tlsLocations(t *testing.T) (*httptest.Server, []byte) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(srv.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	return srv, ca
}

func TestCAFallback(t *testing.T) {
	ctx := context.Background()
	srv, ca := tlsLocations(t)

	// Without a fallback, the error says where the CA comes from.
	plain, err := New(srv.URL, "t")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plain.Locations(ctx); err == nil || !strings.Contains(err.Error(), "default-ingress-cert") {
		t.Errorf("no fallback: %v", err)
	}

	// The fallback is asked once, and the request is retried trusting it.
	client, err := New(srv.URL, "t")
	if err != nil {
		t.Fatal(err)
	}
	var calls int
	client.CAFallback = func(context.Context) ([]byte, error) {
		calls++
		return ca, nil
	}
	if _, err := client.Locations(ctx); err != nil {
		t.Fatalf("with fallback: %v", err)
	}
	if _, err := client.Locations(ctx); err != nil {
		t.Fatalf("second call: %v", err)
	}
	if calls != 1 {
		t.Errorf("fallback called %d times", calls)
	}

	// A fallback that fails leaves the hint in place.
	failing, _ := New(srv.URL, "t")
	failing.CAFallback = func(context.Context) ([]byte, error) { return nil, errors.New("no hub") }
	if _, err := failing.Locations(ctx); err == nil || !strings.Contains(err.Error(), "--o2-ca") {
		t.Errorf("failing fallback: %v", err)
	}

	// So does a fallback that returns something other than a CA bundle.
	garbage, _ := New(srv.URL, "t")
	garbage.CAFallback = func(context.Context) ([]byte, error) { return []byte("not a cert"), nil }
	if _, err := garbage.Locations(ctx); err == nil || !strings.Contains(err.Error(), "--o2-ca") {
		t.Errorf("garbage fallback: %v", err)
	}

	// A client built with its own transport and TLS config keeps it,
	// adding the fallback CA to the roots.
	named, _ := NewWithCA(srv.URL, "t", []byte(otherCA(t)))
	named = named.WithServerName("127.0.0.1")
	named.CAFallback = func(context.Context) ([]byte, error) { return ca, nil }
	if _, err := named.Locations(ctx); err != nil {
		t.Errorf("fallback over a custom CA: %v", err)
	}
}

// An api_versions probe that is the client's first request, as in o2 smoke,
// loads the router CA like any other call (#170).
func TestCAFallbackForAPIVersionsProbe(t *testing.T) {
	ctx := context.Background()
	srv, ca := tlsLocations(t)

	client, err := New(srv.URL, "t")
	if err != nil {
		t.Fatal(err)
	}
	var calls int
	client.CAFallback = func(context.Context) ([]byte, error) {
		calls++
		return ca, nil
	}
	if report := client.ProbeAPIVersions(ctx, "/O2ims_infrastructureInventory"); !report.OK() {
		t.Fatalf("first probe = %+v", report)
	}
	if _, err := client.Locations(ctx); err != nil {
		t.Fatalf("call after the probe: %v", err)
	}
	if calls != 1 {
		t.Errorf("fallback called %d times", calls)
	}

	// Without a fallback, the probe gives the same hint as other calls.
	plain, _ := New(srv.URL, "t")
	if report := plain.ProbeAPIVersions(ctx, "/O2ims_infrastructureInventory"); !strings.Contains(report.Error, "default-ingress-cert") {
		t.Errorf("no fallback: %+v", report)
	}
}

// otherCA is a PEM certificate that did not sign the test server.
func otherCA(t *testing.T) string {
	t.Helper()
	other := httptest.NewTLSServer(http.NotFoundHandler())
	defer other.Close()
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: other.Certificate().Raw}))
}

// A service with no ready pods answers through the router with an HTML page;
// the error names the service instead of dumping the page.
func TestRouterUnavailableError(t *testing.T) {
	page := `<!doctype html><html><head><title>Application is not available</title></head><body>long page</body></html>`
	mux := http.NewServeMux()
	mux.HandleFunc(AlarmsPrefix("v1")+"/alarms", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(page))
	})
	mux.HandleFunc(InventoryPrefix+"/locations", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"detail":"still an API answer"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c, err := New(srv.URL, "t")
	if err != nil {
		t.Fatal(err)
	}

	_, err = c.Alarms(context.Background(), "v1")
	if err == nil || !strings.Contains(err.Error(), "alarms server unavailable") ||
		!strings.Contains(err.Error(), "503 from the router") || !strings.Contains(err.Error(), "ocloud hub info") {
		t.Errorf("router page = %v", err)
	}
	if strings.Contains(err.Error(), "<html") {
		t.Errorf("the router page was printed: %v", err)
	}

	// A JSON problem details body is an API answer and is kept.
	if _, err := c.Locations(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "still an API answer") || strings.Contains(err.Error(), "from the router") {
		t.Errorf("problem details = %v", err)
	}
}

func TestServiceForPath(t *testing.T) {
	for path, want := range map[string]string{
		InventoryPrefix + "/locations":                      "resource server",
		ClusterPrefix + "/nodeClusters":                     "cluster server",
		ArtifactsPrefix + "/managedInfrastructureTemplates": "artifacts server",
		ProvisioningPrefix + "/provisioningRequests":        "provisioning server",
		AlarmsPrefix("v2") + "/alarms":                      "alarms server",
		"/elsewhere":                                        "the O2 service",
	} {
		if got := serviceForPath(path); got != want {
			t.Errorf("serviceForPath(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestRouterUnavailable(t *testing.T) {
	cases := map[string]struct {
		status      int
		contentType string
		body        string
		want        bool
	}{
		"503 html":         {http.StatusServiceUnavailable, "text/html", "<html>", true},
		"502 html":         {http.StatusBadGateway, "text/html", "<html>", true},
		"503 without type": {http.StatusServiceUnavailable, "", "  <html>", true},
		"503 problem json": {http.StatusServiceUnavailable, "application/problem+json", `{"detail":"x"}`, false},
		"500 html":         {http.StatusInternalServerError, "text/html", "<html>", false},
		"503 empty":        {http.StatusServiceUnavailable, "", "", false},
	}
	for name, tc := range cases {
		if got := routerUnavailable(tc.status, tc.contentType, []byte(tc.body)); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
