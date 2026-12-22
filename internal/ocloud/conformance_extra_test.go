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

func checkResult(t *testing.T, report *ConformanceReport, id string) ConformanceCheckResult {
	t.Helper()
	for _, check := range report.Checks {
		if check.ID == id {
			return check
		}
	}
	t.Fatalf("check %s not found in %+v", id, report.Checks)
	return ConformanceCheckResult{}
}

func TestConformanceAPIVersionBranches(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		want   string
	}{
		{"unauthorized", http.StatusUnauthorized, ConformanceSkip},
		{"missing", http.StatusNotFound, ConformanceFail},
		{"server error", http.StatusInternalServerError, ConformanceFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
			}))
			defer server.Close()
			client, err := o2.New(server.URL, "token")
			if err != nil {
				t.Fatal(err)
			}
			report := RunConformance(context.Background(), client, ConformanceOptions{})
			if got := checkResult(t, report, "api_versions").Result; got != tc.want {
				t.Errorf("result = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestConformanceInventoryListGet(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/resourcePools", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"resourcePools":[{"resourcePoolId":"p1"}]}`)
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/resourcePools/p1/resources", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"resources":[]}`)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client, err := o2.New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	report := RunConformance(context.Background(), client, ConformanceOptions{})
	if got := checkResult(t, report, "inventory_list_get").Result; got != ConformancePass {
		t.Errorf("result = %s", got)
	}
}

func TestConformanceCheckFailures(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/locations", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
	})
	mux.HandleFunc("/O2ims_infrastructureMonitoring/v1/alarms", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	})
	mux.HandleFunc("/O2ims_infrastructureMonitoring/v2/alarms", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client, err := o2.New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	report := RunConformance(context.Background(), client, ConformanceOptions{})
	if got := checkResult(t, report, "filtering_field_selection").Result; got != ConformanceFail {
		t.Errorf("filtering = %s", got)
	}
	if got := checkResult(t, report, "alarm_versions").Result; got != ConformanceFail {
		t.Errorf("alarms = %s", got)
	}
}

func TestConformanceMethodAndProblemBranches(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/locations", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/locations/does-not-exist", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "not a problem")
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client, err := o2.New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	report := RunConformance(context.Background(), client, ConformanceOptions{})
	if got := checkResult(t, report, "method_not_allowed").Result; got != ConformanceSkip {
		t.Errorf("method = %s", got)
	}
	if got := checkResult(t, report, "problem_details").Result; got != ConformanceFail {
		t.Errorf("problem = %s", got)
	}
}

func TestConformanceSubscriptionErrors(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/subscriptions", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), "://invalid") {
				http.Error(w, "bad", http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, `{"subscriptionId":""}`)
		case http.MethodGet:
			_, _ = io.WriteString(w, `{"subscriptions":[]}`)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client, err := o2.New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	report := RunConformance(context.Background(), client, ConformanceOptions{
		Level: ConformanceFull, Mutate: true, CallbackURL: "https://example.com/callback",
	})
	if got := checkResult(t, report, "subscription_lifecycle").Result; got != ConformanceFail {
		t.Errorf("lifecycle = %s", got)
	}
	if got := checkResult(t, report, "subscription_callback_validation").Result; got != ConformancePass {
		t.Errorf("callback = %s", got)
	}
}

func TestConformanceTransportErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	client, err := o2.New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	server.Close()
	report := RunConformance(context.Background(), client, ConformanceOptions{})
	if report.Summary.Failed == 0 {
		t.Errorf("report = %+v", report.Summary)
	}
}

func TestConformanceInventoryResourcesError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/resourcePools", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"resourcePools":[{"resourcePoolId":"p1"}]}`)
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/resourcePools/p1/resources", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client, err := o2.New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	report := RunConformance(context.Background(), client, ConformanceOptions{})
	if got := checkResult(t, report, "inventory_list_get").Result; got != ConformanceFail {
		t.Errorf("result = %s", got)
	}
}

func TestConformanceProblemMissingFields(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/locations/does-not-exist", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{}`)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client, err := o2.New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	report := RunConformance(context.Background(), client, ConformanceOptions{})
	if got := checkResult(t, report, "problem_details").Result; got != ConformanceFail {
		t.Errorf("result = %s", got)
	}
}

func TestConformanceCallbacksRequired(t *testing.T) {
	server := conformanceServer(t)
	defer server.Close()
	client, err := o2.New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	report := RunConformance(context.Background(), client, ConformanceOptions{Level: ConformanceFull, Mutate: true})
	if report.Summary.Skipped != 2 {
		t.Errorf("summary = %+v", report.Summary)
	}
}

func TestConformanceAlarmOneVersionUnavailable(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/O2ims_infrastructureMonitoring/v1/alarms", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	})
	mux.HandleFunc("/O2ims_infrastructureMonitoring/v2/alarms", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"alarms":[]}`)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client, err := o2.New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	report := RunConformance(context.Background(), client, ConformanceOptions{})
	if got := checkResult(t, report, "alarm_versions").Result; got != ConformancePass {
		t.Errorf("alarm_versions = %s", got)
	}
}

func TestConformanceMethodUnexpectedStatus(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/locations", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client, err := o2.New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	report := RunConformance(context.Background(), client, ConformanceOptions{})
	if got := checkResult(t, report, "method_not_allowed").Result; got != ConformanceFail {
		t.Errorf("method_not_allowed = %s", got)
	}
}

func TestConformanceProblemVariants(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"status only", `{"status":404}`, ConformancePass},
		{"invalid json", `{`, ConformanceFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("/O2ims_infrastructureInventory/v2/locations/does-not-exist", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, tc.body)
			})
			server := httptest.NewServer(mux)
			defer server.Close()
			client, err := o2.New(server.URL, "token")
			if err != nil {
				t.Fatal(err)
			}
			report := RunConformance(context.Background(), client, ConformanceOptions{})
			if got := checkResult(t, report, "problem_details").Result; got != tc.want {
				t.Errorf("problem_details = %s, want %s", got, tc.want)
			}
		})
	}
}
