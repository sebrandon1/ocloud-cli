package o2

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProbeAPIVersions(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == InventoryRoot+"/api_versions" {
			w.Header().Set("Version", "v2")
			_, _ = w.Write([]byte(`{"uriPrefix":"/O2ims_infrastructureInventory/v2","apiVersions":["v2"]}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"detail":"nope"}`))
	}))
	defer srv.Close()
	c, err := New(srv.URL, "t")
	if err != nil {
		t.Fatal(err)
	}

	got := c.ProbeAPIVersions(context.Background(), InventoryRoot)
	if !got.OK() || got.Status != http.StatusOK || got.VersionHeader != "v2" ||
		got.URIPrefix != "/O2ims_infrastructureInventory/v2" || len(got.Versions) != 1 || got.Versions[0] != "v2" {
		t.Errorf("probe = %+v", got)
	}

	unauthorized := c.ProbeAPIVersions(context.Background(), ClusterRoot)
	if unauthorized.OK() || unauthorized.Status != http.StatusUnauthorized ||
		!strings.Contains(unauthorized.Error, "HTTP 401") {
		t.Errorf("unauthorized probe = %+v", unauthorized)
	}

	// A router page for a down service names it instead of the page.
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("<html>Application is not available</html>"))
	}))
	defer page.Close()
	cPage, err := New(page.URL, "t")
	if err != nil {
		t.Fatal(err)
	}
	if probe := cPage.ProbeAPIVersions(context.Background(), InventoryRoot); probe.OK() ||
		!strings.Contains(probe.Error, "resource server unavailable") ||
		strings.Contains(probe.Error, "<html>") {
		t.Errorf("router page probe = %+v", probe)
	}

	// A connection failure is part of the report, not an error to check.
	srv.Close()
	if probe := c.ProbeAPIVersions(context.Background(), InventoryRoot); probe.OK() || probe.Error == "" {
		t.Errorf("closed server = %+v", probe)
	}
}

func TestDoRawTransportError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	client, err := New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	server.Close()
	if _, err := client.DoRaw(context.Background(), http.MethodGet, "/x", nil, ""); err == nil {
		t.Error("closed server accepted")
	}
}

func TestDoRawReadError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "10")
		_, _ = w.Write([]byte("short"))
	}))
	defer server.Close()
	client, err := New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.DoRaw(context.Background(), http.MethodGet, "/x", nil, ""); err == nil {
		t.Error("truncated body accepted")
	}
}
