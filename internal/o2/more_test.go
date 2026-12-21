package o2

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func moreServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, body string) { _, _ = w.Write([]byte(body)) }
	mux.HandleFunc("/O2ims_infrastructureCluster/v1/nodeClusterTypes", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"nodeClusterTypes":[{"nodeClusterTypeId":"type1","name":"OCP"}]}`)
	})
	mux.HandleFunc("/O2ims_infrastructureCluster/v1/nodeClusters", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"nodeClusters":[{"nodeClusterId":"cluster1","name":"spoke","nodeClusterTypeId":"type1"}]}`)
	})
	mux.HandleFunc("/O2ims_infrastructureCluster/v1/clusterResources", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"clusterResources":[{"clusterResourceId":"cr1"}]}`)
	})
	mux.HandleFunc("/O2ims_infrastructureProvisioning/v1/provisioningRequests", func(w http.ResponseWriter, _ *http.Request) {
		// The live nested shape.
		write(w, `[{"provisioningRequestData":{"provisioningRequestId":"pr1","name":"spoke","templateName":"sno","templateVersion":"v1"},"provisionedResourceSet":{"nodeClusterId":"nc-1","infrastructureResourceIds":["n1"]}}]`)
	})
	mux.HandleFunc("/O2ims_infrastructureProvisioning/v1/provisioningRequests/pr1", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"provisioningRequestId":"pr1","message":"done"}`)
	})
	mux.HandleFunc("/O2ims_infrastructureMonitoring/v1/alarms", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"alarms":[{"alarmEventRecordId":"a1","alarmAcknowledged":true}]}`)
	})
	mux.HandleFunc("/O2ims_infrastructureMonitoring/v2/alarms", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"alarms":[{"alarmEventRecordId":"v2-a1"}]}`)
	})
	mux.HandleFunc("/O2ims_infrastructureArtifacts/v1/managedInfrastructureTemplates", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"managedInfrastructureTemplates":[{"artifactResourceId":"t1","name":"sno"}]}`)
	})
	mux.HandleFunc("/O2ims_infrastructureArtifacts/v1/managedInfrastructureTemplates/t1/defaults", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"image":"img"}`)
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/subscriptions", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"subscriptions":[{"subscriptionId":"s1","callback":"https://x"}]}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestMoreGetters(t *testing.T) {
	ctx := context.Background()
	srv := moreServer(t)
	c, err := New(srv.URL, "t")
	if err != nil {
		t.Fatal(err)
	}
	if types, err := c.NodeClusterTypes(ctx); err != nil || types[0].NodeClusterTypeID != "type1" {
		t.Errorf("types = %v, %v", types, err)
	}
	if clusters, err := c.NodeClusters(ctx); err != nil || clusters[0].Name != "spoke" {
		t.Errorf("clusters = %v, %v", clusters, err)
	}
	if res, err := c.ClusterResources(ctx); err != nil || res[0].ClusterResourceID != "cr1" {
		t.Errorf("resources = %v, %v", res, err)
	}
	if prs, err := c.ProvisioningRequests(ctx); err != nil || prs[0].ProvisioningRequestID != "pr1" ||
		prs[0].TemplateName != "sno" || prs[0].NodeClusterID != "nc-1" || len(prs[0].ResourceIDs) != 1 {
		t.Errorf("prs = %v, %v", prs, err)
	}
	if pr, err := c.ProvisioningRequest(ctx, "pr1"); err != nil || pr.Message != "done" {
		t.Errorf("pr = %v, %v", pr, err)
	}
	if alarms, err := c.Alarms(ctx, "v1"); err != nil || !alarms[0].AlarmAcknowledged {
		t.Errorf("alarms v1 = %v, %v", alarms, err)
	}
	if alarms, err := c.Alarms(ctx, "v2"); err != nil || alarms[0].AlarmEventRecordID != "v2-a1" {
		t.Errorf("alarms v2 = %v, %v", alarms, err)
	}
	if templates, err := c.ManagedInfrastructureTemplates(ctx); err != nil || templates[0].ArtifactResourceID != "t1" {
		t.Errorf("templates = %v, %v", templates, err)
	}
	if defaults, err := c.TemplateDefaults(ctx, "t1"); err != nil || defaults["image"] != "img" {
		t.Errorf("defaults = %v, %v", defaults, err)
	}
	if _, err := c.TemplateDefaults(ctx, "absent"); err == nil {
		t.Error("absent defaults: expected an error")
	}
	if subs, err := c.Subscriptions(ctx); err != nil || subs[0].SubscriptionID != "s1" {
		t.Errorf("subs = %v, %v", subs, err)
	}
	if got := AlarmsPrefix(""); got != MonitoringRoot+"/v1" {
		t.Errorf("prefix = %q", got)
	}
}

func TestMoreErrors(t *testing.T) {
	ctx := context.Background()
	srv := moreServer(t)
	c, _ := New(srv.URL, "t")
	if _, err := c.ProvisioningRequest(ctx, "absent"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("absent = %v", err)
	}
	unreachable, _ := New("http://127.0.0.1:1", "")
	for _, call := range []func() error{
		func() error { _, err := unreachable.NodeClusters(ctx); return err },
		func() error { _, err := unreachable.ProvisioningRequests(ctx); return err },
		func() error { _, err := unreachable.Alarms(ctx, "v1"); return err },
		func() error { _, err := unreachable.Subscriptions(ctx); return err },
	} {
		if err := call(); err == nil {
			t.Error("unreachable: expected an error")
		}
	}
}

func TestSubscriptionWrites(t *testing.T) {
	ctx := context.Background()
	mux := http.NewServeMux()
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/subscriptions", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		_, _ = w.Write([]byte(`{"subscriptionId":"s-new","callback":"https://x"}`))
	})
	mux.HandleFunc("/O2ims_infrastructureInventory/v2/subscriptions/s-new", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c, _ := New(srv.URL, "t")

	created, err := c.CreateSubscription(ctx, Subscription{Callback: "https://x"})
	if err != nil || created.SubscriptionID != "s-new" {
		t.Fatalf("created = %v, %v", created, err)
	}
	if err := c.DeleteSubscription(ctx, "s-new"); err != nil {
		t.Errorf("delete = %v", err)
	}
	if err := c.DeleteSubscription(ctx, "absent"); err == nil {
		t.Error("absent delete: expected an error")
	}
}

func TestAlarmWrites(t *testing.T) {
	ctx := context.Background()
	mux := http.NewServeMux()
	mux.HandleFunc("/O2ims_infrastructureMonitoring/v1/alarms/a1", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch || r.Header.Get("Content-Type") != MergePatchMediaType {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/O2ims_infrastructureMonitoring/v1/alarmServiceConfiguration", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			_, _ = w.Write([]byte(`{"retentionPeriod":"1d","maxBacklog":10}`))
		case http.MethodPatch:
			if r.Header.Get("Content-Type") != MergePatchMediaType {
				w.WriteHeader(http.StatusUnsupportedMediaType)
				return
			}
			_, _ = w.Write([]byte(`{"retentionPeriod":"2d"}`))
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c, _ := New(srv.URL, "t")

	if err := c.AcknowledgeAlarm(ctx, "v1", "a1"); err != nil {
		t.Errorf("ack = %v", err)
	}
	if err := c.AcknowledgeAlarm(ctx, "v1", "absent"); err == nil {
		t.Error("absent ack: expected an error")
	}
	cfg, err := c.AlarmServiceConfiguration(ctx, "v1")
	if err != nil || cfg["retentionPeriod"] != "1d" {
		t.Errorf("config = %v, %v", cfg, err)
	}
	if err := c.PatchAlarmServiceConfiguration(ctx, "v1", map[string]any{"retentionPeriod": "2d"}); err != nil {
		t.Errorf("patch = %v", err)
	}
}

func TestAlarmEventRecordCompatibilityFields(t *testing.T) {
	v1 := []byte(`{
		"alarmEventRecordId": "a1",
		"alarmDefinitionID": "def-v1",
		"probableCauseID": "cause-v1",
		"perceivedSeverity": "CRITICAL",
		"alarmChangedTime": "2026-01-02T03:04:05Z",
		"extensions": {"message": "v1 alarm"}
	}`)
	var a1 AlarmEventRecord
	if err := json.Unmarshal(v1, &a1); err != nil {
		t.Fatal(err)
	}
	if a1.AlarmDefinitionID != "def-v1" || a1.ProbableCauseID != "cause-v1" ||
		a1.PerceivedSeverity != "CRITICAL" || a1.AlarmChangedTime != "2026-01-02T03:04:05Z" ||
		a1.Extensions["message"] != "v1 alarm" {
		t.Errorf("v1 = %+v", a1)
	}

	v2 := []byte(`{
		"alarmEventRecordId": "a2",
		"alarmDefinitionId": "def-v2",
		"probableCauseId": "cause-v2",
		"objectId": "resource-v2",
		"perceivedSeverity": "MAJOR",
		"alarmChangedTime": "2026-01-02T03:04:05Z"
	}`)
	var a2 AlarmEventRecord
	if err := json.Unmarshal(v2, &a2); err != nil {
		t.Fatal(err)
	}
	if a2.AlarmDefinitionID != "def-v2" || a2.ProbableCauseID != "cause-v2" || a2.ResourceID != "resource-v2" {
		t.Errorf("v2 = %+v", a2)
	}
}
