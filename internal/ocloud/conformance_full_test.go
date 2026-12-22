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

func fullConformanceServer(t *testing.T, mode string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/subscriptions", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			body, _ := io.ReadAll(r.Body)
			if strings.Contains(string(body), "://invalid") {
				if mode == "callback-accepted" || mode == "callback-accepted-empty" {
					w.WriteHeader(http.StatusCreated)
					id := "bad"
					if mode == "callback-accepted-empty" {
						id = ""
					}
					_, _ = io.WriteString(w, `{"subscriptionId":"`+id+`"}`)
					return
				}
				http.Error(w, "bad", http.StatusBadRequest)
				return
			}
			switch mode {
			case "create-error":
				http.Error(w, "no", http.StatusInternalServerError)
			case "empty-id":
				_, _ = io.WriteString(w, `{"subscriptionId":""}`)
			default:
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, `{"subscriptionId":"s1"}`)
			}
		case http.MethodGet:
			switch mode {
			case "list-error":
				http.Error(w, "no", http.StatusInternalServerError)
			case "not-listed":
				_, _ = io.WriteString(w, `{"subscriptions":[]}`)
			default:
				_, _ = io.WriteString(w, `{"subscriptions":[{"subscriptionId":"s1"}]}`)
			}
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/subscriptions/s1", func(w http.ResponseWriter, _ *http.Request) {
		if mode == "delete-error" {
			http.Error(w, "no", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/subscriptions/bad", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	return httptest.NewServer(mux)
}

func TestConformanceSubscriptionLifecycleErrors(t *testing.T) {
	for _, mode := range []string{"create-error", "empty-id", "list-error", "not-listed", "delete-error"} {
		t.Run(mode, func(t *testing.T) {
			server := fullConformanceServer(t, mode)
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
		})
	}
}

func TestConformanceCallbackAccepted(t *testing.T) {
	server := fullConformanceServer(t, "callback-accepted")
	defer server.Close()
	client, err := o2.New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	report := RunConformance(context.Background(), client, ConformanceOptions{
		Level: ConformanceFull, Mutate: true, CallbackURL: "https://example.com/callback",
	})
	if got := checkResult(t, report, "subscription_callback_validation").Result; got != ConformanceFail {
		t.Errorf("callback = %s", got)
	}
}

func TestConformanceCallbackAcceptedEmptyID(t *testing.T) {
	server := fullConformanceServer(t, "callback-accepted-empty")
	defer server.Close()
	client, err := o2.New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	report := RunConformance(context.Background(), client, ConformanceOptions{
		Level: ConformanceFull, Mutate: true, CallbackURL: "https://example.com/callback",
	})
	if got := checkResult(t, report, "subscription_callback_validation").Result; got != ConformanceFail {
		t.Errorf("callback = %s", got)
	}
}
