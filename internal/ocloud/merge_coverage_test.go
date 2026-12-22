package ocloud

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func TestCheckpointRestoreReadErrors(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		remove func(*kube.Clients, *Checkpoint)
	}{
		{"clustertemplate", func(c *kube.Clients, cp *Checkpoint) {
			_ = c.Dyn.Resource(kube.GVRClusterTemplate).Namespace(cp.ClusterTemplate.Namespace).Delete(ctx, cp.ClusterTemplate.Name, metav1.DeleteOptions{})
		}},
		{"configmap", func(c *kube.Clients, cp *Checkpoint) {
			cm := cp.ConfigMaps[0]
			_ = c.Dyn.Resource(kube.GVRConfigMap).Namespace(cm.Namespace).Delete(ctx, cm.Name, metav1.DeleteOptions{})
		}},
		{"request", func(c *kube.Clients, cp *Checkpoint) {
			_ = c.Dyn.Resource(kube.GVRProvisioningRequest).Delete(ctx, cp.ProvisioningRequest.Name, metav1.DeleteOptions{})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clients, _ := checkpointHub(t, PhaseFulfilled)
			cp, _, err := CreateCheckpoint(ctx, clients.Dyn, prUUID, CheckpointOptions{Dir: t.TempDir()}, nil)
			if err != nil {
				t.Fatal(err)
			}
			tc.remove(clients, cp)
			if err := restoreCheckpoint(ctx, clients.Dyn, cp); err == nil {
				t.Error("restore with missing object succeeded")
			}
		})
	}
}

func TestCheckpointRestorePatchErrors(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		resource string
		mutate   func(*kube.Clients, *Checkpoint)
	}{
		{"clustertemplate", "clustertemplates", func(c *kube.Clients, cp *Checkpoint) {
			ct, _ := c.Dyn.Resource(kube.GVRClusterTemplate).Namespace(cp.ClusterTemplate.Namespace).Get(ctx, cp.ClusterTemplate.Name, metav1.GetOptions{})
			ct.Object["spec"].(map[string]any)["release"] = "9.9.9"
			_, _ = c.Dyn.Resource(kube.GVRClusterTemplate).Namespace(ct.GetNamespace()).Update(ctx, ct, metav1.UpdateOptions{})
		}},
		{"configmap", "configmaps", func(c *kube.Clients, cp *Checkpoint) {
			cm := cp.ConfigMaps[0]
			live, _ := c.Dyn.Resource(kube.GVRConfigMap).Namespace(cm.Namespace).Get(ctx, cm.Name, metav1.GetOptions{})
			live.Object["data"] = map[string]any{"changed": "true"}
			_, _ = c.Dyn.Resource(kube.GVRConfigMap).Namespace(cm.Namespace).Update(ctx, live, metav1.UpdateOptions{})
		}},
		{"request", "provisioningrequests", func(c *kube.Clients, cp *Checkpoint) {
			pr, _ := c.Dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, cp.ProvisioningRequest.Name, metav1.GetOptions{})
			params := nestedMap(pr.Object, "spec", "templateParameters")
			params["nodeClusterName"] = "changed"
			_, _ = c.Dyn.Resource(kube.GVRProvisioningRequest).Update(ctx, pr, metav1.UpdateOptions{})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clients, _ := checkpointHub(t, PhaseFulfilled)
			cp, _, err := CreateCheckpoint(ctx, clients.Dyn, prUUID, CheckpointOptions{Dir: t.TempDir()}, nil)
			if err != nil {
				t.Fatal(err)
			}
			tc.mutate(clients, cp)
			fake := clients.Dyn.(*dynfake.FakeDynamicClient)
			fake.PrependReactor("patch", tc.resource, func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, errors.New("patch failed")
			})
			if err := restoreCheckpoint(ctx, clients.Dyn, cp); err == nil {
				t.Error("patch failure not reported")
			}
		})
	}
}

func TestConfigMapDiffAddRemove(t *testing.T) {
	cm := kubetest.Obj("v1", "ConfigMap", "ns", "cm", map[string]any{
		"data": map[string]any{"live": "1"},
	})
	saved := CheckpointConfigMap{Namespace: "ns", Name: "cm", Data: map[string]string{"saved": "2"}}
	entries := configMapDiffEntries(cm, saved)
	var removed, created bool
	for _, entry := range entries {
		if entry.Path == "data.live" && entry.Action == PlanRemove {
			created = true
		}
		if entry.Path == "data.saved" && entry.Action == PlanCreate {
			removed = true
		}
	}
	if !created || !removed {
		t.Errorf("entries = %+v", entries)
	}
}

func TestDriftCollectionErrors(t *testing.T) {
	ctx := context.Background()
	clients := kubetest.Clients(nil)
	result := CollectLocalDrift(ctx, clients.Dyn, "missing", nil, nil)
	if len(result.CollectionErrors) == 0 {
		t.Error("missing request not reported")
	}
	report := NewDriftReport(map[string]DriftResult{"a": {CollectionErrors: []string{"boom"}}})
	if report.ExitCode() != 1 {
		t.Errorf("exit = %d", report.ExitCode())
	}

	// Hardware and infrastructure list failures are findings, not panics.
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	if err := unstructuredSetNested(pr, []any{map[string]any{"name": "controller", "hwProfile": "p1"}}, "spec", "templateParameters", "hwMgmtParameters", "nodeGroupData"); err != nil {
		t.Fatal(err)
	}
	fake := kubetest.Clients(nil, pr)
	dyn := fake.Dyn.(*dynfake.FakeDynamicClient)
	dyn.PrependReactor("list", "allocatednodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("list failed")
	})
	result = CollectLocalDrift(ctx, fake.Dyn, prUUID, nil, nil)
	if len(result.Findings) == 0 {
		t.Error("allocated node list failure not reported")
	}
}

func unstructuredSetNested(u *unstructured.Unstructured, value any, fields ...string) error {
	return unstructured.SetNestedField(u.Object, value, fields...)
}
