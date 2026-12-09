package ocloud

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func TestFlattenAndDiffParameters(t *testing.T) {
	a := map[string]any{
		"nodeClusterName": "a",
		"clusterInstanceParameters": map[string]any{
			"clusterName": "a",
			"nodes":       []any{map[string]any{"hostName": "h1"}},
		},
	}
	b := map[string]any{
		"nodeClusterName": "b",
		"description":     "new",
		"clusterInstanceParameters": map[string]any{
			"clusterName": "a",
			"nodes":       []any{map[string]any{"hostName": "h2"}},
		},
	}
	flat := FlattenPaths(a)
	if flat["clusterInstanceParameters.nodes[0].hostName"] != "h1" || flat["nodeClusterName"] != "a" {
		t.Errorf("flat = %v", flat)
	}
	diff := DiffParameters(a, b)
	want := []string{
		"~ change templateParameters.clusterInstanceParameters.nodes[0].hostName: h1 -> h2",
		"+ set templateParameters.description: new",
		"~ change templateParameters.nodeClusterName: a -> b",
	}
	if strings.Join(diff, "|") != strings.Join(want, "|") {
		t.Errorf("diff = %v", diff)
	}
	if d := DiffParameters(a, a); len(d) != 0 {
		t.Errorf("same = %v", d)
	}
	if d := DiffParameters(map[string]any{"x": "1"}, nil); len(d) != 1 || !strings.HasPrefix(d[0], "- remove") {
		t.Errorf("removed = %v", d)
	}
}

func TestImmutableWarnings(t *testing.T) {
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	if w := ImmutableWarnings(pr, []string{"~ change templateParameters.clusterInstanceParameters.clusterName: a -> b"}); len(w) != 0 {
		t.Errorf("not rendered yet: %v", w)
	}
	rendered := provisioningRequest(prUUID, PhaseFulfilled)
	_ = unstructured.SetNestedField(rendered.Object, []any{map[string]any{"type": "ClusterInstanceRendered", "status": "True"}}, "status", "conditions")
	w := ImmutableWarnings(rendered, []string{
		"~ change templateParameters.clusterInstanceParameters.clusterName: a -> b",
		"~ change templateParameters.nodeClusterName: a -> b",
	})
	if len(w) != 1 || !strings.Contains(w[0], "cluster instance parameters are fixed") {
		t.Errorf("warnings = %v", w)
	}
	if w := ImmutableWarnings(rendered, nil); w != nil {
		t.Errorf("no diff = %v", w)
	}
}

// A request with no templateParameters yet gets exactly what was given.
func TestMergePatchIntoNothing(t *testing.T) {
	got := mergePatch(nil, map[string]any{"a": map[string]any{"b": "1", "gone": nil}})
	if diff := DiffParameters(nil, got); strings.Join(diff, "|") != "+ set templateParameters.a.b: 1" {
		t.Errorf("diff = %v", diff)
	}
}

func TestUpdateProvisionMerges(t *testing.T) {
	ctx := context.Background()
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	if err := unstructured.SetNestedMap(pr.Object, map[string]any{
		"nodeClusterName": "a",
		"oCloudSiteId":    "site",
		"extra":           map[string]any{"keep": "1", "drop": "2"},
	}, "spec", "templateParameters"); err != nil {
		t.Fatal(err)
	}
	ct := clusterTemplate("True", nil)
	if err := unstructured.SetNestedMap(ct.Object, map[string]any{"type": "object", "properties": map[string]any{
		"nodeClusterName": map[string]any{"type": "string"},
	}}, "spec", "templateParameterSchema"); err != nil {
		t.Fatal(err)
	}
	c := kubetest.Clients(nil, pr, ct)

	diff, _, action, err := UpdateProvision(ctx, c.Dyn, prUUID, map[string]any{"nodeClusterName": "b"}, true)
	if err != nil || action != "would update" || strings.Join(diff, "|") != "~ change templateParameters.nodeClusterName: a -> b" {
		t.Errorf("partial = %v %q %v", diff, action, err)
	}
	diff, _, _, err = UpdateProvision(ctx, c.Dyn, prUUID, map[string]any{"extra": map[string]any{"drop": nil}}, true)
	if err != nil || strings.Join(diff, "|") != "- remove templateParameters.extra.drop (was 2)" {
		t.Errorf("null = %v %v", diff, err)
	}
	if _, _, action, err := UpdateProvision(ctx, c.Dyn, prUUID, map[string]any{"oCloudSiteId": "site"}, false); err != nil || action != "unchanged" {
		t.Errorf("no-op = %q %v", action, err)
	}

	for _, dryRun := range []bool{true, false} {
		if _, _, _, err := UpdateProvision(ctx, c.Dyn, prUUID, map[string]any{"nodeClusterName": 3}, dryRun); err == nil ||
			!strings.Contains(err.Error(), "schema") {
			t.Errorf("dryRun=%v schema violation: %v", dryRun, err)
		}
	}
	got, _ := c.Dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, prUUID, metav1.GetOptions{})
	if str(got, "spec", "templateParameters", "nodeClusterName") != "a" {
		t.Error("a refused update wrote")
	}

	if _, _, _, err := UpdateProvision(ctx, kubetest.Clients(nil, pr).Dyn, prUUID, map[string]any{"nodeClusterName": "b"}, true); err == nil ||
		!strings.Contains(err.Error(), "no ClusterTemplate") {
		t.Errorf("no template: %v", err)
	}
}

func TestUpdateProvision(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil, provisioningRequest(prUUID, PhaseFulfilled), clusterTemplate("True", nil))
	params := map[string]any{"nodeClusterName": "new", "replicas": int64(2)}

	diff, _, action, err := UpdateProvision(ctx, c.Dyn, prUUID, params, true)
	if err != nil || action != "would update" || len(diff) == 0 {
		t.Fatalf("dry run = %v %q %v", diff, action, err)
	}
	pr, _ := c.Dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, prUUID, metav1.GetOptions{})
	if str(pr, "spec", "templateParameters", "nodeClusterName") == "new" {
		t.Error("dry run wrote")
	}

	diff, _, action, err = UpdateProvision(ctx, c.Dyn, prUUID, params, false)
	if err != nil || action != "updated" {
		t.Fatalf("update = %v %q %v", diff, action, err)
	}
	pr, _ = c.Dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, prUUID, metav1.GetOptions{})
	if str(pr, "spec", "templateParameters", "nodeClusterName") != "new" {
		t.Errorf("params = %v", pr.Object["spec"])
	}
	if _, _, action, err := UpdateProvision(ctx, c.Dyn, prUUID, params, false); err != nil || action != "unchanged" {
		t.Errorf("unchanged = %q %v", action, err)
	}
	if _, _, _, err := UpdateProvision(ctx, c.Dyn, "absent", params, false); err == nil {
		t.Error("absent: expected an error")
	}

	d := c.Dyn.(*dynfake.FakeDynamicClient)
	d.PrependReactor("patch", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("denied")
	})
	if _, _, _, err := UpdateProvision(ctx, c.Dyn, prUUID, map[string]any{"x": "y"}, false); err == nil {
		t.Error("patch error: expected an error")
	}
}

func TestUpgradeProvision(t *testing.T) {
	ctx := context.Background()
	ct := clusterTemplate("True", nil)                // example v1
	pr := provisioningRequest(prUUID, PhaseFulfilled) // template example v1
	c := kubetest.Clients(nil, pr, ct)

	diff, action, err := UpgradeProvision(ctx, c.Dyn, prUUID, "v1", true)
	if err != nil || action != "unchanged" || diff != nil {
		t.Errorf("same version = %v %q %v", diff, action, err)
	}
	if _, _, err := UpgradeProvision(ctx, c.Dyn, prUUID, "v9", true); err == nil || !strings.Contains(err.Error(), "no ClusterTemplate") {
		t.Errorf("missing: %v", err)
	}
	unvalidated := clusterTemplate("False", nil)
	unvalidated.SetName("example.v2")
	_ = unstructured.SetNestedField(unvalidated.Object, "v2", "spec", "version")
	c2 := kubetest.Clients(nil, pr, ct, unvalidated)
	if _, _, err := UpgradeProvision(ctx, c2.Dyn, prUUID, "v2", true); err == nil || !strings.Contains(err.Error(), "not validated") {
		t.Errorf("unvalidated: %v", err)
	}

	v2 := clusterTemplate("True", nil)
	v2.SetName("example.v2")
	_ = unstructured.SetNestedField(v2.Object, "v2", "spec", "version")
	c3 := kubetest.Clients(nil, pr, ct, v2)
	diff, action, err = UpgradeProvision(ctx, c3.Dyn, prUUID, "v2", true)
	if err != nil || action != "would update" || len(diff) != 1 || !strings.Contains(diff[0], "v1 -> v2") {
		t.Fatalf("dry run = %v %q %v", diff, action, err)
	}
	if _, action, err = UpgradeProvision(ctx, c3.Dyn, prUUID, "v2", false); err != nil || action != "updated" {
		t.Fatalf("upgrade = %q %v", action, err)
	}
	got, _ := c3.Dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, prUUID, metav1.GetOptions{})
	if str(got, "spec", "templateVersion") != "v2" {
		t.Errorf("version = %q", str(got, "spec", "templateVersion"))
	}
	if _, _, err := UpgradeProvision(ctx, c3.Dyn, "absent", "v2", true); err == nil {
		t.Error("absent request: expected an error")
	}
}

func TestChangeHardwareProfile(t *testing.T) {
	ctx := context.Background()
	profile := hwProfileObj("p1")
	an := allocatedObj("node-a", prUUID, "pool", "host-a")
	_ = unstructured.SetNestedField(an.Object, "controller", "spec", "groupName")
	worker := allocatedObj("node-w", prUUID, "pool", "host-w")
	_ = unstructured.SetNestedField(worker.Object, "worker", "spec", "groupName")
	c := kubetest.Clients(nil, profile, an, worker)
	c.Dyn.(*dynfake.FakeDynamicClient).PrependReactor("list", "allocatednodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return false, nil, nil
	})

	diff, nodes, action, err := ChangeHardwareProfile(ctx, c, prUUID, "controller", "p1", true)
	if err != nil || action != "would update" || len(diff) != 1 || !strings.Contains(diff[0], "node-a") {
		t.Fatalf("dry run = %v %q %v", diff, action, err)
	}
	// The watch looks the nodes up by namespace and name.
	if len(nodes) != 1 || nodes[0].Namespace == "" || nodes[0].Name == "" {
		t.Errorf("nodes = %v", nodes)
	}
	if _, _, action, err := ChangeHardwareProfile(ctx, c, prUUID, "controller", "p1", false); err != nil || action != "updated" {
		t.Fatalf("update = %q %v", action, err)
	}
	got, _ := c.Dyn.Resource(kube.GVRAllocatedNode).Namespace("oran-o2ims").Get(ctx, "node-a", metav1.GetOptions{})
	if str(got, "spec", "hwProfile") != "p1" {
		t.Errorf("hwProfile = %q", str(got, "spec", "hwProfile"))
	}
	if _, _, action, err := ChangeHardwareProfile(ctx, c, prUUID, "controller", "p1", false); err != nil || action != "unchanged" {
		t.Errorf("unchanged = %q %v", action, err)
	}
	if _, _, _, err := ChangeHardwareProfile(ctx, c, prUUID, "absent", "p1", true); err == nil || !strings.Contains(err.Error(), "no nodes in group") {
		t.Errorf("no group: %v", err)
	}
	if _, _, _, err := ChangeHardwareProfile(ctx, c, prUUID, "controller", "absent", true); err == nil || !strings.Contains(err.Error(), "no HardwareProfile") {
		t.Errorf("no profile: %v", err)
	}
	failing := kubetest.Clients(nil, profile)
	breakList(t, failing, "allocatednodes")
	if _, _, _, err := ChangeHardwareProfile(ctx, failing, prUUID, "controller", "p1", true); err == nil {
		t.Error("list error: expected an error")
	}

	// A node that cannot be read, and a patch that fails.
	broken := kubetest.Clients(nil, profile, an2Obj())
	bd := broken.Dyn.(*dynfake.FakeDynamicClient)
	bd.PrependReactor("get", "allocatednodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "allocatednodes"}, "", nil)
	})
	if _, _, _, err := ChangeHardwareProfile(ctx, broken, prUUID, "controller", "p1", true); err == nil {
		t.Error("get error: expected an error")
	}
	deny := kubetest.Clients(nil, profile, an2Obj())
	dd := deny.Dyn.(*dynfake.FakeDynamicClient)
	dd.PrependReactor("patch", "allocatednodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("denied")
	})
	if _, _, _, err := ChangeHardwareProfile(ctx, deny, prUUID, "controller", "p1", false); err == nil {
		t.Error("patch error: expected an error")
	}
}

func an2Obj() *unstructured.Unstructured {
	an := allocatedObj("node-a", prUUID, "pool", "host-a")
	_ = unstructured.SetNestedField(an.Object, "controller", "spec", "groupName")
	return an
}

func TestWaitRequest(t *testing.T) {
	ctx := context.Background()
	state := func(generation, observed int64, phase Phase) *unstructured.Unstructured {
		u := kubetest.Obj("v1", "X", "", "x", map[string]any{"status": map[string]any{
			"observedGeneration": observed,
			"provisioningStatus": map[string]any{"provisioningPhase": string(phase), "provisioningDetails": "details"},
		}})
		u.SetGeneration(generation)
		return u
	}
	wait := func(timeout time.Duration, states ...*unstructured.Unstructured) ([]string, error) {
		var n atomic.Int32
		var lines []string
		err := WaitRequest(ctx, func(context.Context) (*unstructured.Unstructured, error) {
			return states[min(int(n.Add(1))-1, len(states)-1)], nil
		}, "request", time.Millisecond, timeout, func(l string) { lines = append(lines, l) })
		return lines, err
	}

	// The old fulfilled status does not count until the change is observed.
	lines, err := wait(time.Second, state(2, 1, PhaseFulfilled), state(2, 2, "progressing"), state(2, 2, PhaseFulfilled))
	if err != nil || len(lines) != 3 {
		t.Errorf("fulfilled = %v, %v", lines, err)
	}
	if _, err := wait(20*time.Millisecond, state(2, 1, PhaseFailed)); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("stale failure: %v", err)
	}
	if _, err := wait(time.Second, state(2, 2, PhaseFailed)); err == nil || !strings.Contains(err.Error(), "request failed: details") {
		t.Errorf("failed: %v", err)
	}
	if err := WaitRequest(ctx, func(context.Context) (*unstructured.Unstructured, error) { return nil, errors.New("boom") },
		"request", time.Millisecond, time.Second, func(string) {}); err == nil {
		t.Error("get error: expected an error")
	}
}

func TestWaitCondition(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	after := now.Add(-time.Minute)
	seq := func(conditions ...map[string]any) func(context.Context) (*unstructured.Unstructured, error) {
		var n atomic.Int32
		return func(context.Context) (*unstructured.Unstructured, error) {
			i := min(int(n.Add(1))-1, len(conditions)-1)
			u := kubetest.Obj("v1", "X", "", "x", nil)
			_ = unstructured.SetNestedField(u.Object, []any{conditions[i]}, "status", "conditions")
			return u, nil
		}
	}
	cond := func(status, reason string, at time.Time) map[string]any {
		return map[string]any{"type": "UpgradeCompleted", "status": status, "reason": reason,
			"message": reason + " message", "lastTransitionTime": at.Format(time.RFC3339)}
	}
	var lines []string
	report := func(l string) { lines = append(lines, l) }

	// In progress, then completed.
	c, err := WaitCondition(ctx, seq(cond("False", "Progressing", after), cond("True", "Completed", now)),
		"upgrade", "UpgradeCompleted", after, time.Millisecond, time.Second, report)
	if err != nil || c.Status != "True" || len(lines) != 2 {
		t.Errorf("completed = %+v, %v, %v", c, lines, err)
	}
	// A stale True (before the change) is not the answer.
	_, err = WaitCondition(ctx, seq(cond("True", "Completed", after.Add(-time.Hour))),
		"upgrade", "UpgradeCompleted", after, time.Millisecond, 20*time.Millisecond, report)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("stale = %v", err)
	}
	// Failed ends the wait.
	_, err = WaitCondition(ctx, seq(cond("False", "Failed", now)), "upgrade", "UpgradeCompleted", after,
		time.Millisecond, time.Second, report)
	if err == nil || !strings.Contains(err.Error(), "upgrade failed") {
		t.Errorf("failed = %v", err)
	}
	// A condition without a timestamp is never an answer.
	noTime := cond("True", "Completed", now)
	delete(noTime, "lastTransitionTime")
	_, err = WaitCondition(ctx, seq(noTime), "upgrade", "UpgradeCompleted", after, time.Millisecond, 20*time.Millisecond, report)
	if err == nil {
		t.Error("no timestamp: expected an error")
	}
	// The getter can fail.
	if _, err := WaitCondition(ctx, func(context.Context) (*unstructured.Unstructured, error) {
		return nil, errors.New("boom")
	}, "upgrade", "UpgradeCompleted", after, time.Millisecond, time.Second, report); err == nil {
		t.Error("getter: expected an error")
	}
}

func TestConditionTransitions(t *testing.T) {
	u := provisioningRequest(prUUID, PhaseFulfilled)
	_ = unstructured.SetNestedField(u.Object, []any{
		map[string]any{"type": "A", "status": "True", "lastTransitionTime": "2026-01-02T03:04:05Z"},
		map[string]any{"type": "B", "status": "True", "lastTransitionTime": "not a time"},
		"garbage",
	}, "status", "conditions")
	got := ConditionTransitions(u)
	if got["A"].Year() != 2026 || len(got) != 1 {
		t.Errorf("transitions = %v", got)
	}
}

func TestProvisionGetter(t *testing.T) {
	c := kubetest.Clients(nil, provisioningRequest(prUUID, PhaseFulfilled))
	if u, err := ProvisionGetter(c.Dyn, prUUID)(context.Background()); err != nil || u.GetName() != prUUID {
		t.Errorf("getter = %v, %v", u, err)
	}
	an := an2Obj()
	c2 := kubetest.Clients(nil, an)
	if u, err := NodeGetter(c2.Dyn, "oran-o2ims", "node-a")(context.Background()); err != nil || u.GetName() != "node-a" {
		t.Errorf("node getter = %v, %v", u, err)
	}
}

func TestDay2PatchErrors(t *testing.T) {
	ctx := context.Background()
	deny := func(c *kube.Clients, resource string) {
		d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
		if !ok {
			t.Fatal("unexpected dynamic client")
		}
		d.PrependReactor("patch", resource, func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("denied")
		})
	}

	c := kubetest.Clients(nil, provisioningRequest(prUUID, PhaseFulfilled), clusterTemplate("True", nil))
	deny(c, "provisioningrequests")
	if _, _, _, err := UpdateProvision(ctx, c.Dyn, prUUID, map[string]any{"x": "y"}, false); err == nil {
		t.Error("update patch: expected an error")
	}
	v2 := clusterTemplate("True", nil)
	v2.SetName("example.v2")
	_ = unstructured.SetNestedField(v2.Object, "v2", "spec", "version")
	c2 := kubetest.Clients(nil, provisioningRequest(prUUID, PhaseFulfilled), v2)
	deny(c2, "provisioningrequests")
	if _, _, err := UpgradeProvision(ctx, c2.Dyn, prUUID, "v2", false); err == nil {
		t.Error("upgrade patch: expected an error")
	}
	an := an2Obj()
	c3 := kubetest.Clients(nil, hwProfileObj("p1"), an)
	deny(c3, "allocatednodes")
	if _, _, _, err := ChangeHardwareProfile(ctx, c3, prUUID, "controller", "p1", false); err == nil {
		t.Error("node patch: expected an error")
	}
}
