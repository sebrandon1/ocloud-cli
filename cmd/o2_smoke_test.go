package cmd

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

// smokeRoutes is a healthy O2 endpoint: every service answers.
func smokeRoutes() map[string]http.HandlerFunc {
	body := func(s string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(s)) }
	}
	versions := func(prefix string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Version", "v1")
			_, _ = fmt.Fprintf(w, `{"uriPrefix":%q,"apiVersions":["v1"]}`, prefix)
		}
	}
	return map[string]http.HandlerFunc{
		"/O2ims_infrastructureInventory/api_versions":                      versions("/O2ims_infrastructureInventory/v2"),
		"/O2ims_infrastructureInventory/v2/locations":                      body(`{"globalLocations":[{"globalLocationId":"loc1"}]}`),
		"/O2ims_infrastructureInventory/v2/oCloudSites":                    body(`{"oCloudSites":[{"oCloudSiteId":"site1"}]}`),
		"/O2ims_infrastructureInventory/v2/resourcePools":                  body(`{"resourcePools":[{"resourcePoolId":"pool1"}]}`),
		"/O2ims_infrastructureInventory/v2/resourcePools/pool1/resources":  body(`{"resources":[{"resourceId":"r1"}]}`),
		"/O2ims_infrastructureInventory/v2/resourceTypes":                  body(`{"resourceTypes":[{"resourceTypeId":"rt1"}]}`),
		"/O2ims_infrastructureInventory/v2/subscriptions":                  body(`{"subscriptions":[]}`),
		"/O2ims_infrastructureCluster/api_versions":                        versions("/O2ims_infrastructureCluster/v1"),
		"/O2ims_infrastructureCluster/v1/nodeClusters":                     body(`{"nodeClusters":[]}`),
		"/O2ims_infrastructureCluster/v1/nodeClusterTypes":                 body(`{"nodeClusterTypes":[]}`),
		"/O2ims_infrastructureArtifacts/api_versions":                      versions("/O2ims_infrastructureArtifacts/v1"),
		"/O2ims_infrastructureArtifacts/v1/managedInfrastructureTemplates": body(`{"managedInfrastructureTemplates":[]}`),
		"/O2ims_infrastructureProvisioning/api_versions":                   versions("/O2ims_infrastructureProvisioning/v1"),
		"/O2ims_infrastructureProvisioning/v1/provisioningRequests":        body(`{"provisioningRequests":[]}`),
		"/O2ims_infrastructureMonitoring/api_versions":                     versions("/O2ims_infrastructureMonitoring/v1"),
		"/O2ims_infrastructureMonitoring/v1/alarms":                        body(`{"alarms":[]}`),
		"/metrics": body("# HELP o2_up 1\n"),
	}
}

func smokeServer(t *testing.T, overrides map[string]http.HandlerFunc) *httptest.Server {
	t.Helper()
	routes := smokeRoutes()
	for path, handler := range overrides {
		routes[path] = handler
	}
	mux := http.NewServeMux()
	for path, handler := range routes {
		mux.HandleFunc(path, handler)
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	// The alarms version comes from the hub profile; a hub-less fake keeps it
	// at the 4.22 default (v1).
	useClients(t, kubetest.Clients(nil))
	return srv
}

func smokeArgs(srv *httptest.Server, extra ...string) []string {
	return append([]string{"o2", "smoke", "--endpoint", srv.URL, "--token", "t",
		"--token-cache", filepath.Join("/nonexistent", "token.yaml")}, extra...)
}

func TestO2Smoke(t *testing.T) {
	srv := smokeServer(t, nil)
	out := mustRun(t, smokeArgs(srv)...)
	if !strings.Contains(out, "16 of 16 checks passed") {
		t.Errorf("smoke =\n%s", out)
	}
	for _, want := range []string{"api_versions", "Version: v1", "1 items", "locations"} {
		if !strings.Contains(out, want) {
			t.Errorf("smoke does not report %q:\n%s", want, out)
		}
	}

	// Metrics is opt-in because it needs a Prometheus-capable token.
	out = mustRun(t, smokeArgs(srv, "--metrics")...)
	if !strings.Contains(out, "17 of 17 checks passed") {
		t.Errorf("smoke --metrics =\n%s", out)
	}
	if _, err := run(t, smokeArgs(srv)...); err != nil {
		t.Errorf("smoke without --metrics probes /metrics: %v", err)
	}

	// The report is machine-readable too.
	for _, format := range []string{"json", "yaml"} {
		out := mustRun(t, smokeArgs(srv, "-o", format)...)
		if !strings.Contains(out, "api_versions") || !strings.Contains(out, srv.URL) {
			t.Errorf("smoke -o %s =\n%s", format, out)
		}
	}
}

func TestO2SmokeMetricsFailure(t *testing.T) {
	srv := smokeServer(t, map[string]http.HandlerFunc{
		"/metrics": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) },
	})
	out, err := run(t, smokeArgs(srv, "--metrics")...)
	if err == nil || !strings.Contains(err.Error(), "1 of 17 checks failed") {
		t.Errorf("error = %v", err)
	}
	if !strings.Contains(out, "metrics") || !strings.Contains(out, "HTTP 403") {
		t.Errorf("smoke =\n%s", out)
	}
}

// Without a readable hub the alarms are probed at the 4.22 version.
func TestSmokeAlarmsVersionWithoutHub(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no hub") }
	t.Cleanup(func() { newClients = prev })
	if got := smokeAlarmsVersion(&cobra.Command{}, &options{}); got != "v1" {
		t.Errorf("alarms version = %q, want v1", got)
	}
}

func TestO2SmokeReportsFailures(t *testing.T) {
	unauthorized := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }
	srv := smokeServer(t, map[string]http.HandlerFunc{
		"/O2ims_infrastructureMonitoring/v1/alarms": unauthorized,
	})
	out, err := run(t, smokeArgs(srv)...)
	if err == nil || !strings.Contains(err.Error(), "1 of 16 checks failed") {
		t.Errorf("error = %v", err)
	}
	if !strings.Contains(out, "FAIL") || !strings.Contains(out, "rejected the token") {
		t.Errorf("smoke =\n%s", out)
	}
}

func TestO2SmokeSaveAndCompare(t *testing.T) {
	srv := smokeServer(t, nil)
	saved := filepath.Join(t.TempDir(), "smoke.yaml")
	mustRun(t, smokeArgs(srv, "--save", saved)...)
	report, err := loadSmoke(saved)
	if err != nil || len(report.Checks) != 16 || report.Endpoint != srv.URL {
		t.Fatalf("saved = %+v, %v", report, err)
	}

	// The same report has nothing to diff.
	if out := mustRun(t, smokeArgs(srv, "--compare", saved)...); !strings.Contains(out, "no change from the saved report") {
		t.Errorf("unchanged compare =\n%s", out)
	}

	// A changed count, a dropped check and a new one all show up.
	report.Checks[1].Detail = "0 items"
	report.Checks = append(report.Checks, smokeRow{Service: "legacy", Check: "old", Result: "PASS"})
	report.Checks[0].Service = "inventory-gone"
	body, err := yamlx.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	before := filepath.Join(t.TempDir(), "before.yaml")
	if err := os.WriteFile(before, body, 0o644); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, smokeArgs(srv, "--compare", before)...)
	for _, want := range []string{"changed", "added", "removed", "inventory-gone"} {
		if !strings.Contains(out, want) {
			t.Errorf("compare does not report %q:\n%s", want, out)
		}
	}
}
