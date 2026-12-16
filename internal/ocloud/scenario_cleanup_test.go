package ocloud

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

const clcm = "clcm.openshift.io/v1alpha1"

// leftoverRequest is a request for cluster, using template name.v1.
func leftoverRequest(name, cluster, template string, labels map[string]string) *unstructured.Unstructured {
	v := provisionValues()
	v.Name, v.TemplateName = cluster, template
	pr := ProvisionObject(name, v)
	pr.SetLabels(labels)
	return pr
}

func leftoverTemplate(name, specName string) *unstructured.Unstructured {
	return kubetest.Obj(clcm, "ClusterTemplate", ctNS, name, map[string]any{
		"spec": map[string]any{"name": specName, "version": "v1"},
	})
}

// leftoverHub has, besides the objects that must stay:
//   - pr-labeled: a request `test run` made (with its NAR)
//   - pr-ci: an unlabeled request for cluster ci-b
//   - nar-orphan and nar-deleting: NARs whose request is gone, one already
//     being deleted
//   - node-orphan: an AllocatedNode whose NAR is gone
//   - ci-unused.v1: a template matching ci- that no remaining request uses
func leftoverHub() []runtime.Object {
	deleting := kubetest.Obj(clcm, "NodeAllocationRequest", "oran-o2ims", "nar-deleting", nil)
	now := metav1.Now()
	deleting.SetDeletionTimestamp(&now)
	deleting.SetFinalizers([]string{"example/finalizer"})
	return []runtime.Object{
		leftoverRequest("pr-labeled", "ci-a", "example", map[string]string{ScenarioLabel: "true"}),
		leftoverRequest("pr-ci", "ci-b", "ci-unused", nil),
		leftoverRequest("pr-prod", "prod", "ci-used", nil),
		kubetest.Obj(clcm, "NodeAllocationRequest", "oran-o2ims", "pr-labeled", nil),
		kubetest.Obj(clcm, "NodeAllocationRequest", "oran-o2ims", "pr-prod", nil),
		kubetest.Obj(clcm, "NodeAllocationRequest", "oran-o2ims", "nar-orphan", nil),
		deleting,
		kubetest.Obj(clcm, "AllocatedNode", "oran-o2ims", "node-prod", map[string]any{"spec": map[string]any{"nodeAllocationRequest": "pr-prod"}}),
		kubetest.Obj(clcm, "AllocatedNode", "oran-o2ims", "node-orphan", map[string]any{"spec": map[string]any{"nodeAllocationRequest": "nar-gone"}}),
		kubetest.Obj(clcm, "AllocatedNode", "oran-o2ims", "node-unbound", nil),
		leftoverTemplate("ci-unused.v1", "ci-unused"),
		leftoverTemplate("ci-used.v1", "ci-used"),
		leftoverTemplate("other.v1", "other"),
	}
}

func leftoverNames(left []Leftover) string {
	out := make([]string, 0, len(left))
	for _, l := range left {
		out = append(out, l.Kind+"/"+l.Name)
	}
	return strings.Join(out, ",")
}

func TestFindLeftovers(t *testing.T) {
	ctx := context.Background()
	d := kubetest.Clients(nil, leftoverHub()...).Dyn

	left, err := FindLeftovers(ctx, d, "")
	if err != nil {
		t.Fatal(err)
	}
	want := "ProvisioningRequest/pr-labeled,NodeAllocationRequest/nar-deleting,NodeAllocationRequest/nar-orphan,AllocatedNode/node-orphan"
	if got := leftoverNames(left); got != want {
		t.Errorf("no prefix:\n got %s\nwant %s", got, want)
	}
	if !left[1].Deleting || left[2].Deleting {
		t.Errorf("deleting flags = %+v", left)
	}
	if !strings.Contains(left[0].Reason, "ocloud test run") || !strings.Contains(left[3].Reason, "nar-gone") {
		t.Errorf("reasons = %+v", left)
	}

	left, err = FindLeftovers(ctx, d, "ci-")
	if err != nil {
		t.Fatal(err)
	}
	// ci-used.v1 stays: pr-prod still uses it.
	want = "ProvisioningRequest/pr-ci,ProvisioningRequest/pr-labeled,NodeAllocationRequest/nar-deleting,NodeAllocationRequest/nar-orphan,AllocatedNode/node-orphan,ClusterTemplate/ci-unused.v1"
	if got := leftoverNames(left); got != want {
		t.Errorf("prefix ci-:\n got %s\nwant %s", got, want)
	}
	if !strings.Contains(left[0].Reason, "matches --prefix") {
		t.Errorf("prefix reason = %q", left[0].Reason)
	}
}

func TestFindLeftoversCleanHub(t *testing.T) {
	left, err := FindLeftovers(context.Background(), kubetest.Clients(nil).Dyn, "ci-")
	if err != nil || len(left) != 0 {
		t.Errorf("leftovers = %+v, %v", left, err)
	}
}

func TestFindLeftoversListErrors(t *testing.T) {
	for _, resource := range []string{"provisioningrequests", "nodeallocationrequests", "allocatednodes", "clustertemplates"} {
		_, err := FindLeftovers(context.Background(), failingList(t, resource), "ci-")
		if err == nil || !strings.Contains(err.Error(), "boom") {
			t.Errorf("%s: err = %v", resource, err)
		}
	}
}

func exists(t *testing.T, d dynamic.Interface, gvr schema.GroupVersionResource, ns, name string) bool {
	t.Helper()
	var err error
	if ns == "" {
		_, err = d.Resource(gvr).Get(context.Background(), name, metav1.GetOptions{})
	} else {
		_, err = d.Resource(gvr).Namespace(ns).Get(context.Background(), name, metav1.GetOptions{})
	}
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	return err == nil
}

func TestCleanupScenariosDryRun(t *testing.T) {
	d := kubetest.Clients(nil, leftoverHub()...).Dyn
	res, err := CleanupScenarios(context.Background(), d, p422, CleanupOptions{Prefix: "ci-", DryRun: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "ProvisioningRequest:would delete,ProvisioningRequest:would delete,NodeAllocationRequest:already deleting," +
		"NodeAllocationRequest:would delete,AllocatedNode:would delete,ClusterTemplate:would delete"
	if got := actions(res); got != want {
		t.Errorf("actions:\n got %s\nwant %s", got, want)
	}
	if !exists(t, d, kube.GVRProvisioningRequest, "", "pr-labeled") || !exists(t, d, kube.GVRNodeAllocationRequest, "oran-o2ims", "nar-orphan") {
		t.Error("a dry run deleted something")
	}
}

func TestCleanupScenariosDeletes(t *testing.T) {
	d := kubetest.Clients(nil, leftoverHub()...).Dyn
	res, err := CleanupScenarios(context.Background(), d, p422, CleanupOptions{Prefix: "ci-"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "ProvisioningRequest:deleted,ProvisioningRequest:deleted,NodeAllocationRequest:already deleting," +
		"NodeAllocationRequest:deleted,AllocatedNode:deleted,ClusterTemplate:deleted"
	if got := actions(res); got != want {
		t.Errorf("actions:\n got %s\nwant %s", got, want)
	}
	if !strings.Contains(res[0].Detail, "matches --prefix") {
		t.Errorf("the request result lost its reason: %+v", res[0])
	}
	for _, gone := range []struct {
		gvr      schema.GroupVersionResource
		ns, name string
	}{
		{kube.GVRProvisioningRequest, "", "pr-labeled"},
		{kube.GVRProvisioningRequest, "", "pr-ci"},
		{kube.GVRNodeAllocationRequest, "oran-o2ims", "nar-orphan"},
		{kube.GVRAllocatedNode, "oran-o2ims", "node-orphan"},
		{kube.GVRClusterTemplate, ctNS, "ci-unused.v1"},
	} {
		if exists(t, d, gone.gvr, gone.ns, gone.name) {
			t.Errorf("%s %s was not deleted", gone.gvr.Resource, gone.name)
		}
	}
	for _, kept := range []struct {
		gvr      schema.GroupVersionResource
		ns, name string
	}{
		{kube.GVRProvisioningRequest, "", "pr-prod"},
		{kube.GVRNodeAllocationRequest, "oran-o2ims", "pr-prod"},
		{kube.GVRNodeAllocationRequest, "oran-o2ims", "nar-deleting"},
		{kube.GVRAllocatedNode, "oran-o2ims", "node-prod"},
		{kube.GVRAllocatedNode, "oran-o2ims", "node-unbound"},
		{kube.GVRClusterTemplate, ctNS, "ci-used.v1"},
		{kube.GVRClusterTemplate, ctNS, "other.v1"},
	} {
		if !exists(t, d, kept.gvr, kept.ns, kept.name) {
			t.Errorf("%s %s was deleted", kept.gvr.Resource, kept.name)
		}
	}
}

func TestCleanupScenariosWaitsForRequests(t *testing.T) {
	d := kubetest.Clients(nil, leftoverRequest("pr-labeled", "ci-a", "example", map[string]string{ScenarioLabel: "true"})).Dyn
	var lines []string
	res, err := CleanupScenarios(context.Background(), d, p422, CleanupOptions{
		Wait: true, Interval: time.Millisecond, Timeout: time.Second,
	}, func(l string) { lines = append(lines, l) })
	if err != nil || actions(res) != "ProvisioningRequest:deleted" {
		t.Fatalf("res = %+v, %v", res, err)
	}
	if len(lines) == 0 || !strings.Contains(lines[len(lines)-1], "deleted") {
		t.Errorf("progress = %q", lines)
	}
}

func TestCleanupScenariosErrors(t *testing.T) {
	ctx := context.Background()
	if _, err := CleanupScenarios(ctx, failingList(t, "provisioningrequests"), p422, CleanupOptions{}, nil); err == nil {
		t.Error("a list error was ignored")
	}

	denied := func(resource string) *dynfake.FakeDynamicClient {
		d, ok := kubetest.Clients(nil, leftoverHub()...).Dyn.(*dynfake.FakeDynamicClient)
		if !ok {
			t.Fatal("unexpected dynamic client")
		}
		d.PrependReactor("delete", resource, func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: resource}, "x", errors.New("denied"))
		})
		return d
	}

	// A request that cannot be deleted stops the cleanup before the orphans.
	res, err := CleanupScenarios(ctx, denied("provisioningrequests"), p422, CleanupOptions{}, nil)
	if err == nil || !strings.Contains(err.Error(), "denied") || len(res) != 0 {
		t.Errorf("request delete: res = %+v, err = %v", res, err)
	}

	// An orphan that cannot be deleted keeps what was done before it.
	res, err = CleanupScenarios(ctx, denied("nodeallocationrequests"), p422, CleanupOptions{}, nil)
	if err == nil || !strings.Contains(err.Error(), "NodeAllocationRequest oran-o2ims/nar-orphan") {
		t.Errorf("orphan delete: err = %v", err)
	}
	if got := actions(res); got != "ProvisioningRequest:deleted,NodeAllocationRequest:already deleting" {
		t.Errorf("orphan delete: actions = %s", got)
	}
}

func TestDeleteLeftoverKinds(t *testing.T) {
	d := kubetest.Clients(nil).Dyn
	// Already gone is fine.
	if err := deleteLeftover(context.Background(), d, Leftover{Kind: kindAllocatedNode, Namespace: "x", Name: "gone"}); err != nil {
		t.Errorf("not found: %v", err)
	}
	if err := deleteLeftover(context.Background(), d, Leftover{Kind: "Secret", Name: "x"}); err == nil {
		t.Error("an unknown kind was accepted")
	}
}

func TestCleanupScenariosReportsReleasedHosts(t *testing.T) {
	// deleteHub's request (cluster "example") is gone after two polls, and
	// its host turns available.
	d := deleteHub(t)
	res, err := CleanupScenarios(context.Background(), d, p422, CleanupOptions{
		Prefix: "exam", Wait: true, Interval: time.Millisecond, Timeout: 5 * time.Second,
	}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	// The request, its released host, and the other request's NAR, whose
	// request deleteHub does not have.
	if got := actions(res); !strings.HasPrefix(got, "ProvisioningRequest:deleted,BareMetalHost:available") {
		t.Errorf("actions = %s", got)
	}
	if !strings.Contains(res[0].Detail, "matches --prefix") {
		t.Errorf("request detail = %q", res[0].Detail)
	}
}
