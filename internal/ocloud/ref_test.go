package ocloud

import (
	"context"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func TestFindByRef(t *testing.T) {
	ctx := context.Background()
	bmh := func(ns, name string) *unstructured.Unstructured {
		return kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", ns, name, nil)
	}
	c := kubetest.Clients(nil, bmh("pool-a", "only"), bmh("pool-a", "twin"), bmh("pool-b", "twin"))
	find := func(ref string) (string, error) {
		u, err := FindByRef(ctx, c.Dyn, kube.GVRBareMetalHost, "BareMetalHost", ref)
		if err != nil {
			return "", err
		}
		return u.GetNamespace() + "/" + u.GetName(), nil
	}
	for ref, want := range map[string]string{"only": "pool-a/only", "pool-a/only": "pool-a/only", "pool-b/twin": "pool-b/twin"} {
		if got, err := find(ref); err != nil || got != want {
			t.Errorf("%s: got %q, %v", ref, got, err)
		}
	}
	for ref, want := range map[string]string{
		"twin":        "exists in several namespaces (pool-a/twin, pool-b/twin): pass NAMESPACE/NAME",
		"nope":        "no BareMetalHost nope on the hub",
		"pool-b/only": "no BareMetalHost pool-b/only on the hub",
		"a/b/c":       "expected namespace/name",
	} {
		if _, err := find(ref); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", ref, err, want)
		}
	}

	breakGet(t, c, "baremetalhosts")
	if _, err := find("pool-a/only"); err == nil || !strings.Contains(err.Error(), "reading BareMetalHost pool-a/only") {
		t.Errorf("get error: %v", err)
	}
	breakList(t, c, "baremetalhosts")
	if _, err := find("only"); err == nil || !strings.Contains(err.Error(), "listing BareMetalHosts") {
		t.Errorf("list error: %v", err)
	}
}
