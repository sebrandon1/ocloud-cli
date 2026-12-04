package cmd

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func narNodeHub() *kube.Clients {
	nar := kubetest.Obj("clcm.openshift.io/v1alpha1", "NodeAllocationRequest", "oran-o2ims", "req-1", map[string]any{
		"spec": map[string]any{"clusterId": "spoke", "site": "site-1"},
		"status": map[string]any{
			"conditions": []any{map[string]any{"type": "Provisioned", "status": "True", "reason": "Completed"}},
			"properties": map[string]any{"nodeNames": []any{"node-a"}},
		},
	})
	other := kubetest.Obj("clcm.openshift.io/v1alpha1", "NodeAllocationRequest", "oran-o2ims", "req-2", map[string]any{
		"spec": map[string]any{"clusterId": "other"},
	})
	node := kubetest.Obj("clcm.openshift.io/v1alpha1", "AllocatedNode", "oran-o2ims", "node-a", map[string]any{
		"spec": map[string]any{"nodeAllocationRequest": "req-1", "groupName": "controller", "hwMgrNodeNs": "pool", "hwMgrNodeId": "host-a"},
		"status": map[string]any{"conditions": []any{map[string]any{"type": "Provisioned", "status": "True", "message": "done"}},
			"bmc": map[string]any{"address": "idrac://user:pass@192.0.2.1"}},
	})
	return kubetest.Clients(nil, nar, other, node)
}

func TestNARList(t *testing.T) {
	useClients(t, narNodeHub())
	out := mustRun(t, "nar", "list")
	if !strings.Contains(out, "req-1") || !strings.Contains(out, "spoke") || !strings.Contains(out, "node-a") {
		t.Errorf("list:\n%s", out)
	}
	out = mustRun(t, "nar", "list", "--cluster", "spoke")
	if strings.Contains(out, "req-2") || !strings.Contains(out, "req-1") {
		t.Errorf("filtered:\n%s", out)
	}
	out = mustRun(t, "nar", "list", "--cluster", "absent")
	if !strings.Contains(out, "(none)") {
		t.Errorf("empty:\n%s", out)
	}
	var nars []ocloud.NARInfo
	if err := json.Unmarshal([]byte(mustRun(t, "nar", "list", "-o", "json")), &nars); err != nil || len(nars) != 2 {
		t.Errorf("json = %v, %v", nars, err)
	}
	if out := mustRun(t, "nar", "list", "-o", "yaml"); !strings.Contains(out, "name: req-1") {
		t.Errorf("yaml:\n%s", out)
	}
}

func TestNARShow(t *testing.T) {
	useClients(t, narNodeHub())
	out := mustRun(t, "nar", "show", "req-1")
	for _, want := range []string{"NodeAllocationRequest req-1", "cluster: spoke", "nodes:   node-a", "Provisioned"} {
		if !strings.Contains(out, want) {
			t.Errorf("show missing %q:\n%s", want, out)
		}
	}
	if out := mustRun(t, "nar", "show", "req-1", "-o", "json"); !strings.Contains(out, `"clusterId": "spoke"`) {
		t.Errorf("json:\n%s", out)
	}
	if out := mustRun(t, "nar", "show", "req-1", "-o", "yaml"); !strings.Contains(out, "provisioned: \"True\"") {
		t.Errorf("yaml:\n%s", out)
	}
	if _, err := run(t, "nar", "show", "absent"); err == nil {
		t.Error("absent: expected an error")
	}
}

func TestNodeList(t *testing.T) {
	useClients(t, narNodeHub())
	out := mustRun(t, "node", "list")
	if !strings.Contains(out, "node-a") || !strings.Contains(out, "pool/host-a") {
		t.Errorf("list:\n%s", out)
	}
	if out := mustRun(t, "node", "list", "--nar", "req-1"); !strings.Contains(out, "node-a") {
		t.Errorf("filtered:\n%s", out)
	}
	if out := mustRun(t, "node", "list", "--nar", "absent"); !strings.Contains(out, "(none)") {
		t.Errorf("empty:\n%s", out)
	}
	var nodes []ocloud.AllocatedNodeInfo
	if err := json.Unmarshal([]byte(mustRun(t, "node", "list", "-o", "json")), &nodes); err != nil || len(nodes) != 1 {
		t.Errorf("json = %v, %v", nodes, err)
	}
	if out := mustRun(t, "node", "list", "-o", "yaml"); !strings.Contains(out, "nodeAllocationRequest: req-1") {
		t.Errorf("yaml:\n%s", out)
	}
}

func TestNodeShow(t *testing.T) {
	useClients(t, narNodeHub())
	out := mustRun(t, "node", "show", "node-a")
	for _, want := range []string{"AllocatedNode node-a", "bmh:      pool/host-a", "provisioned: True (done)", "idrac://192.0.2.1"} {
		if !strings.Contains(out, want) {
			t.Errorf("show missing %q:\n%s", want, out)
		}
	}
	// Credentials embedded in the BMC address are never printed.
	if strings.Contains(out, "user:pass") {
		t.Errorf("leaked BMC credentials:\n%s", out)
	}
	if out := mustRun(t, "node", "show", "node-a", "-o", "json"); !strings.Contains(out, `"conditions"`) {
		t.Errorf("json:\n%s", out)
	}
	if out := mustRun(t, "node", "show", "node-a", "-o", "yaml"); !strings.Contains(out, "conditions:") {
		t.Errorf("yaml:\n%s", out)
	}
	if _, err := run(t, "node", "show", "absent"); err == nil {
		t.Error("absent: expected an error")
	}
}

func TestNARNodeClientErrors(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no hub") }
	t.Cleanup(func() { newClients = prev })
	for _, args := range [][]string{{"nar", "list"}, {"nar", "show", "x"}, {"node", "list"}, {"node", "show", "x"}} {
		if _, err := run(t, args...); err == nil || !strings.Contains(err.Error(), "no hub") {
			t.Errorf("%v: err = %v", args, err)
		}
	}
}

func TestNARNodeListErrors(t *testing.T) {
	for _, resource := range []string{"nodeallocationrequests", "allocatednodes"} {
		c := kubetest.Clients([]runtime.Object{})
		d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
		if !ok {
			t.Fatal("unexpected dynamic client")
		}
		d.PrependReactor("list", resource, func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("boom")
		})
		useClients(t, c)
		commands := [][]string{{"nar", "list"}}
		if resource == "allocatednodes" {
			commands = append(commands, []string{"node", "list"}, []string{"nar", "list"})
		}
		for _, args := range commands {
			if _, err := run(t, args...); err == nil {
				t.Errorf("%s / %v: expected an error", resource, args)
			}
		}
	}
}

func TestJoinOrDash(t *testing.T) {
	if joinOrDash(nil) != "" || joinOrDash([]string{"a"}) != "a" || joinOrDash([]string{"a", "b"}) != "a, b" {
		t.Errorf("joinOrDash = %q, %q, %q", joinOrDash(nil), joinOrDash([]string{"a"}), joinOrDash([]string{"a", "b"}))
	}
}
