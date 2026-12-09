package ocloud

import (
	"context"
	"strings"
	"testing"

	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	kfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

func prereqCSV(name, v string) runtime.Object {
	return kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "openshift-operators", name,
		map[string]any{"spec": map[string]any{"version": v}, "status": map[string]any{"phase": "Succeeded"}})
}

func overrides(apiVersion, kind, name, component string, enabled bool) runtime.Object {
	return kubetest.Obj(apiVersion, kind, "open-cluster-management", name, map[string]any{
		"spec": map[string]any{"overrides": map[string]any{"components": []any{
			map[string]any{"name": component, "enabled": enabled},
		}}},
	})
}

func checkStatuses(checks []Check) string {
	var out []string
	for _, c := range checks {
		out = append(out, c.Name+"="+string(c.Status))
	}
	return strings.Join(out, ",")
}

func TestCheckPrerequisites(t *testing.T) {
	ctx := context.Background()
	class := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "standard",
		Annotations: map[string]string{annoDefaultClass: "true"}}}
	good := kubetest.Clients([]runtime.Object{class},
		prereqCSV("advanced-cluster-management.v2.15.0", "2.15.0"),
		prereqCSV("openshift-gitops-operator.v1.13.3", "1.13.3"),
		prereqCSV("topology-aware-lifecycle-manager.v4.22.1", "4.22.1"),
		overrides("operator.open-cluster-management.io/v1", "MultiClusterHub", "hub", "siteconfig", true),
		overrides("multicluster.openshift.io/v1", "MultiClusterEngine", "engine", "managedserviceaccount", true),
	)
	for _, c := range checkPrerequisites(ctx, good, version.Profiles["5.1"]) {
		if c.Status != CheckOK {
			t.Errorf("%+v", c)
		}
	}
	if got := checkPrerequisites(ctx, good, version.Profiles["4.22"]); len(got) != 5 {
		t.Errorf("4.22 needs no ManagedServiceAccount: %s", checkStatuses(got))
	}

	bad := kubetest.Clients(nil,
		prereqCSV("advanced-cluster-management.v2.14.9", "2.14.9"),
		overrides("operator.open-cluster-management.io/v1", "MultiClusterHub", "hub", "siteconfig", false),
	)
	for _, c := range checkPrerequisites(ctx, bad, version.Profiles["5.1"]) {
		if c.Status != CheckFail {
			t.Errorf("%+v", c)
		}
	}
	if c := checkACM(ctx, kubetest.Clients(nil)); c.Status != CheckFail || !strings.Contains(c.Detail, "not installed") {
		t.Errorf("no ACM: %+v", c)
	}
}

func TestCheckPrerequisitesUnreadable(t *testing.T) {
	c := kubetest.Clients(nil)
	d, isDyn := c.Dyn.(*dynfake.FakeDynamicClient)
	k, isTyped := c.Kube.(*kfake.Clientset)
	if !isDyn || !isTyped {
		t.Fatal("unexpected clients")
	}
	deny := func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, context.DeadlineExceeded
	}
	d.PrependReactor("*", "*", deny)
	k.PrependReactor("*", "*", deny)
	for _, check := range checkPrerequisites(context.Background(), c, version.Profiles["5.1"]) {
		if check.Status != CheckWarn {
			t.Errorf("%+v", check)
		}
	}
}

func TestOlderThan(t *testing.T) {
	for v, want := range map[string]bool{"2.14.0": true, "v1.9": true, "2.15.0": false, "2.17.5": false, "3.0": false, "": false, "x.y": false} {
		if got := olderThan(v, minACM); got != want {
			t.Errorf("olderThan(%q) = %v", v, got)
		}
	}
}
