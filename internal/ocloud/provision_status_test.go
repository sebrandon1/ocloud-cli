package ocloud

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func conds(pairs ...string) map[string]any {
	var out []any
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, map[string]any{"type": pairs[i], "status": pairs[i+1], "reason": "Completed", "message": pairs[i] + " msg"})
	}
	return map[string]any{"conditions": out}
}

// provisionedHub is a hub where request prUUID built cluster "example".
func provisionedHub() []runtime.Object {
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	status, _ := pr.Object["status"].(map[string]any)
	status["conditions"] = conds("ProvisioningRequestValidated", "True", "ClusterProvisioned", "True")["conditions"]
	status["extensions"] = map[string]any{
		"allocatedNodeHostMap": map[string]any{"node-a": "a.example.com", "node-gone": "gone.example.com"},
		"clusterDetails":       map[string]any{"ztpStatus": "ZTP Done"},
		"infrastructureResourceStatuses": []any{
			map[string]any{"resourceId": "node-a", "resourceProvisioningPhase": "PROVISIONED"},
			"garbage",
		},
	}
	_ = unstructured.SetNestedField(pr.Object, "nc-1", "status", "provisioningStatus", "provisionedResources", "oCloudNodeClusterId")
	status["conditions"] = append(status["conditions"].([]any), "garbage")

	return []runtime.Object{
		pr,
		kubetest.Obj("clcm.openshift.io/v1alpha1", "NodeAllocationRequest", "oran-o2ims", prUUID, map[string]any{"status": conds("Provisioned", "True")}),
		kubetest.Obj("clcm.openshift.io/v1alpha1", "NodeAllocationRequest", "oran-o2ims", otherUUID, nil),
		kubetest.Obj("clcm.openshift.io/v1alpha1", "AllocatedNode", "oran-o2ims", "node-a", map[string]any{
			"spec":   map[string]any{"nodeAllocationRequest": prUUID, "groupName": "controller", "hwMgrNodeNs": "pool", "hwMgrNodeId": "host-a"},
			"status": conds("Provisioned", "True"),
		}),
		kubetest.Obj("clcm.openshift.io/v1alpha1", "AllocatedNode", "oran-o2ims", "node-other", map[string]any{
			"spec": map[string]any{"nodeAllocationRequest": otherUUID},
		}),
		kubetest.Obj("siteconfig.open-cluster-management.io/v1alpha1", "ClusterInstance", "example", "example", map[string]any{"status": conds("Provisioned", "True")}),
		kubetest.Obj("extensions.hive.openshift.io/v1beta1", "AgentClusterInstall", "example", "example", map[string]any{
			"status": map[string]any{
				"debugInfo": map[string]any{"state": "adding-hosts", "stateInfo": "Cluster is installed"},
				"progress":  map[string]any{"totalPercentage": int64(100)},
			},
		}),
		agent("agent-1", map[string]any{"hostname": "a.example.com"}, nil),
		agent("agent-2", nil, map[string]any{"inventory": map[string]any{"hostname": "b.example.com"}, "debugInfo": map[string]any{"state": "installing"}}),
		kubetest.Obj("agent-install.openshift.io/v1beta1", "Agent", "pool", "agent-other", nil),
		managedCluster("True"),
	}
}

func agent(name string, spec, status map[string]any) *unstructured.Unstructured {
	a := kubetest.Obj("agent-install.openshift.io/v1beta1", "Agent", "pool", name, map[string]any{"spec": spec, "status": status})
	a.SetLabels(map[string]string{labelAgentClusterNamespace: "example"})
	return a
}

func managedCluster(available string) *unstructured.Unstructured {
	mc := kubetest.Obj("cluster.open-cluster-management.io/v1", "ManagedCluster", "", "example", map[string]any{
		"status": conds(conditionMCAvailable, available),
	})
	mc.SetLabels(map[string]string{p422.TemplateIDLabel: "tmpl-1"})
	return mc
}

func TestGetProvisionStatus(t *testing.T) {
	c := kubetest.Clients(nil, provisionedHub()...)
	s, err := GetProvisionStatus(context.Background(), c.Dyn, prUUID, p422)
	if err != nil {
		t.Fatal(err)
	}
	if s.Phase != PhaseFulfilled || s.ZTPStatus != "ZTP Done" || s.NodeClusterID != "nc-1" || len(s.Conditions) != 2 {
		t.Errorf("summary = %+v", s)
	}
	wantNodes := []NodeStatus{
		{Name: "node-a", Group: "controller", BMH: "pool/host-a", Hostname: "a.example.com", Phase: "PROVISIONED", Provisioned: "True", Message: "Provisioned msg"},
		{Name: "node-gone", Hostname: "gone.example.com"},
	}
	if len(s.Nodes) != 2 || s.Nodes[0] != wantNodes[0] || s.Nodes[1] != wantNodes[1] {
		t.Errorf("nodes = %+v", s.Nodes)
	}
	if len(s.NodeAllocation) != 1 || len(s.ClusterInstance) != 1 {
		t.Errorf("nar = %+v, ci = %+v", s.NodeAllocation, s.ClusterInstance)
	}
	if s.Install == nil || *s.Install != (InstallStatus{State: "adding-hosts", StateInfo: "Cluster is installed", Percent: 100}) {
		t.Errorf("install = %+v", s.Install)
	}
	if len(s.Agents) != 2 || s.Agents[0].Hostname != "a.example.com" || s.Agents[1].Hostname != "b.example.com" || s.Agents[1].State != "installing" {
		t.Errorf("agents = %+v", s.Agents)
	}
	if s.ManagedCluster == nil || *s.ManagedCluster != (ManagedClusterStatus{Available: "True", Joined: "Unknown", TemplateID: "tmpl-1"}) {
		t.Errorf("mc = %+v", s.ManagedCluster)
	}
	if len(s.Warnings) != 0 {
		t.Errorf("warnings = %v", s.Warnings)
	}
	if got := s.Progress(); got != "fulfilled: details fulfilled | install adding-hosts 100% | managed cluster available=True" {
		t.Errorf("progress = %q", got)
	}
}

func TestImportGuidance(t *testing.T) {
	for _, tc := range []struct {
		name, message, want string
	}{
		{
			"dial timeout",
			"failed to apply manifest: dial tcp 192.0.2.32:6443: i/o timeout",
			"the hub cannot reach the spoke API at 192.0.2.32:6443; check DNS and VIPs with `ocloud lab dns-check`",
		},
		{
			"unresolvable name",
			"dial tcp: lookup api.example.com on 192.0.2.53:53: no such host",
			"the spoke API name does not resolve; check DNS with `ocloud lab dns-check`",
		},
		{"another cause", "manifest apply failed: forbidden", ""},
	} {
		if got := importGuidance(tc.message); got != tc.want {
			t.Errorf("%s: guidance = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestManagedClusterIssue(t *testing.T) {
	for _, tc := range []struct {
		name string
		mc   ManagedClusterStatus
		want string
	}{
		{"guidance", ManagedClusterStatus{Guidance: "next step"}, "next step"},
		{"message only", ManagedClusterStatus{ImportMessage: "boom"}, "boom"},
		{"neither", ManagedClusterStatus{}, "the hub did not import the cluster"},
	} {
		if got := tc.mc.issue(); got != tc.want {
			t.Errorf("%s: issue = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestManagedClusterImportFailure(t *testing.T) {
	objs := provisionedHub()
	objs[len(objs)-1] = kubetest.Obj("cluster.open-cluster-management.io/v1", "ManagedCluster", "", "example", map[string]any{
		"status": map[string]any{"conditions": []any{
			map[string]any{"type": conditionMCAvailable, "status": "Unknown", "reason": "ManagedClusterLeaseUpdateStopped"},
			map[string]any{
				"type": conditionMCImport, "status": "False", "reason": "ManagedClusterImportFailed",
				"message": "failed to apply manifest: dial tcp 192.0.2.32:6443: i/o timeout",
			},
		}},
	})
	s, err := GetProvisionStatus(context.Background(), kubetest.Clients(nil, objs...).Dyn, prUUID, p422)
	if err != nil {
		t.Fatal(err)
	}
	mc := s.ManagedCluster
	if mc == nil || !mc.ImportFailed() || mc.ImportSucceeded != "False" {
		t.Fatalf("mc = %+v", mc)
	}
	if !strings.Contains(mc.ImportMessage, "dial tcp 192.0.2.32:6443") ||
		!strings.Contains(mc.Guidance, "cannot reach the spoke API at 192.0.2.32:6443") {
		t.Errorf("mc = %+v", mc)
	}
	// The watch digest says why the install is not moving.
	if got := s.Progress(); !strings.Contains(got, "import failed: the hub cannot reach the spoke API") {
		t.Errorf("progress = %q", got)
	}

	// An import that has not finished is not a failure.
	objs[len(objs)-1] = managedCluster("Unknown")
	s, err = GetProvisionStatus(context.Background(), kubetest.Clients(nil, objs...).Dyn, prUUID, p422)
	if err != nil {
		t.Fatal(err)
	}
	if s.ManagedCluster.ImportSucceeded != "" || s.ManagedCluster.ImportFailed() ||
		strings.Contains(s.Progress(), "import failed") {
		t.Errorf("unreported import: %+v, progress %q", s.ManagedCluster, s.Progress())
	}

	// ACM reports the condition as False while the import simply waits for
	// the spoke API, which is the whole installation, not a failure.
	objs[len(objs)-1] = kubetest.Obj("cluster.open-cluster-management.io/v1", "ManagedCluster", "", "example", map[string]any{
		"status": map[string]any{"conditions": []any{
			map[string]any{
				"type": conditionMCImport, "status": "False", "reason": reasonMCImportPending,
				"message": "Wait for importing",
			},
		}},
	})
	s, err = GetProvisionStatus(context.Background(), kubetest.Clients(nil, objs...).Dyn, prUUID, p422)
	if err != nil {
		t.Fatal(err)
	}
	if s.ManagedCluster.ImportFailed() || s.ManagedCluster.Guidance != "" ||
		strings.Contains(s.Progress(), "import failed") {
		t.Errorf("waiting import reported as failed: %+v, progress %q", s.ManagedCluster, s.Progress())
	}
}

func TestGetProvisionStatusEarly(t *testing.T) {
	// A request that has only just been created: nothing else exists yet.
	c := kubetest.Clients(nil, provisioningRequest(prUUID, PhasePending))
	s, err := GetProvisionStatus(context.Background(), c.Dyn, prUUID, p422)
	if err != nil || s.Install != nil || s.ManagedCluster != nil || len(s.Nodes) != 0 || len(s.Warnings) != 0 {
		t.Errorf("status = %+v, %v", s, err)
	}
	if got := s.Progress(); got != "pending: details pending" {
		t.Errorf("progress = %q", got)
	}

	// Without a cluster name nothing cluster-scoped is looked up.
	nameless := provisioningRequest(prUUID, PhasePending)
	unstructured.RemoveNestedField(nameless.Object, "spec", "name")
	s, err = GetProvisionStatus(context.Background(), kubetest.Clients(nil, nameless).Dyn, prUUID, p422)
	if err != nil || s.Cluster != "" {
		t.Errorf("nameless = %+v, %v", s, err)
	}
}

func TestGetProvisionStatusErrors(t *testing.T) {
	ctx := context.Background()
	if _, err := GetProvisionStatus(ctx, kubetest.Clients(nil).Dyn, prUUID, p422); !errors.Is(err, ErrProvisionNotFound) {
		t.Errorf("absent: %v", err)
	}

	d, ok := kubetest.Clients(nil, provisionedHub()...).Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	forbid := func(verb, resource string) {
		d.PrependReactor(verb, resource, func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(groupResource(resource), "", errors.New("no"))
		})
	}
	forbid("list", "agents")
	forbid("get", "managedclusters")
	// A CRD that is not installed is silently skipped.
	d.PrependReactor("list", "agentclusterinstalls", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(groupResource("agentclusterinstalls"), "")
	})
	s, err := GetProvisionStatus(ctx, d, prUUID, p422)
	if err != nil || len(s.Warnings) != 2 || s.Install != nil || !strings.Contains(strings.Join(s.Warnings, ";"), "agents") {
		t.Errorf("status = %+v, %v", s, err)
	}

	forbid("get", "provisioningrequests")
	if _, err := GetProvisionStatus(ctx, d, prUUID, p422); err == nil || errors.Is(err, ErrProvisionNotFound) {
		t.Errorf("forbidden request: %v", err)
	}
}

func TestWatchStateStep(t *testing.T) {
	t0 := time.Unix(0, 0)
	grace := time.Minute
	var w watchState
	steps := []struct {
		phase   Phase
		at      time.Duration
		done    bool
		wantErr bool
	}{
		{PhasePending, 0, false, false},
		{PhaseFailed, 0, false, false},
		{PhaseFailed, 59 * time.Second, false, false},
		{PhaseProgressing, 60 * time.Second, false, false}, // recovered: the clock resets
		{PhaseFailed, 90 * time.Second, false, false},
		{PhaseFailed, 150 * time.Second, true, true},
	}
	for i, s := range steps {
		done, err := w.step(s.phase, t0.Add(s.at), grace)
		if done != s.done || (err != nil) != s.wantErr {
			t.Errorf("step %d (%s): done=%v err=%v", i, s.phase, done, err)
		}
	}
	if done, err := (&watchState{}).step(PhaseFulfilled, t0, grace); !done || err != nil {
		t.Errorf("fulfilled: %v %v", done, err)
	}
	if done, err := (&watchState{}).step(PhaseDeleting, t0, grace); !done || err == nil {
		t.Errorf("deleting: %v %v", done, err)
	}
	if done, err := (&watchState{}).step(PhaseFailed, t0, 0); !done || err == nil {
		t.Errorf("failed without grace: %v %v", done, err)
	}
}

// phaseSequence makes each get of the request return the next phase.
func phaseSequence(t *testing.T, phases ...Phase) *dynfake.FakeDynamicClient {
	t.Helper()
	d, ok := kubetest.Clients(nil).Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	var n atomic.Int32
	d.PrependReactor("get", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		i := min(int(n.Add(1))-1, len(phases)-1)
		return true, provisioningRequest(prUUID, phases[i]), nil
	})
	return d
}

func TestWatchProvision(t *testing.T) {
	ctx := context.Background()
	fast := WatchOptions{Interval: time.Millisecond, Grace: time.Hour}

	var reports []Phase
	report := func(s *ProvisionStatus) { reports = append(reports, s.Phase) }
	d := phaseSequence(t, PhasePending, PhasePending, PhaseProgressing, PhaseFailed, PhaseProgressing, PhaseFulfilled)
	s, err := WatchProvision(ctx, d, prUUID, p422, fast, report)
	if err != nil || s.Phase != PhaseFulfilled {
		t.Fatalf("watch = %+v, %v", s, err)
	}
	// Unchanged polls are not reported; a failure within the grace period is.
	if got := phasesString(reports); got != "pending,progressing,failed,progressing,fulfilled" {
		t.Errorf("reports = %s", got)
	}

	noGrace := fast
	noGrace.Grace = 0
	if _, err := WatchProvision(ctx, phaseSequence(t, PhaseFailed), prUUID, p422, noGrace, func(*ProvisionStatus) {}); err == nil {
		t.Error("failed: expected an error")
	}

	timeout := fast
	timeout.Timeout = 20 * time.Millisecond
	if _, err := WatchProvision(ctx, phaseSequence(t, PhaseProgressing), prUUID, p422, timeout, func(*ProvisionStatus) {}); err == nil ||
		!strings.Contains(err.Error(), "stopped watching") {
		t.Errorf("timeout: %v", err)
	}

	if _, err := WatchProvision(ctx, kubetest.Clients(nil).Dyn, prUUID, p422, fast, func(*ProvisionStatus) {}); !errors.Is(err, ErrProvisionNotFound) {
		t.Errorf("absent: %v", err)
	}
}

func phasesString(ps []Phase) string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = string(p)
	}
	return strings.Join(out, ",")
}

func TestConditionStatusNonString(t *testing.T) {
	u := kubetest.Obj("v1", "X", "", "x", map[string]any{"status": map[string]any{"conditions": []any{map[string]any{"type": "A", "status": int64(1)}}}})
	if got := conditionStatus(u, "A"); got != "Unknown" {
		t.Errorf("got %q", got)
	}
}

func groupResource(resource string) schema.GroupResource {
	return schema.GroupResource{Resource: resource}
}
