package ocloud

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sebrandon1/ocloud-cli/internal/o2"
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
			w.Header().Set("Version", "1.0")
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
			_, _ = io.WriteString(w, `{"subscriptions":[{"subscriptionId":"s1","consumerSubscriptionId":"https://example.com/callback"}]}`)
		case http.MethodPost:
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), "://invalid") {
				http.Error(w, `{"title":"bad callback"}`, http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"subscriptionId":"s1","consumerSubscriptionId":"https://example.com/callback"}`)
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

func TestRunConformanceCore(t *testing.T) {
	server := conformanceServer(t)
	defer server.Close()
	client, err := o2.New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	report := RunConformance(context.Background(), client, ConformanceOptions{Level: ConformanceCore})
	if report.Schema != ConformanceSchema || report.Summary.Failed != 0 {
		t.Fatalf("report = %+v", report)
	}
	if report.Summary.Passed != 6 {
		t.Errorf("summary = %+v", report.Summary)
	}
	if report.ExitCode() != 0 {
		t.Errorf("exit = %d", report.ExitCode())
	}
}

func TestRunConformanceFull(t *testing.T) {
	server := conformanceServer(t)
	defer server.Close()
	client, err := o2.New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	skipped := RunConformance(context.Background(), client, ConformanceOptions{Level: ConformanceFull})
	if skipped.Summary.Skipped != 2 || skipped.Summary.Failed != 0 {
		t.Errorf("skipped = %+v", skipped.Summary)
	}
	report := RunConformance(context.Background(), client, ConformanceOptions{
		Level: ConformanceFull, Mutate: true, CallbackURL: "https://example.com/callback",
	})
	if report.Summary.Failed != 0 || report.Summary.Passed != 8 {
		t.Errorf("report = %+v", report.Summary)
	}
}

func TestRunConformanceFailures(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	defer server.Close()
	client, err := o2.New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	report := RunConformance(context.Background(), client, ConformanceOptions{})
	if report.ExitCode() != ConformanceExitFailed || report.Summary.Failed == 0 {
		t.Errorf("report = %+v", report.Summary)
	}
}
