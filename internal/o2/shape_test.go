package o2

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The payloads below are written from the OpenAPI schemas under api/o2/spec
// (hack/o2-sync.sh refreshes them from oran-o2ims), not from what the types
// here happen to accept. That is the point: a property name that has drifted
// from the spec decodes into an empty field, and these tests fail. The types
// are hand-written rather than generated, so this is the guard against the
// bugs that produced #46.
//
// The tests assert the fields the commands read; they do not try to model
// every property in the schemas.
func specServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, body string) { _, _ = w.Write([]byte(body)) }

	// Inventory v2 (resources.yaml).
	mux.HandleFunc(InventoryPrefix+"/deploymentManagers", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `[{"deploymentManagerId":"dm-1","name":"hub","description":"the hub","serviceUri":"https://o2ims.example.com"}]`)
	})
	mux.HandleFunc(InventoryPrefix+"/oCloudSites", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `[{"oCloudSiteId":"site-1","globalLocationId":"loc-1","name":"site"}]`)
	})
	mux.HandleFunc(InventoryPrefix+"/resourcePools", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `[{"resourcePoolId":"pool-1","name":"pool","oCloudSiteId":"site-1","description":"a pool"}]`)
	})
	mux.HandleFunc(InventoryPrefix+"/resourcePools/pool-1/resources", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `[{"resourceId":"r-1","resourcePoolId":"pool-1","resourceTypeId":"rt-1","description":"a host"}]`)
	})
	mux.HandleFunc(InventoryPrefix+"/resourceTypes", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `[{"resourceTypeId":"rt-1","name":"server","alarmDictionaryId":"ad-1"}]`)
	})
	mux.HandleFunc(InventoryPrefix+"/locations", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `[{"globalLocationId":"loc-1","name":"location"}]`)
	})

	// Cluster v1 (cluster.yaml).
	mux.HandleFunc(ClusterPrefix+"/nodeClusterTypes", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `[{"nodeClusterTypeId":"nct-1","name":"sno"}]`)
	})
	mux.HandleFunc(ClusterPrefix+"/nodeClusters", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `[{"nodeClusterId":"nc-1","name":"spoke","nodeClusterTypeId":"nct-1","clusterResourceIds":["cr-1"],"clusterResourceGroups":["group-1"]}]`)
	})
	mux.HandleFunc(ClusterPrefix+"/clusterResources", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `[{"clusterResourceId":"cr-1","clusterResourceTypeId":"crt-1","resourceId":"r-1","description":"a cluster"}]`)
	})

	// Provisioning v1 (provisioning.yaml): the request is nested.
	mux.HandleFunc(ProvisioningPrefix+"/provisioningRequests", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `[`+specProvisioningRequest+`]`)
	})
	mux.HandleFunc(ProvisioningPrefix+"/provisioningRequests/pr-1", func(w http.ResponseWriter, _ *http.Request) {
		write(w, specProvisioningRequest)
	})

	// Monitoring: v1 names the subject resourceID, v2 objectId (alarms.yaml).
	mux.HandleFunc(AlarmsPrefix("v1")+"/alarms", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `[{"alarmEventRecordId":"a-1","alarmDefinitionID":"ad-1","probableCauseID":"pc-1",`+
			`"alarmRaisedTime":"2026-12-01T00:00:00Z","alarmChangedTime":"2026-12-01T00:01:00Z",`+
			`"alarmAcknowledged":true,"alarmAcknowledgedTime":"2026-12-01T00:02:00Z",`+
			`"resourceTypeID":"rt-1","resourceID":"r-1","perceivedSeverity":"critical"}]`)
	})
	mux.HandleFunc(AlarmsPrefix("v2")+"/alarms", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `[{"alarmEventRecordId":"a-2","alarmDefinitionId":"ad-1","probableCauseId":"pc-1",`+
			`"objectTypeId":"rt-1","objectId":"r-2","objectClass":"resource",`+
			`"alarmRaisedTime":"2026-12-02T00:00:00Z","alarmAcknowledgeTime":"2026-12-02T00:02:00Z",`+
			`"alarmAcknowledged":true,"perceivedSeverity":"major"}]`)
	})

	// Artifacts v1 (artifacts.yaml).
	mux.HandleFunc(ArtifactsPrefix+"/managedInfrastructureTemplates", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `[{"artifactResourceId":"sno.v1","name":"sno","version":"v1","description":"an SNO template",`+
			`"extensions":{"status":"validated"}}]`)
	})
	mux.HandleFunc(ArtifactsPrefix+"/managedInfrastructureTemplates/sno.v1/defaults", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"clusterInstanceDefaults":{"baseDomain":"example.com"},"policyTemplateDefaults":{}}`)
	})

	mux.HandleFunc(InventoryPrefix+"/subscriptions", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `[{"subscriptionId":"sub-1","consumerSubscriptionId":"c-1","callback":"https://cb.example.com"}]`)
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// specProvisioningRequest is request one as ProvisioningRequestInfo defines
// it: the request's fields under provisioningRequestData, its resources under
// provisionedResourceSet.
const specProvisioningRequest = `{
	"provisioningRequestReference":"pr-1",
	"provisioningRequestData":{
		"provisioningRequestId":"pr-1",
		"name":"spoke",
		"description":"an SNO",
		"templateName":"sno",
		"templateVersion":"v1",
		"templateParameters":{"clusterName":"spoke"}
	},
	"provisionedResourceSet":{"nodeClusterId":"nc-1","infrastructureResourceIds":["r-1"]},
	"status":{"updateTime":"2026-12-01T00:00:00Z","message":"fulfilled","provisioningPhase":"fulfilled"}
}`

func TestSpecShapedInventory(t *testing.T) {
	ctx := context.Background()
	c, err := New(specServer(t).URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if v, err := c.DeploymentManagers(ctx); err != nil || v[0].DeploymentManagerID != "dm-1" || v[0].ServiceURI == "" {
		t.Errorf("deploymentManagers = %v, %v", v, err)
	}
	if v, err := c.OCloudSites(ctx); err != nil || v[0].OCloudSiteID != "site-1" || v[0].GlobalLocationID != "loc-1" {
		t.Errorf("oCloudSites = %v, %v", v, err)
	}
	if v, err := c.ResourcePools(ctx); err != nil || v[0].ResourcePoolID != "pool-1" || v[0].OCloudSiteID != "site-1" {
		t.Errorf("resourcePools = %v, %v", v, err)
	}
	if v, err := c.Resources(ctx, "pool-1"); err != nil || v[0].ResourceID != "r-1" || v[0].ResourceTypeID != "rt-1" {
		t.Errorf("resources = %v, %v", v, err)
	}
	if v, err := c.ResourceTypes(ctx); err != nil || v[0].ResourceTypeID != "rt-1" || v[0].AlarmDictionaryID != "ad-1" {
		t.Errorf("resourceTypes = %v, %v", v, err)
	}
	if v, err := c.Locations(ctx); err != nil || v[0].GlobalLocationID != "loc-1" {
		t.Errorf("locations = %v, %v", v, err)
	}
}

func TestSpecShapedCluster(t *testing.T) {
	ctx := context.Background()
	c, err := New(specServer(t).URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if v, err := c.NodeClusterTypes(ctx); err != nil || v[0].NodeClusterTypeID != "nct-1" || v[0].Name != "sno" {
		t.Errorf("nodeClusterTypes = %v, %v", v, err)
	}
	if v, err := c.NodeClusters(ctx); err != nil || v[0].NodeClusterID != "nc-1" ||
		v[0].NodeClusterTypeID != "nct-1" || len(v[0].ClusterResourceIDs) != 1 ||
		len(v[0].ClusterResourceGroups) != 1 {
		t.Errorf("nodeClusters = %v, %v", v, err)
	}
	if v, err := c.ClusterResources(ctx); err != nil || v[0].ClusterResourceID != "cr-1" || v[0].ClusterResourceTypeID != "crt-1" {
		t.Errorf("clusterResources = %v, %v", v, err)
	}
}

func TestSpecShapedProvisioning(t *testing.T) {
	ctx := context.Background()
	c, err := New(specServer(t).URL, "")
	if err != nil {
		t.Fatal(err)
	}
	list, err := c.ProvisioningRequests(ctx)
	if err != nil {
		t.Fatal(err)
	}
	assertProvisioningRequest(t, "list", &list[0])
	one, err := c.ProvisioningRequest(ctx, "pr-1")
	if err != nil {
		t.Fatal(err)
	}
	assertProvisioningRequest(t, "get", one)
}

func assertProvisioningRequest(t *testing.T, what string, pr *ProvisioningRequest) {
	t.Helper()
	if pr.ProvisioningRequestID != "pr-1" || pr.Name != "spoke" ||
		pr.TemplateName != "sno" || pr.TemplateVersion != "v1" ||
		pr.TemplateParameters["clusterName"] != "spoke" {
		t.Errorf("%s: request = %+v", what, pr)
	}
	if pr.NodeClusterID != "nc-1" || len(pr.ResourceIDs) != 1 || pr.ResourceIDs[0] != "r-1" {
		t.Errorf("%s: resources = %+v", what, pr)
	}
	if pr.Message != "fulfilled" || pr.UpdateTime == "" {
		t.Errorf("%s: status = %+v", what, pr)
	}
}

func TestSpecShapedAlarms(t *testing.T) {
	ctx := context.Background()
	c, err := New(specServer(t).URL, "")
	if err != nil {
		t.Fatal(err)
	}
	v1, err := c.Alarms(ctx, "v1")
	if err != nil {
		t.Fatal(err)
	}
	if v1[0].AlarmEventRecordID != "a-1" || v1[0].ResourceID != "r-1" || v1[0].ResourceTypeID != "rt-1" ||
		v1[0].ProbableCauseID != "pc-1" || !v1[0].AlarmAcknowledged ||
		v1[0].AlarmRaisedTime == "" || v1[0].AlarmAcknowledgedTime == "" {
		t.Errorf("v1 alarm = %+v", v1[0])
	}
	// v2 (5.x) names the alarm's object objectId/objectTypeId and spells
	// acknowledgment with -Time instead of -edTime.
	v2, err := c.Alarms(ctx, "v2")
	if err != nil {
		t.Fatal(err)
	}
	if v2[0].AlarmEventRecordID != "a-2" || v2[0].ResourceID != "r-2" || v2[0].ResourceTypeID != "rt-1" ||
		v2[0].ProbableCauseID != "pc-1" || !v2[0].AlarmAcknowledged ||
		v2[0].AlarmRaisedTime == "" || v2[0].AlarmAcknowledgedTime == "" {
		t.Errorf("v2 alarm = %+v", v2[0])
	}
}

// TestSpecDecodersRejectBadJSON covers the custom decoders' error paths.
// encoding/json never calls UnmarshalJSON for invalid JSON, so the methods
// are called directly.
func TestSpecDecodersRejectBadJSON(t *testing.T) {
	var a AlarmEventRecord
	if err := a.UnmarshalJSON([]byte(`[`)); err == nil {
		t.Error("alarm: invalid JSON: expected an error")
	}
	var p ProvisioningRequest
	if err := p.UnmarshalJSON([]byte(`[`)); err == nil {
		t.Error("provisioning: invalid JSON: expected an error")
	}
	// Valid JSON that decodes flat but not into the nested shapes.
	if err := p.UnmarshalJSON([]byte(`{"provisioningRequestData":5}`)); err == nil {
		t.Error("provisioning: wrong nested shape: expected an error")
	}
}

func TestSpecShapedArtifacts(t *testing.T) {
	ctx := context.Background()
	c, err := New(specServer(t).URL, "")
	if err != nil {
		t.Fatal(err)
	}
	v, err := c.ManagedInfrastructureTemplates(ctx)
	if err != nil || v[0].ArtifactResourceID != "sno.v1" || v[0].Name != "sno" || v[0].ID() != "sno.v1" {
		t.Errorf("templates = %v, %v", v, err)
	}
	defaults, err := c.TemplateDefaults(ctx, "sno.v1")
	if err != nil || defaults["clusterInstanceDefaults"] == nil {
		t.Errorf("defaults = %v, %v", defaults, err)
	}
	subs, err := c.Subscriptions(ctx)
	if err != nil || subs[0].SubscriptionID != "sub-1" || subs[0].Callback != "https://cb.example.com" {
		t.Errorf("subscriptions = %v, %v", subs, err)
	}
}
