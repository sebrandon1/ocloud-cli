package ocloud

import (
	"context"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func narObj(name, cluster string, nodeNames []any) *unstructured.Unstructured {
	status := map[string]any{"conditions": []any{map[string]any{"type": "Provisioned", "status": "True", "reason": "Completed"}}}
	if nodeNames != nil {
		status["properties"] = map[string]any{"nodeNames": nodeNames}
	}
	return kubetest.Obj("clcm.openshift.io/v1alpha1", "NodeAllocationRequest", "oran-o2ims", name, map[string]any{
		"spec":   map[string]any{"clusterId": cluster, "site": cluster + "-site"},
		"status": status,
	})
}

func allocatedObj(name, nar, ns, id string) *unstructured.Unstructured {
	return kubetest.Obj("clcm.openshift.io/v1alpha1", "AllocatedNode", "oran-o2ims", name, map[string]any{
		"spec": map[string]any{"nodeAllocationRequest": nar, "groupName": "controller", "hwMgrNodeNs": ns, "hwMgrNodeId": id},
		"status": map[string]any{
			"conditions": []any{map[string]any{"type": "Provisioned", "status": "True", "message": "done"}},
			"bmc":        map[string]any{"address": "idrac://192.0.2.1"},
		},
	})
}

func TestListNARs(t *testing.T) {
	ctx := context.Background()
	objs := []runtime.Object{
		narObj("n1", "c1", []any{"from-status"}),
		narObj("n2", "c2", nil),
		allocatedObj("node-b", "n2", "pool", "host-b"),
		allocatedObj("node-a", "n2", "", ""),
	}
	nars, err := ListNARs(ctx, kubetest.Clients(nil, objs...).Dyn)
	if err != nil || len(nars) != 2 {
		t.Fatalf("nars = %+v, %v", nars, err)
	}
	if nars[0].Name != "n1" || nars[0].ClusterID != "c1" || nars[0].Site != "c1-site" ||
		len(nars[0].Nodes) != 1 || nars[0].Nodes[0] != "from-status" || nars[0].Provisioned != "True" {
		t.Errorf("n1 = %+v", nars[0])
	}
	if len(nars[1].Nodes) != 2 || nars[1].Nodes[0] != "node-a" || nars[1].Nodes[1] != "node-b" {
		t.Errorf("n2 nodes = %v", nars[1].Nodes)
	}

	if _, err := ListNARs(ctx, failingList(t, "nodeallocationrequests")); err == nil {
		t.Error("list error: expected an error")
	}
	if _, err := ListNARs(ctx, failingList(t, "allocatednodes")); err == nil {
		t.Error("node list error: expected an error")
	}
}

func TestGetNAR(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil, narObj("n1", "c1", nil), allocatedObj("node-a", "n1", "pool", "host-a"))
	nar, err := GetNAR(ctx, c.Dyn, "n1")
	if err != nil || nar.Name != "n1" || len(nar.Conditions) != 1 || len(nar.Nodes) != 1 {
		t.Errorf("nar = %+v, %v", nar, err)
	}
	if _, err := GetNAR(ctx, c.Dyn, "absent"); err == nil || !strings.Contains(err.Error(), "no NodeAllocationRequest") {
		t.Errorf("absent: %v", err)
	}
	if _, err := GetNAR(ctx, failingList(t, "nodeallocationrequests"), "n1"); err == nil {
		t.Error("list error: expected an error")
	}
	if _, err := GetNAR(ctx, failingList(t, "allocatednodes", narObj("n1", "c1", nil)), "n1"); err == nil {
		t.Error("node list error: expected an error")
	}
}

func TestListAllocatedNodes(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil, allocatedObj("node-a", "n1", "pool", "host-a"), allocatedObj("node-b", "n2", "", ""))
	all, err := ListAllocatedNodes(ctx, c.Dyn, "")
	if err != nil || len(all) != 2 {
		t.Fatalf("all = %+v, %v", all, err)
	}
	if all[0].Name != "node-a" || all[0].BMH != "pool/host-a" || all[0].BMCAddress != "idrac://192.0.2.1" ||
		all[0].Provisioned != "True" || all[0].Message != "done" || all[0].Group != "controller" {
		t.Errorf("node-a = %+v", all[0])
	}
	if all[1].BMH != "" {
		t.Errorf("node-b BMH = %q", all[1].BMH)
	}
	filtered, err := ListAllocatedNodes(ctx, c.Dyn, "n2")
	if err != nil || len(filtered) != 1 || filtered[0].Name != "node-b" {
		t.Errorf("filtered = %+v, %v", filtered, err)
	}
	if _, err := ListAllocatedNodes(ctx, failingList(t, "allocatednodes"), ""); err == nil {
		t.Error("list error: expected an error")
	}
}

func TestAllocatedNodeHostnameFromRequest(t *testing.T) {
	ctx := context.Background()
	pr := kubetest.Obj("clcm.openshift.io/v1alpha1", "ProvisioningRequest", "", "n1", map[string]any{
		"status": map[string]any{"extensions": map[string]any{"allocatedNodeHostMap": map[string]any{
			"node-a": "a.example.com", "node-b": "ignored.example.com",
		}}},
	})
	reported := allocatedObj("node-b", "n1", "pool", "host-b")
	if err := unstructured.SetNestedField(reported.Object, "b.example.com", "status", "hostname"); err != nil {
		t.Fatal(err)
	}
	c := kubetest.Clients(nil, pr, allocatedObj("node-a", "n1", "pool", "host-a"), reported, allocatedObj("node-c", "gone", "", ""))

	all, err := ListAllocatedNodes(ctx, c.Dyn, "")
	if err != nil || len(all) != 3 {
		t.Fatalf("all = %+v, %v", all, err)
	}
	for i, want := range []string{"a.example.com", "b.example.com", ""} {
		if all[i].Hostname != want {
			t.Errorf("%s hostname = %q, want %q", all[i].Name, all[i].Hostname, want)
		}
	}
	node, _, err := GetAllocatedNode(ctx, c.Dyn, "node-a")
	if err != nil || node.Hostname != "a.example.com" {
		t.Errorf("node = %+v, %v", node, err)
	}

	// Unreadable requests leave the hostname empty rather than failing.
	broken := failingList(t, "provisioningrequests", allocatedObj("node-a", "n1", "pool", "host-a"))
	if all, err := ListAllocatedNodes(ctx, broken, ""); err != nil || len(all) != 1 || all[0].Hostname != "" {
		t.Errorf("broken list: %+v, %v", all, err)
	}
}

func TestGetAllocatedNode(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil, allocatedObj("node-a", "n1", "pool", "host-a"))
	node, conds, err := GetAllocatedNode(ctx, c.Dyn, "node-a")
	if err != nil || node.Name != "node-a" || len(conds) != 1 {
		t.Errorf("node = %+v, conds = %+v, err = %v", node, conds, err)
	}
	if _, _, err := GetAllocatedNode(ctx, c.Dyn, "absent"); err == nil || !strings.Contains(err.Error(), "no AllocatedNode") {
		t.Errorf("absent: %v", err)
	}
	if _, _, err := GetAllocatedNode(ctx, failingList(t, "allocatednodes"), "node-a"); err == nil {
		t.Error("list error: expected an error")
	}
	_ = kube.GVRAllocatedNode
}
