package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

// inventoryHub is an O-Cloud Manager hub with one Inventory.
func inventoryHub() *kube.Clients {
	inv := kubetest.Obj("ocloud.openshift.io/v1alpha1", "Inventory", "oran-o2ims", "default", map[string]any{
		"spec": map[string]any{
			"smo":                  map[string]any{"url": "https://smo.example.com"},
			"caBundleName":         "old-ca",
			"resourceServerConfig": map[string]any{"enabled": true},
		},
		"status": map[string]any{"conditions": []any{
			map[string]any{"type": "ResourceServerAvailable", "status": "True", "reason": "MinimumReplicasAvailable"},
		}},
	})
	csv := kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "oran-o2ims", "o-cloud-manager.v4.22.3", map[string]any{
		"spec": map[string]any{"version": "4.22.3"}, "status": map[string]any{"phase": "Succeeded"},
	})
	return kubetest.Clients(nil, inv, csv)
}

func TestHubInventoryShow(t *testing.T) {
	useClients(t, inventoryHub())
	out := mustRun(t, "hub", "inventory", "show")
	for _, want := range []string{"Inventory default (oran-o2ims)", "smo:         https://smo.example.com", "caBundle:    old-ca", "servers:     resourceServerConfig", "ready:"} {
		if !strings.Contains(out, want) {
			t.Errorf("show missing %q:\n%s", want, out)
		}
	}
	var r ocloud.InventoryReport
	if err := json.Unmarshal([]byte(mustRun(t, "hub", "inventory", "show", "-o", "json")), &r); err != nil || r.Name != "default" {
		t.Errorf("json = %+v, %v", r, err)
	}
	if out := mustRun(t, "hub", "inventory", "show", "-o", "yaml"); !strings.Contains(out, "smoURL: https://smo.example.com") {
		t.Errorf("yaml:\n%s", out)
	}
	if _, err := run(t, "hub", "inventory", "show", "--name", "absent"); err == nil {
		t.Error("absent: expected an error")
	}
}

func TestHubInventorySet(t *testing.T) {
	c := inventoryHub()
	useClients(t, c)
	ctx := context.Background()

	out := mustRun(t, "hub", "inventory", "set", "--dry-run", "--smo-url", "https://new", "--ca-bundle-configmap", "new-ca")
	if !strings.Contains(out, "~ change spec.smo.url") || !strings.Contains(out, "~ change spec.caBundleName") {
		t.Errorf("diff:\n%s", out)
	}
	inv, err := c.Dyn.Resource(kube.GVRInventory).Namespace("oran-o2ims").Get(ctx, "default", metav1.GetOptions{})
	if err != nil || ocloud.ReportInventory(inv).SMOURL != "https://smo.example.com" {
		t.Fatalf("dry run wrote: %v %v", inv, err)
	}

	mustRun(t, "hub", "inventory", "set", "--smo-url", "https://new")
	inv, _ = c.Dyn.Resource(kube.GVRInventory).Namespace("oran-o2ims").Get(ctx, "default", metav1.GetOptions{})
	if got := ocloud.ReportInventory(inv).SMOURL; got != "https://new" {
		t.Errorf("smo = %q", got)
	}

	if out := mustRun(t, "hub", "inventory", "set", "--smo-url", "https://new"); strings.Contains(out, "~") ||
		!strings.Contains(out, "unchanged") {
		t.Errorf("unchanged: want an unchanged row and no diff:\n%s", out)
	}
	out = mustRun(t, "hub", "inventory", "set", "--smo-url", "https://newer", "--dry-run", "-o", "json")
	if !strings.Contains(out, `"action": "would update"`) || !strings.Contains(out, "https://newer") {
		t.Errorf("json dry run:\n%s", out)
	}
	if _, err := run(t, "hub", "inventory", "set"); err == nil || !strings.Contains(err.Error(), "no changes") {
		t.Errorf("no changes: %v", err)
	}

	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("patch", "inventories", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("denied")
	})
	if _, err := run(t, "hub", "inventory", "set", "--ingress-host", "x.example.com"); err == nil {
		t.Error("patch error: expected an error")
	}
}

func TestHubInventoryWait(t *testing.T) {
	useClients(t, inventoryHub())
	out := mustRun(t, "hub", "inventory", "wait-ready", "--timeout", "5s", "--interval", "1ms")
	if !strings.Contains(out, "ready: true") {
		t.Errorf("wait:\n%s", out)
	}

	notReady := kubetest.Obj("ocloud.openshift.io/v1alpha1", "Inventory", "oran-o2ims", "default", map[string]any{
		"status": map[string]any{"conditions": []any{}},
	})
	c := kubetest.Clients(nil, notReady)
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("get", "inventories", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, notReady, nil
	})
	useClients(t, c)
	if _, err := run(t, "hub", "inventory", "wait-ready", "--timeout", "20ms", "--interval", "1ms"); err == nil ||
		!strings.Contains(err.Error(), "not ready") {
		t.Errorf("timeout: %v", err)
	}
}

func TestHubInventoryClientErrors(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no hub") }
	t.Cleanup(func() { newClients = prev })
	for _, args := range [][]string{
		{"hub", "inventory", "show"},
		{"hub", "inventory", "set", "--smo-url", "x"},
		{"hub", "inventory", "wait-ready"},
		{"hub", "inventory", "show", "-n", "oran-o2ims"},
		{"hub", "inventory", "set", "--smo-url", "x", "-n", "oran-o2ims"},
		{"hub", "inventory", "wait-ready", "-n", "oran-o2ims"},
	} {
		if _, err := run(t, args...); err == nil || !strings.Contains(err.Error(), "no hub") {
			t.Errorf("%v: err = %v", args, err)
		}
	}
}

// explicit namespace skips detection
func TestHubInventoryNamespace(t *testing.T) {
	useClients(t, inventoryHub())
	if out := mustRun(t, "hub", "inventory", "show", "-n", "oran-o2ims", "--name", "default"); !strings.Contains(out, "Inventory default") {
		t.Errorf("show:\n%s", out)
	}
}

func TestHubInventoryErrors(t *testing.T) {
	useClients(t, inventoryHub())
	for _, args := range [][]string{
		{"hub", "inventory", "show", "--name", "absent"},
		{"hub", "inventory", "set", "--name", "absent", "--smo-url", "x"},
		{"hub", "inventory", "wait-ready", "--name", "absent"},
	} {
		if _, err := run(t, args...); err == nil {
			t.Errorf("%v: expected an error", args)
		}
	}
}
