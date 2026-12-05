package ocloud

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sebrandon1/ocloud-cli/internal/o2"
)

func o2VerifyServer(t *testing.T, clusters string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, body string) { _, _ = w.Write([]byte(body)) }
	mux.HandleFunc("/O2ims_infrastructureCluster/v1/nodeClusters", func(w http.ResponseWriter, _ *http.Request) {
		write(w, clusters)
	})
	mux.HandleFunc("/O2ims_infrastructureCluster/v1/clusterResources", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"clusterResources":[{"clusterResourceId":"cr1"},{"clusterResourceId":"cr2"}]}`)
	})
	mux.HandleFunc("/O2ims_infrastructureMonitoring/v1/alarms", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"alarms":[]}`)
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/subscriptions", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"subscriptions":[{"subscriptionId":"s1"}]}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestVerifyO2(t *testing.T) {
	ctx := context.Background()
	srv := o2VerifyServer(t, `{"nodeClusters":[{"nodeClusterId":"id-1","name":"spoke"}]}`)
	client, err := o2.New(srv.URL, "t")
	if err != nil {
		t.Fatal(err)
	}
	checks := VerifyO2(ctx, client, "spoke", "v1")
	if AnyFailed(checks) || len(checks) != 4 {
		t.Fatalf("checks = %+v", checks)
	}
	if !strings.Contains(checks[1].Detail, "2 resources") || !strings.Contains(checks[2].Detail, "0 active alarms") {
		t.Errorf("checks = %+v", checks)
	}

	// The cluster is missing from the O2 API.
	empty, _ := o2.New(o2VerifyServer(t, `{"nodeClusters":[]}`).URL, "t")
	checks = VerifyO2(ctx, empty, "spoke", "v1")
	if checks[0].Status != CheckFail || !strings.Contains(checks[0].Detail, "none is \"spoke\"") {
		t.Errorf("missing = %+v", checks[0])
	}

	// Everything failing is a mix of FAIL and WARN, never a panic.
	srvErr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srvErr.Close()
	broken, _ := o2.New(srvErr.URL, "t")
	checks = VerifyO2(ctx, broken, "spoke", "v2")
	if checks[0].Status != CheckFail || checks[1].Status != CheckWarn || checks[2].Status != CheckWarn || checks[3].Status != CheckWarn {
		t.Errorf("broken = %+v", checks)
	}
}
