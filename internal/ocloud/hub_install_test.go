package ocloud

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func TestInstallOCM(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil)

	results, err := InstallOCM(ctx, c, InstallOptions{Namespace: "oran-o2ims"})
	if err != nil {
		t.Fatal(err)
	}
	kinds := []string{}
	for _, r := range results {
		kinds = append(kinds, r.Kind+"="+string(r.Action))
	}
	if got := strings.Join(kinds, ","); got != "Namespace=created,OperatorGroup=created,Subscription=created" {
		t.Errorf("results = %s", got)
	}

	// The objects are there with the catalog defaults.
	if _, err := c.Kube.CoreV1().Namespaces().Get(ctx, "oran-o2ims", metav1.GetOptions{}); err != nil {
		t.Errorf("namespace: %v", err)
	}
	sub, err := c.Dyn.Resource(kube.GVRSubscription).Namespace("oran-o2ims").
		Get(ctx, "o-cloud-manager", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("subscription: %v", err)
	}
	spec, _, _ := unstructured.NestedMap(sub.Object, "spec")
	if spec["channel"] != "stable" || spec["source"] != "redhat-operators" || spec["installPlanApproval"] != "Automatic" {
		t.Errorf("subscription spec = %v", spec)
	}

	// A rerun changes nothing.
	results, err = InstallOCM(ctx, c, InstallOptions{Namespace: "oran-o2ims"})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if r.Action != ActionUnchanged {
			t.Errorf("%s %s = %s, want unchanged", r.Kind, r.Name, r.Action)
		}
	}
}

func TestInstallOCMDryRun(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil)
	results, err := InstallOCM(ctx, c, InstallOptions{Namespace: "oran-o2ims", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if r.Action != ActionWouldCreate {
			t.Errorf("%s = %s, want would create", r.Kind, r.Action)
		}
	}
	if _, err := c.Kube.CoreV1().Namespaces().Get(ctx, "oran-o2ims", metav1.GetOptions{}); err == nil {
		t.Error("dry run created the namespace")
	}
	if _, err := c.Dyn.Resource(kube.GVRSubscription).Namespace("oran-o2ims").
		Get(ctx, "o-cloud-manager", metav1.GetOptions{}); err == nil {
		t.Error("dry run created the subscription")
	}
}

func TestInstallOCMRefusesForeignOperatorGroup(t *testing.T) {
	og := kubetest.Obj("operators.coreos.com/v1", "OperatorGroup", "oran-o2ims", "other",
		map[string]any{"spec": map[string]any{"targetNamespaces": []any{"some-namespace"}}})
	c := kubetest.Clients(nil, og)
	_, err := InstallOCM(context.Background(), c, InstallOptions{Namespace: "oran-o2ims"})
	if err == nil || !strings.Contains(err.Error(), "refusing to change it") {
		t.Errorf("err = %v", err)
	}
}

func TestInstallOCMRejectsApproval(t *testing.T) {
	_, err := InstallOCM(context.Background(), kubetest.Clients(nil), InstallOptions{
		Namespace: "oran-o2ims", Approval: "Sometimes",
	})
	if err == nil || !strings.Contains(err.Error(), "Automatic or Manual") {
		t.Errorf("err = %v", err)
	}
}

func TestWaitForOCM(t *testing.T) {
	csv := kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "oran-o2ims",
		"o-cloud-manager.v5.0.0", map[string]any{
			"spec":   map[string]any{"version": "5.0.0"},
			"status": map[string]any{"phase": "Succeeded"},
		})
	inv := kubetest.Obj("ocloud.openshift.io/v1alpha1", "Inventory", "oran-o2ims", "default",
		map[string]any{"status": map[string]any{"conditions": []any{
			map[string]any{"type": "Ready", "status": "True", "reason": "AllReady"},
		}}})
	c := kubetest.Clients(nil, csv, inv)

	comp, err := WaitForOCM(context.Background(), c.Dyn, "oran-o2ims", 10*time.Millisecond, 2*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !comp.Found || comp.Version != "5.0.0" {
		t.Errorf("component = %+v", comp)
	}
}

func TestWaitForOCMTimeout(t *testing.T) {
	c := kubetest.Clients(nil)
	_, err := WaitForOCM(context.Background(), c.Dyn, "oran-o2ims", 10*time.Millisecond, 50*time.Millisecond, nil)
	if err == nil || !strings.Contains(err.Error(), "Succeeded") {
		t.Errorf("err = %v", err)
	}
}
