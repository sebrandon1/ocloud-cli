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
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func findObject(t *testing.T, objects []runtime.Object, kind, name string) *unstructured.Unstructured {
	t.Helper()
	for _, obj := range objects {
		u, ok := obj.(*unstructured.Unstructured)
		if ok && u.GetKind() == kind && u.GetName() == name {
			return u
		}
	}
	t.Fatalf("%s/%s not found", kind, name)
	return nil
}

func teardownObjects(t *testing.T) []runtime.Object {
	t.Helper()
	objects := provisionedHub()
	ci := findObject(t, objects, "ClusterInstance", "example")
	ci.Object["spec"] = map[string]any{"pullSecretRef": map[string]any{"name": "pull-secret"}}
	objects = append(objects,
		clusterTemplate("True", nil),
		kubetest.Obj("v1", "ConfigMap", "example", "example-ci-defaults-v1", nil),
		kubetest.Obj("v1", "ConfigMap", "example", "example-pt-defaults-v1", nil),
		kubetest.Obj("v1", "ConfigMap", p422.PolicyNamespacePrefix+"example", "example-pg", nil),
		kubetest.Obj("v1", "Secret", "example", "pull-secret", nil),
		kubetest.Obj("v1", "Secret", "pool", "bmc-secret", nil),
		kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "pool", "host-a", map[string]any{
			"spec": map[string]any{"bmc": map[string]any{"credentialsName": "bmc-secret"}},
			"status": map[string]any{
				"provisioning": map[string]any{"state": "available"},
			},
		}),
		kubetest.Obj("policy.open-cluster-management.io/v1", "Policy", "example", "policy-1", map[string]any{
			"status": map[string]any{"compliant": "Compliant"},
		}),
	)
	return objects
}

func TestBuildTeardownPlan(t *testing.T) {
	ctx := context.Background()
	clients := kubetest.Clients(nil, teardownObjects(t)...)
	plan, err := BuildTeardownPlan(ctx, clients.Dyn, prUUID, p422, TeardownPlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Schema != TeardownSchema || plan.UUID != prUUID || plan.Cluster != "example" {
		t.Errorf("plan = %+v", plan)
	}
	byKey := map[string]TeardownNode{}
	for _, node := range plan.Nodes {
		byKey[node.Key()] = node
	}
	if byKey["BareMetalHost/pool/host-a"].Action != teardownRelease {
		t.Errorf("bmh = %+v", byKey["BareMetalHost/pool/host-a"])
	}
	if byKey["Secret/pool/bmc-secret"].Action != teardownRetain {
		t.Errorf("bmc secret = %+v", byKey["Secret/pool/bmc-secret"])
	}
	if byKey["Secret/example/pull-secret"].Action != teardownDelete {
		t.Errorf("pull secret = %+v", byKey["Secret/example/pull-secret"])
	}
	if byKey["ClusterTemplate/example/example.v1"].Action != teardownDelete {
		t.Errorf("template = %+v", byKey["ClusterTemplate/example/example.v1"])
	}

	order := map[string]int{}
	for _, step := range plan.Steps {
		order[step.Key()] = step.Order
	}
	if order["ProvisioningRequest/"+prUUID] >= order["NodeAllocationRequest/oran-o2ims/"+prUUID] ||
		order["NodeAllocationRequest/oran-o2ims/"+prUUID] >= order["AllocatedNode/oran-o2ims/node-a"] ||
		order["AllocatedNode/oran-o2ims/node-a"] >= order["BareMetalHost/pool/host-a"] ||
		order["BareMetalHost/pool/host-a"] >= order["ClusterTemplate/example/example.v1"] {
		t.Errorf("order = %v", order)
	}
}

func TestBuildTeardownPlanSharedObjects(t *testing.T) {
	ctx := context.Background()
	objects := teardownObjects(t)
	other := provisioningRequest(otherUUID, PhaseFulfilled)
	objects = append(objects, other)
	// Another ClusterInstance in the same namespace uses the pull secret.
	objects = append(objects, kubetest.Obj("siteconfig.open-cluster-management.io/v1alpha1", "ClusterInstance", "example", "other", map[string]any{
		"spec": map[string]any{"pullSecretRef": map[string]any{"name": "pull-secret"}},
	}))
	clients := kubetest.Clients(nil, objects...)
	plan, err := BuildTeardownPlan(ctx, clients.Dyn, prUUID, p422, TeardownPlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]TeardownNode{}
	for _, node := range plan.Nodes {
		byKey[node.Key()] = node
	}
	if byKey["ClusterTemplate/example/example.v1"].Action != teardownRetain || !byKey["ClusterTemplate/example/example.v1"].Shared {
		t.Errorf("shared template = %+v", byKey["ClusterTemplate/example/example.v1"])
	}
	if byKey["Secret/example/pull-secret"].Action != teardownRetain || !byKey["Secret/example/pull-secret"].Shared {
		t.Errorf("shared secret = %+v", byKey["Secret/example/pull-secret"])
	}
}

func TestBuildTeardownPlanOrphans(t *testing.T) {
	ctx := context.Background()
	objects := teardownObjects(t)
	objects = append(objects,
		kubetest.Obj("clcm.openshift.io/v1alpha1", "NodeAllocationRequest", "oran-o2ims", "orphan-nar", nil),
		kubetest.Obj("clcm.openshift.io/v1alpha1", "AllocatedNode", "oran-o2ims", "orphan-node", map[string]any{
			"spec": map[string]any{"nodeAllocationRequest": "missing-nar"},
		}),
		kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "example", "orphan.v1", map[string]any{
			"spec": map[string]any{"name": "orphan", "version": "v1"},
		}),
	)
	clients := kubetest.Clients(nil, objects...)
	plan, err := BuildTeardownPlan(ctx, clients.Dyn, prUUID, p422, TeardownPlanOptions{Orphans: true})
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, orphan := range plan.Orphans {
		found[orphan.Key()] = true
	}
	for _, want := range []string{
		"NodeAllocationRequest/oran-o2ims/orphan-nar",
		"AllocatedNode/oran-o2ims/orphan-node",
		"ClusterTemplate/example/orphan.v1",
	} {
		if !found[want] {
			t.Errorf("missing orphan %s; got %v", want, found)
		}
	}
}

func TestApplyTeardownPlan(t *testing.T) {
	ctx := context.Background()
	clients := kubetest.Clients(nil, teardownObjects(t)...)
	plan, err := BuildTeardownPlan(ctx, clients.Dyn, prUUID, p422, TeardownPlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	results, err := ApplyTeardownPlan(ctx, clients.Dyn, plan, ApplyTeardownOptions{
		Interval: time.Millisecond, Timeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) == 0 {
		t.Fatal("no results")
	}
	if _, err := clients.Dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, prUUID, metav1.GetOptions{}); err == nil {
		t.Error("ProvisioningRequest still exists")
	}
	if _, err := clients.Dyn.Resource(kube.GVRClusterTemplate).Namespace("example").Get(ctx, "example.v1", metav1.GetOptions{}); err == nil {
		t.Error("ClusterTemplate still exists")
	}
}

func TestApplyTeardownPlanRefusesBlockers(t *testing.T) {
	ctx := context.Background()
	objects := teardownObjects(t)
	pr := findObject(t, objects, "ProvisioningRequest", prUUID)
	now := metav1.Now()
	pr.SetDeletionTimestamp(&now)
	clients := kubetest.Clients(nil, objects...)
	plan, err := BuildTeardownPlan(ctx, clients.Dyn, prUUID, p422, TeardownPlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Blockers) == 0 {
		t.Fatal("expected a blocker")
	}
	if _, err := ApplyTeardownPlan(ctx, clients.Dyn, plan, ApplyTeardownOptions{}); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Errorf("err = %v", err)
	}
}

func TestTeardownGVR(t *testing.T) {
	for _, kind := range []string{
		provisioningRequestKind, kindNodeAllocationRequest, kindAllocatedNode, kindBareMetalHost,
		"ClusterInstance", "AgentClusterInstall", "Agent", "ManagedCluster",
		kindClusterTemplate, "ConfigMap", kindSecret, "Policy",
	} {
		if _, err := teardownGVR(kind); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
	}
	if _, err := teardownGVR("NotAKind"); err == nil {
		t.Error("expected an error")
	}
}

func TestPrUsesTemplate(t *testing.T) {
	ct := clusterTemplate("True", nil)
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	if !prUsesTemplate(pr, ct) {
		t.Error("expected the request to use the template")
	}
	_ = unstructured.SetNestedField(pr.Object, "other", "spec", "templateName")
	if prUsesTemplate(pr, ct) {
		t.Error("different template name matched")
	}
	_ = unstructured.SetNestedField(pr.Object, "otherns~example", "spec", "templateName")
	if prUsesTemplate(pr, ct) {
		t.Error("different template namespace matched")
	}
	_ = unstructured.SetNestedField(pr.Object, "example", "spec", "templateName")
	_ = unstructured.SetNestedField(pr.Object, "v2", "spec", "templateVersion")
	if prUsesTemplate(pr, ct) {
		t.Error("different template version matched")
	}
}

func TestBuildTeardownPlanWithoutClusterOrTemplate(t *testing.T) {
	ctx := context.Background()
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	_ = unstructured.SetNestedField(pr.Object, "", "spec", "name")
	clients := kubetest.Clients(nil, pr)
	plan, err := BuildTeardownPlan(ctx, clients.Dyn, prUUID, p422, TeardownPlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Cluster != "" {
		t.Errorf("cluster = %q", plan.Cluster)
	}
	found := false
	for _, collectionErr := range plan.CollectionErrors {
		if strings.Contains(collectionErr, "ClusterTemplate") {
			found = true
		}
	}
	if !found {
		t.Errorf("collection errors = %v", plan.CollectionErrors)
	}
}

func TestBuildTeardownPlanResourceErrors(t *testing.T) {
	ctx := context.Background()
	clients := kubetest.Clients(nil, teardownObjects(t)...)
	fake := clients.Dyn.(*dynfake.FakeDynamicClient)
	fake.PrependReactor("list", "policies", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("policies denied")
	})
	fake.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("configmaps denied")
	})
	fake.PrependReactor("get", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("secrets denied")
	})
	plan, err := BuildTeardownPlan(ctx, clients.Dyn, prUUID, p422, TeardownPlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan.CollectionErrors, "\n")
	for _, want := range []string{"policies denied", "configmaps denied", "secrets denied"} {
		if !strings.Contains(joined, want) {
			t.Errorf("collection errors missing %q: %v", want, plan.CollectionErrors)
		}
	}
}

func TestFindTeardownOrphansListError(t *testing.T) {
	clients := kubetest.Clients(nil, provisionedHub()...)
	fake := clients.Dyn.(*dynfake.FakeDynamicClient)
	fake.PrependReactor("list", "nodeallocationrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("denied")
	})
	prs := []unstructured.Unstructured{*provisioningRequest(prUUID, PhaseFulfilled)}
	orphans := findTeardownOrphans(context.Background(), clients.Dyn, prs)
	if len(orphans) != 0 {
		t.Errorf("orphans = %+v", orphans)
	}
}

func TestResolveTeardownTarget(t *testing.T) {
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	other := provisioningRequest(otherUUID, PhaseFulfilled)
	_ = unstructured.SetNestedField(other.Object, "other", "spec", "name")
	prs := []unstructured.Unstructured{*pr, *other}

	if got, err := resolveTeardownTarget(prs, prUUID); err != nil || got.GetName() != prUUID {
		t.Errorf("exact = %v, %v", got, err)
	}
	if got, err := resolveTeardownTarget(prs[:1], ""); err != nil || got.GetName() != prUUID {
		t.Errorf("only = %v, %v", got, err)
	}
	if _, err := resolveTeardownTarget(nil, ""); err == nil {
		t.Error("empty hub: expected an error")
	}
	if _, err := resolveTeardownTarget(prs, "missing"); err == nil {
		t.Error("missing: expected an error")
	}
	other.Object["spec"].(map[string]any)["name"] = "example"
	if _, err := resolveTeardownTarget(prs, "example"); err == nil || !strings.Contains(err.Error(), "use a UUID") {
		t.Errorf("ambiguous = %v", err)
	}
}

func TestBuildTeardownStepsCycle(t *testing.T) {
	nodes := []TeardownNode{
		{Kind: "A", Name: "a", Action: teardownDelete},
		{Kind: "B", Name: "b", Action: teardownDelete},
		{Kind: "C", Name: "c", Action: teardownRetain},
	}
	edges := []TeardownEdge{
		{Before: "A/a", After: "B/b"},
		{Before: "B/b", After: "A/a"},
		{Before: "A/a", After: "C/c"},
		{Before: "missing/x", After: "A/a"},
	}
	steps, blockers := buildTeardownSteps(nodes, edges, nil)
	if len(blockers) != 1 || !strings.Contains(blockers[0].Reason, "cycle") {
		t.Errorf("blockers = %+v", blockers)
	}
	if len(steps) != 2 {
		t.Errorf("steps = %+v", steps)
	}
}

func TestTeardownRanks(t *testing.T) {
	want := map[string]int{
		provisioningRequestKind:   0,
		kindNodeAllocationRequest: 1,
		kindAllocatedNode:         2,
		"ClusterInstance":         3,
		"AgentClusterInstall":     4,
		"Agent":                   5,
		"ManagedCluster":          6,
		"Policy":                  7,
		kindSecret:                8,
		"ConfigMap":               9,
		kindClusterTemplate:       10,
		kindBareMetalHost:         11,
		"Other":                   20,
	}
	for kind, rank := range want {
		if got := teardownRank(kind); got != rank {
			t.Errorf("%s rank = %d, want %d", kind, got, rank)
		}
	}
}

func TestBuildTeardownPlanSharedBMHAndMissing(t *testing.T) {
	ctx := context.Background()
	objects := teardownObjects(t)
	other := provisioningRequest(otherUUID, PhaseFulfilled)
	_ = unstructured.SetNestedField(other.Object, "other", "spec", "name")
	objects = append(objects, other,
		kubetest.Obj("clcm.openshift.io/v1alpha1", "AllocatedNode", "oran-o2ims", "other-node", map[string]any{
			"spec": map[string]any{
				"nodeAllocationRequest": otherUUID,
				"hwMgrNodeNs":           "pool",
				"hwMgrNodeId":           "host-a",
			},
		}),
		kubetest.Obj("clcm.openshift.io/v1alpha1", "AllocatedNode", "oran-o2ims", "missing-node", map[string]any{
			"spec": map[string]any{
				"nodeAllocationRequest": prUUID,
				"hwMgrNodeNs":           "pool",
				"hwMgrNodeId":           "missing-host",
			},
		}),
	)
	clients := kubetest.Clients(nil, objects...)
	plan, err := BuildTeardownPlan(ctx, clients.Dyn, prUUID, p422, TeardownPlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	byKey := map[string]TeardownNode{}
	for _, node := range plan.Nodes {
		byKey[node.Key()] = node
	}
	if byKey["BareMetalHost/pool/host-a"].Action != teardownRetain || !byKey["BareMetalHost/pool/host-a"].Shared {
		t.Errorf("shared BMH = %+v", byKey["BareMetalHost/pool/host-a"])
	}
	found := false
	for _, collectionErr := range plan.CollectionErrors {
		if strings.Contains(collectionErr, "missing-host") {
			found = true
		}
	}
	if !found {
		t.Errorf("collection errors = %v", plan.CollectionErrors)
	}
}

func TestBuildTeardownPlanSharedConfigMap(t *testing.T) {
	ctx := context.Background()
	objects := teardownObjects(t)
	other := clusterTemplate("True", nil)
	other.SetName("other.v1")
	_ = unstructured.SetNestedField(other.Object, "other", "spec", "name")
	_ = unstructured.SetNestedField(other.Object, "v1", "spec", "version")
	objects = append(objects, other)
	clients := kubetest.Clients(nil, objects...)
	plan, err := BuildTeardownPlan(ctx, clients.Dyn, prUUID, p422, TeardownPlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range plan.Nodes {
		if node.Kind == "ConfigMap" && node.Name == "example-ci-defaults-v1" && node.Action != teardownRetain {
			t.Errorf("shared ConfigMap = %+v", node)
		}
	}
}

func TestBuildTeardownPlanCollectionErrors(t *testing.T) {
	ctx := context.Background()
	objects := teardownObjects(t)
	clients := kubetest.Clients(nil, objects...)
	fake := clients.Dyn.(*dynfake.FakeDynamicClient)
	fake.PrependReactor("list", "agents", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("agents denied")
	})
	fake.PrependReactor("get", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("managed cluster denied")
	})
	fake.PrependReactor("get", "clusterinstances", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("cluster instance denied")
	})
	fake.PrependReactor("get", "agentclusterinstalls", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("install denied")
	})
	plan, err := BuildTeardownPlan(ctx, clients.Dyn, prUUID, p422, TeardownPlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan.CollectionErrors, "\n")
	for _, want := range []string{"agents denied", "managed cluster denied", "cluster instance denied", "install denied"} {
		if !strings.Contains(joined, want) {
			t.Errorf("collection errors missing %q: %v", want, plan.CollectionErrors)
		}
	}
}

func TestSecretUsedByOtherCIError(t *testing.T) {
	clients := kubetest.Clients(nil)
	fake := clients.Dyn.(*dynfake.FakeDynamicClient)
	fake.PrependReactor("list", "clusterinstances", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("denied")
	})
	if !secretUsedByOtherCI(context.Background(), clients.Dyn, "example", "pull-secret") {
		t.Error("expected a sharing-check failure to retain the secret")
	}
}

func TestApplyTeardownOrphansAndDeleteError(t *testing.T) {
	ctx := context.Background()
	objects := teardownObjects(t)
	objects = append(objects,
		kubetest.Obj("clcm.openshift.io/v1alpha1", "NodeAllocationRequest", "oran-o2ims", "orphan-nar", nil))
	clients := kubetest.Clients(nil, objects...)
	plan, err := BuildTeardownPlan(ctx, clients.Dyn, prUUID, p422, TeardownPlanOptions{Orphans: true})
	if err != nil {
		t.Fatal(err)
	}
	results, err := ApplyTeardownPlan(ctx, clients.Dyn, plan, ApplyTeardownOptions{
		Orphans: true, Interval: time.Millisecond, Timeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, result := range results {
		if result.Kind == "NodeAllocationRequest" && result.Name == "orphan-nar" {
			found = true
		}
	}
	if !found {
		t.Errorf("orphan was not deleted: %+v", results)
	}

	bad := &TeardownPlan{Steps: []TeardownStep{{Order: 1, Action: teardownDelete, Kind: "Bogus", Name: "x"}}}
	if _, err := ApplyTeardownPlan(ctx, clients.Dyn, bad, ApplyTeardownOptions{}); err == nil {
		t.Error("unknown kind: expected an error")
	}
}

func TestApplyTeardownReleaseError(t *testing.T) {
	ctx := context.Background()
	bmh := kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "pool", "host-a", map[string]any{
		"status": map[string]any{"provisioning": map[string]any{"state": "provisioning"}},
	})
	clients := kubetest.Clients(nil, bmh)
	plan := &TeardownPlan{Steps: []TeardownStep{{
		Order: 1, Action: teardownRelease, Kind: kindBareMetalHost, Namespace: "pool", Name: "host-a",
	}}}
	_, err := ApplyTeardownPlan(ctx, clients.Dyn, plan, ApplyTeardownOptions{
		Interval: time.Millisecond, Timeout: 5 * time.Millisecond,
	})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("err = %v", err)
	}
}

func TestApplyTeardownWaitError(t *testing.T) {
	ctx := context.Background()
	clients := kubetest.Clients(nil, provisioningRequest(prUUID, PhaseFulfilled))
	fake := clients.Dyn.(*dynfake.FakeDynamicClient)
	deleted := false
	fake.PrependReactor("delete", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		deleted = true
		return false, nil, nil
	})
	fake.PrependReactor("get", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		if deleted {
			return true, nil, errors.New("denied")
		}
		return false, nil, nil
	})
	plan := &TeardownPlan{Steps: []TeardownStep{{
		Order: 1, Action: teardownDelete, Kind: provisioningRequestKind, Name: prUUID,
	}}}
	_, err := ApplyTeardownPlan(ctx, clients.Dyn, plan, ApplyTeardownOptions{
		Interval: time.Millisecond, Timeout: time.Second,
	})
	if err == nil || !strings.Contains(err.Error(), "denied") {
		t.Errorf("err = %v", err)
	}
}

func TestDeleteTeardownResourceError(t *testing.T) {
	clients := kubetest.Clients(nil)
	fake := clients.Dyn.(*dynfake.FakeDynamicClient)
	fake.PrependReactor("delete", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewInternalError(errors.New("denied"))
	})
	if err := deleteTeardownResource(context.Background(), clients.Dyn, TeardownNode{Kind: "ConfigMap", Namespace: "ns", Name: "cm"}); err == nil {
		t.Error("expected a delete error")
	}
}
