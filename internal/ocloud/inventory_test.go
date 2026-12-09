package ocloud

import (
	"context"
	"strings"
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

func invObj(name string) *unstructured.Unstructured {
	return kubetest.Obj("ocloud.openshift.io/v1alpha1", "Inventory", "oran-o2ims", name, map[string]any{
		"spec": map[string]any{
			"cloudID": "cloud-1",
			"smo": map[string]any{
				"url":   "https://smo.example.com",
				"oauth": map[string]any{"url": "https://oauth.example.com", "clientSecretName": "smo-client"},
			},
			"ingress":              map[string]any{"ingressHost": "o2ims.apps.example.com"},
			"caBundleName":         "o2ims-custom-ca-certs",
			"resourceServerConfig": map[string]any{"enabled": true},
			"alarmServerConfig":    map[string]any{},
		},
		"status": map[string]any{"conditions": []any{
			map[string]any{"type": "ResourceServerAvailable", "status": "True", "reason": "MinimumReplicasAvailable"},
			map[string]any{"type": "SmoRegistrationCompleted", "status": "False", "reason": "SmoRegistrationSuccessful"},
		}},
	})
}

func TestFindInventory(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil, invObj("b"), invObj("a"))
	inv, err := FindInventory(ctx, c.Dyn, "oran-o2ims", "")
	if err != nil || inv.GetName() != "a" {
		t.Errorf("inv = %v, %v", inv, err)
	}
	if inv, err := FindInventory(ctx, c.Dyn, "oran-o2ims", "b"); err != nil || inv.GetName() != "b" {
		t.Errorf("by name = %v, %v", inv, err)
	}
	if _, err := FindInventory(ctx, c.Dyn, "oran-o2ims", "absent"); err == nil {
		t.Error("absent: expected an error")
	}
	if _, err := FindInventory(ctx, kubetest.Clients(nil).Dyn, "oran-o2ims", ""); err == nil ||
		!strings.Contains(err.Error(), "no Inventory") {
		t.Errorf("none: %v", err)
	}
	if _, err := FindInventory(ctx, failingList(t, "inventories"), "oran-o2ims", ""); err == nil {
		t.Error("list error: expected an error")
	}

	// A cluster-scoped Inventory is found when -n is wrong.
	clusterScoped := invObj("default")
	clusterScoped.SetNamespace("")
	c2 := kubetest.Clients(nil, clusterScoped)
	inv, err = FindInventory(ctx, c2.Dyn, "oran-o2ims", "default")
	if err != nil || inv.GetName() != "default" {
		t.Errorf("cluster-scoped = %v, %v", inv, err)
	}
}

func TestReportInventory(t *testing.T) {
	r := ReportInventory(invObj("default"))
	if r.Name != "default" || r.CloudID != "cloud-1" || r.SMOURL != "https://smo.example.com" ||
		r.OAuthURL != "https://oauth.example.com" || r.OAuthClientSecret != "smo-client" ||
		r.IngressHost != "o2ims.apps.example.com" || r.CABundleName != "o2ims-custom-ca-certs" {
		t.Errorf("report = %+v", r)
	}
	if strings.Join(r.Servers, ",") != "resourceServerConfig,alarmServerConfig" {
		t.Errorf("servers = %v", r.Servers)
	}
	if !r.Ready || r.Reason != "SMO not registered" || len(r.Conditions) != 2 {
		t.Errorf("readiness = %v %q", r.Ready, r.Reason)
	}
	if r.Spec == nil {
		t.Error("spec missing")
	}
	// Conditions that are not objects are skipped, not fatal.
	garbage := invObj("default")
	_ = unstructured.SetNestedSlice(garbage.Object, []any{"not-a-map"}, "status", "conditions")
	if len(ReportInventory(garbage).Conditions) != 0 {
		t.Error("garbage condition kept")
	}
}

func strptr(s string) *string { return &s }

func TestInventoryChanges(t *testing.T) {
	inv := invObj("default")
	empty := InventoryChanges{}
	if !empty.IsEmpty() {
		t.Error("expected empty")
	}
	if _, _, err := SetInventory(context.Background(), kubetest.Clients(nil).Dyn, inv, empty, true); err == nil {
		t.Error("empty changes: expected an error")
	}

	all := InventoryChanges{SMOURL: strptr("https://new"), OAuthClientSecret: strptr("new-client"),
		CABundleName: strptr("new-ca"), IngressHost: strptr("new.example.com")}
	diff := DiffChanges(inv, all)
	want := []string{
		"~ change spec.smo.url: https://smo.example.com -> https://new",
		"~ change spec.smo.oauth.clientSecretName: smo-client -> new-client",
		"~ change spec.caBundleName: o2ims-custom-ca-certs -> new-ca",
		"~ change spec.ingress.ingressHost: o2ims.apps.example.com -> new.example.com",
	}
	if strings.Join(diff, "|") != strings.Join(want, "|") {
		t.Errorf("diff = %v", diff)
	}
	// A new value on an unset field is an addition.
	fresh := InventoryChanges{SMOURL: strptr("https://first")}
	if d := DiffChanges(kubetest.Obj("v1", "Inventory", "ns", "x", nil), fresh); d[0] != "+ set spec.smo.url: https://first" {
		t.Errorf("fresh diff = %v", d)
	}
	// cloudID is set at the top of the spec and patched alone.
	cloud := InventoryChanges{CloudID: strptr("14bd0876-5d7a-417c-a6c0-63edd6a180e1")}
	if cloud.IsEmpty() {
		t.Error("a cloudID change is not empty")
	}
	if d := DiffChanges(inv, cloud); len(d) != 1 || d[0] != "~ change spec.cloudID: cloud-1 -> 14bd0876-5d7a-417c-a6c0-63edd6a180e1" {
		t.Errorf("cloudID diff = %v", d)
	}
	if p := cloud.patch()["spec"].(map[string]any); len(p) != 1 || p["cloudID"] != *cloud.CloudID {
		t.Errorf("cloudID patch = %v", p)
	}
	// The same value is no change.
	same := InventoryChanges{SMOURL: strptr("https://smo.example.com"), CABundleName: strptr("o2ims-custom-ca-certs")}
	if d := DiffChanges(inv, same); len(d) != 0 {
		t.Errorf("same = %v", d)
	}
}

func TestSetInventory(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil, invObj("default"))
	changes := InventoryChanges{SMOURL: strptr("https://new"), CABundleName: strptr("new-ca")}

	diff, action, err := SetInventory(ctx, c.Dyn, invObj("default"), changes, true)
	if err != nil || action != "would update" || len(diff) != 2 {
		t.Errorf("dry run = %v %q %v", diff, action, err)
	}
	cur, err := c.Dyn.Resource(kube.GVRInventory).Namespace("oran-o2ims").Get(ctx, "default", metav1.GetOptions{})
	if err != nil || str(cur, "spec", "smo", "url") != "https://smo.example.com" {
		t.Errorf("dry run wrote: %v %v", cur, err)
	}

	diff, action, err = SetInventory(ctx, c.Dyn, cur, changes, false)
	if err != nil || action != "updated" || len(diff) != 2 {
		t.Fatalf("set = %v %q %v", diff, action, err)
	}
	cur, _ = c.Dyn.Resource(kube.GVRInventory).Namespace("oran-o2ims").Get(ctx, "default", metav1.GetOptions{})
	spec, _, _ := unstructured.NestedMap(cur.Object, "spec")
	smo, _ := spec["smo"].(map[string]any)
	if smo["url"] != "https://new" || spec["caBundleName"] != "new-ca" {
		t.Errorf("spec = %v", spec)
	}
	// Fields not in the patch survive a merge patch.
	if oauth, _ := smo["oauth"].(map[string]any); oauth["clientSecretName"] != "smo-client" {
		t.Errorf("oauth = %v", smo["oauth"])
	}
	if _, action, err := SetInventory(ctx, c.Dyn, cur, InventoryChanges{SMOURL: strptr("https://new")}, false); err != nil || action != "unchanged" {
		t.Errorf("unchanged = %q %v", action, err)
	}

	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	// Each field can be patched on its own.
	if _, _, err := SetInventory(ctx, c.Dyn, cur, InventoryChanges{OAuthClientSecret: strptr("other")}, false); err != nil {
		t.Errorf("oauth: %v", err)
	}

	d.PrependReactor("patch", "inventories", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "inventories"}, "", nil)
	})
	if _, _, err := SetInventory(ctx, c.Dyn, cur, InventoryChanges{IngressHost: strptr("x.example.com")}, false); err == nil {
		t.Error("patch error: expected an error")
	}

	// The namespaced patch misses, so it falls back to the cluster-scoped
	// one, which still finds a namespaced Inventory.
	c3 := kubetest.Clients(nil, invObj("default"))
	d3, ok := c3.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	current, err := FindInventory(ctx, c3.Dyn, "oran-o2ims", "default")
	if err != nil {
		t.Fatal(err)
	}
	d3.PrependReactor("patch", "inventories", func(action k8stesting.Action) (bool, runtime.Object, error) {
		a, ok := action.(k8stesting.PatchAction)
		if !ok || a.GetNamespace() == "" {
			// The cluster-scoped fallback answers with the object itself.
			return true, current, nil
		}
		return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "inventories"}, "default")
	})
	if _, action, err := SetInventory(ctx, c3.Dyn, current, InventoryChanges{SMOURL: strptr("https://x")}, false); err != nil || action != "updated" {
		t.Errorf("fallback = %q %v", action, err)
	}
}

func TestWaitInventoryReady(t *testing.T) {
	ctx := context.Background()
	ready := kubetest.Clients(nil, invObj("default")).Dyn
	var lines []string
	r, err := WaitInventoryReady(ctx, ready, "oran-o2ims", "", time.Millisecond, time.Second, func(l string) { lines = append(lines, l) })
	if err != nil || !r.Ready || len(lines) != 1 {
		t.Errorf("r = %+v, lines = %v, err = %v", r, lines, err)
	}

	notReady := invObj("default")
	_ = unstructured.SetNestedSlice(notReady.Object, []any{}, "status", "conditions")
	_ = unstructured.SetNestedField(notReady.Object, "spec", "smo", "url")
	_, err = WaitInventoryReady(ctx, kubetest.Clients(nil, notReady).Dyn, "oran-o2ims", "", time.Millisecond, 20*time.Millisecond, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Errorf("timeout: %v", err)
	}
	if _, err := WaitInventoryReady(ctx, kubetest.Clients(nil).Dyn, "oran-o2ims", "", time.Millisecond, time.Second, func(string) {}); err == nil {
		t.Error("absent: expected an error")
	}
}
