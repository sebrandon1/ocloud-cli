package ocloud

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func route(name, host string) runtime.Object {
	return kubetest.Obj("route.openshift.io/v1", "Route", observabilityNamespace, name, map[string]any{
		"spec": map[string]any{"host": host},
	})
}

func TestMetricsEndpoint(t *testing.T) {
	o := route("rbac-query-proxy", "proxy.example.com")
	ep, err := MetricsEndpoint(context.Background(), kubetest.Clients(nil, o))
	if err != nil || ep != "https://proxy.example.com" {
		t.Errorf("endpoint = %q, %v", ep, err)
	}
	if _, err := MetricsEndpoint(context.Background(), kubetest.Clients(nil)); err == nil || !strings.Contains(err.Error(), "Observability enabled") {
		t.Errorf("missing: %v", err)
	}
	empty := route("rbac-query-proxy", "")
	if _, err := MetricsEndpoint(context.Background(), kubetest.Clients(nil, empty)); err == nil || !strings.Contains(err.Error(), "no host") {
		t.Errorf("no host: %v", err)
	}
}

func TestThanosQuery(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.URL.Query().Get("query") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Query().Get("query") {
		case "empty":
			_, _ = w.Write([]byte(`{"status":"success","data":{"result":[]}}`))
		case "short":
			_, _ = w.Write([]byte(`{"status":"success","data":{"result":[{"value":[1]}]}}`))
		case "bad":
			_, _ = w.Write([]byte(`{"status":"error"}`))
		case "nan":
			_, _ = w.Write([]byte(`{"status":"success","data":{"result":[{"value":[1,"nope"]}]}}`))
		case "notjson":
			_, _ = w.Write([]byte(`{`))
		case "500":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			_, _ = w.Write([]byte(`{"status":"success","data":{"result":[{"value":[1,"3"]}]}}`))
		}
	}))
	defer srv.Close()
	thanos := &Thanos{Endpoint: srv.URL, Token: "tok"}
	for query, want := range map[string]float64{"up": 3, "empty": 0, "short": 0} {
		if v, err := thanos.Query(ctx, query); err != nil || v != want {
			t.Errorf("%s = %v, %v", query, v, err)
		}
	}
	for _, query := range []string{"bad", "nan", "notjson", "500"} {
		if _, err := thanos.Query(ctx, query); err == nil {
			t.Errorf("%s: expected an error", query)
		}
	}
	if _, err := (&Thanos{Endpoint: "http://127.0.0.1:1", Token: "t"}).Query(ctx, "up"); err == nil {
		t.Error("unreachable: expected an error")
	}
	if _, err := (&Thanos{Endpoint: "http://[", Token: "t"}).Query(ctx, "up"); err == nil {
		t.Error("bad url: expected an error")
	}
}

func TestVerifyMetrics(t *testing.T) {
	ctx := context.Background()
	endpoint := route("rbac-query-proxy", "proxy.example.com")
	c := kubetest.Clients(nil, endpoint)
	answers := map[string]string{
		`count(up{cluster="spoke"})`:          `{"status":"success","data":{"result":[{"value":[1,"2"]}]}}`,
		`count(baremetal_*{cluster="spoke"})`: `{"status":"success","data":{"result":[{"value":[1,"0"]}]}}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, ok := answers[r.URL.Query().Get("query")]; ok {
			_, _ = w.Write([]byte(body))
			return
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"result":[{"value":[1,"0"]}]}}`))
	}))
	defer srv.Close()

	thanos := &Thanos{Endpoint: srv.URL, Token: "t"}
	if got := statuses(VerifyMetrics(ctx, c, "spoke", true, thanos)); got != "cluster series=OK,hardware sensors=WARN" {
		t.Errorf("checks = %s", got)
	}

	// No series at all is a FAIL with the allowlist hint.
	answers[`count(up{cluster="spoke"})`] = `{"status":"success","data":{"result":[{"value":[1,"0"]}]}}`
	if got := statuses(VerifyMetrics(ctx, c, "spoke", false, &Thanos{Endpoint: srv.URL, Token: "t"})); got != "cluster series=FAIL" {
		t.Errorf("checks = %s", got)
	}
	answers[`count(up{cluster="spoke"})`] = `{"status":"success","data":{"result":[{"value":[1,"2"]}]}}`

	// Without an endpoint the route is discovered, which the test cannot
	// reach over TLS; a failing query is a FAIL.
	thanos = &Thanos{Endpoint: "http://127.0.0.1:1", Token: "t"}
	if got := statuses(VerifyMetrics(ctx, c, "spoke", false, thanos)); got != "cluster series=FAIL" {
		t.Errorf("checks = %s", got)
	}

	// The endpoint cannot be found.
	if got := statuses(VerifyMetrics(ctx, kubetest.Clients(nil), "spoke", false, &Thanos{Token: "t"})); got != "observability=FAIL" {
		t.Errorf("checks = %s", got)
	}

	// Zero baremetal series with a query error.
	answers[`count(baremetal_*{cluster="spoke"})`] = `{"status":"error"}`
	if got := statuses(VerifyMetrics(ctx, c, "spoke", true, &Thanos{Endpoint: srv.URL, Token: "t"})); got != "cluster series=OK,hardware sensors=FAIL" {
		t.Errorf("checks = %s", got)
	}
	answers[`count(baremetal_*{cluster="spoke"})`] = `{"status":"success","data":{"result":[{"value":[1,"4"]}]}}`
	if got := statuses(VerifyMetrics(ctx, c, "spoke", true, &Thanos{Endpoint: srv.URL, Token: "t"})); got != "cluster series=OK,hardware sensors=OK" {
		t.Errorf("checks = %s", got)
	}
}

func TestThanosCustomClient(t *testing.T) {
	// A caller-supplied client is used as is.
	thanos := &Thanos{Endpoint: "http://127.0.0.1:1", Token: "t", HTTP: http.DefaultClient}
	if _, err := thanos.Query(context.Background(), "up"); err == nil {
		t.Error("expected an error")
	}
}

func TestThanosBadURL(t *testing.T) {
	if _, err := (&Thanos{Endpoint: "http://[", Token: "t"}).Query(context.Background(), "up"); err == nil {
		t.Error("bad url: expected an error")
	}
}
