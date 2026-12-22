package cmd

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func conformanceServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	for _, root := range []string{
		"/O2ims_infrastructureInventory",
		"/O2ims_infrastructureCluster",
		"/O2ims_infrastructureArtifacts",
		"/O2ims_infrastructureProvisioning",
		"/O2ims_infrastructureMonitoring",
	} {
		mux.HandleFunc(root+"/api_versions", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"uriPrefix":"`+root+`","apiVersions":["v1"]}`)
		})
	}
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/resourcePools", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"resourcePools":[]}`)
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/locations", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/locations/does-not-exist", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"title":"Not Found","status":404}`)
	})
	mux.HandleFunc("/O2ims_infrastructureMonitoring/v1/alarms", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"alarms":[]}`)
	})
	mux.HandleFunc("/O2ims_infrastructureMonitoring/v2/alarms", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"alarms":[]}`)
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/subscriptions", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			_, _ = io.WriteString(w, `{"subscriptions":[{"subscriptionId":"s1"}]}`)
		case http.MethodPost:
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), "://invalid") {
				http.Error(w, `{"title":"bad callback"}`, http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"subscriptionId":"s1"}`)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/subscriptions/s1", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return httptest.NewServer(mux)
}

func TestO2ConformanceCommand(t *testing.T) {
	server := conformanceServer(t)
	defer server.Close()
	out := mustRun(t, "o2", "conformance", "--endpoint", server.URL, "--token", "token", "-o", "json")
	var report ocloud.ConformanceReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
	if report.Schema != ocloud.ConformanceSchema || report.Summary.Failed != 0 {
		t.Errorf("report = %+v", report)
	}

	out = mustRun(t, "o2", "conformance", "--endpoint", server.URL, "--token", "token", "--level", "full", "-o", "json")
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("full json: %v\n%s", err, out)
	}
	if report.Summary.Skipped != 2 {
		t.Errorf("full without mutate = %+v", report.Summary)
	}

	out = mustRun(t, "o2", "conformance", "--endpoint", server.URL, "--token", "token",
		"--level", "full", "--allow-mutate", "--callback-url", "https://example.com/callback", "-o", "json")
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("mutating json: %v\n%s", err, out)
	}
	if report.Summary.Failed != 0 || report.Summary.Passed != 8 {
		t.Errorf("mutating summary = %+v", report.Summary)
	}
}

func TestO2ConformanceValidation(t *testing.T) {
	server := conformanceServer(t)
	defer server.Close()
	if _, err := run(t, "o2", "conformance", "--endpoint", server.URL, "--token", "token", "--level", "bogus"); err == nil {
		t.Error("invalid level accepted")
	}
	if _, err := run(t, "o2", "conformance", "--endpoint", server.URL, "--token", "token", "--profile", "bogus"); err == nil {
		t.Error("invalid profile accepted")
	}
	out := mustRun(t, "o2", "conformance", "--endpoint", server.URL, "--token", "token", "--profile", "5.1", "-o", "json")
	var report ocloud.ConformanceReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	if report.Profile != "5.1" {
		t.Errorf("profile = %q", report.Profile)
	}
}

func TestO2ConformanceTextAndFailure(t *testing.T) {
	server := conformanceServer(t)
	defer server.Close()
	out := mustRun(t, "o2", "conformance", "--endpoint", server.URL, "--token", "token")
	if !strings.Contains(out, "api_versions") || !strings.Contains(out, "PASS") {
		t.Errorf("text = %s", out)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	defer bad.Close()
	out, err := run(t, "o2", "conformance", "--endpoint", bad.URL, "--token", "token")
	if err == nil || !strings.Contains(err.Error(), "conformance failed") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(out, "FAIL") {
		t.Errorf("output = %s", out)
	}
}

func TestO2ConformanceClientError(t *testing.T) {
	if _, err := run(t, "o2", "conformance", "--endpoint", "://bad", "--token", "token"); err == nil {
		t.Error("invalid endpoint accepted")
	}
}

func TestO2ConformanceOutputErrors(t *testing.T) {
	server := conformanceServer(t)
	defer server.Close()
	if err := runWithFailingOutput(t, "o2", "conformance", "--endpoint", server.URL, "--token", "token"); err == nil {
		t.Error("text output failure accepted")
	}
	if err := runWithFailingOutput(t, "o2", "conformance", "--endpoint", server.URL, "--token", "token", "-o", "json"); err == nil {
		t.Error("json output failure accepted")
	}
}
