package cmd

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func availableHost() runtime.Object {
	return kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "pool", "host-a", map[string]any{
		"status": map[string]any{"provisioning": map[string]any{"state": "available"}},
	})
}

func TestProvisionDelete(t *testing.T) {
	c := kubetest.Clients(nil, append(provisionedObjects("fulfilled"), availableHost())...)
	useClients(t, c)
	ctx := context.Background()

	if _, err := run(t, "provision", "delete", testUUID); err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Errorf("no confirm: %v", err)
	}
	out := mustRun(t, "provision", "delete", testUUID, "--dry-run")
	if !strings.Contains(out, "would delete") || !strings.Contains(out, "would be released") || !strings.Contains(out, "host-a") {
		t.Errorf("dry run:\n%s", out)
	}
	if _, err := c.Dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, testUUID, metav1.GetOptions{}); err != nil {
		t.Fatalf("dry run deleted the request: %v", err)
	}

	out = mustRun(t, "provision", "delete", testUUID, "--confirm", "--wait", "--interval", "1ms", "--timeout", "5s")
	if !strings.Contains(out, "deleted") || !strings.Contains(out, "available") {
		t.Errorf("delete:\n%s", out)
	}
	if _, err := c.Dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, testUUID, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("request still there: %v", err)
	}

	// Gone now: deleting again fails cleanly.
	if _, err := run(t, "provision", "delete", testUUID, "--confirm"); err == nil {
		t.Error("absent: expected an error")
	}
}

func logPods() []runtime.Object {
	mk := func(ns, name, container string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: container}}},
		}
	}
	return []runtime.Object{
		mk("oran-o2ims", "oran-o2ims-controller-manager-abc", "manager"),
		mk("ocm", "oran-o2ims-controller-manager-def", "manager"),
	}
}

func TestProvisionLogs(t *testing.T) {
	// The fake log of every container is "fake logs"; a cluster named
	// "fake" makes every line match.
	objs := provisionedObjects("fulfilled")
	pr, ok := objs[0].(*unstructured.Unstructured)
	if !ok {
		t.Fatal("first object is not the request")
	}
	_ = unstructured.SetNestedField(pr.Object, "fake", "spec", "name")
	useClients(t, kubetest.Clients(logPods(), objs...))
	out := mustRun(t, "provision", "logs", "--since", "1h")
	if out != "oran-o2ims-controller-manager-abc/manager: fake logs\n" {
		t.Errorf("default namespace:\n%s", out)
	}

	// The detected O-Cloud Manager namespace is used.
	csv := kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "ocm", "o-cloud-manager.v4.22.3", map[string]any{
		"spec": map[string]any{"version": "4.22.3"}, "status": map[string]any{"phase": "Succeeded"},
	})
	useClients(t, kubetest.Clients(logPods(), append(objs, csv)...))
	if out := mustRun(t, "provision", "logs", testUUID); out != "oran-o2ims-controller-manager-def/manager: fake logs\n" {
		t.Errorf("detected namespace:\n%s", out)
	}

	useClients(t, kubetest.Clients(nil))
	for _, args := range [][]string{{"logs"}, {"logs", testUUID}} {
		if _, err := run(t, append([]string{"provision"}, args...)...); err == nil {
			t.Errorf("%v: expected an error", args)
		}
	}
}
