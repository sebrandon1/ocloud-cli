package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

const testUUID = "11111111-2222-3333-4444-555555555555"

const provisionValuesYAML = `name: example
templateName: example
templateVersion: v1
templateParameters:
  nodeClusterName: example
`

func writeProvisionValues(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "pr-values.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func condTrue(condType string) map[string]any {
	return map[string]any{"type": condType, "status": "True", "reason": "Completed", "message": condType + " ok"}
}

// provisionedObjects is request testUUID with every object it creates.
func provisionedObjects(phase string) []runtime.Object {
	pr := kubetest.Obj("clcm.openshift.io/v1alpha1", "ProvisioningRequest", "", testUUID, map[string]any{
		"spec": map[string]any{"name": "example", "templateName": "example", "templateVersion": "v1"},
		"status": map[string]any{
			"conditions": []any{condTrue("ClusterProvisioned")},
			"extensions": map[string]any{
				"allocatedNodeHostMap": map[string]any{"node-a": "a.example.com"},
				"clusterDetails":       map[string]any{"ztpStatus": "ZTP Done"},
			},
			"provisioningStatus": map[string]any{
				"provisioningPhase": phase, "provisioningDetails": "it is " + phase, "updateTime": "2026-01-01T00:00:00Z",
				"provisionedResources": map[string]any{"oCloudNodeClusterId": "nc-1"},
			},
		},
	})
	ag := kubetest.Obj("agent-install.openshift.io/v1beta1", "Agent", "pool", "agent-1", map[string]any{
		"spec":   map[string]any{"hostname": "a.example.com"},
		"status": map[string]any{"debugInfo": map[string]any{"state": "installed"}, "progress": map[string]any{"currentStage": "Done"}},
	})
	ag.SetLabels(map[string]string{"agent-install.openshift.io/clusterdeployment-namespace": "example"})
	mc := kubetest.Obj("cluster.open-cluster-management.io/v1", "ManagedCluster", "", "example", map[string]any{
		"status": map[string]any{"conditions": []any{condTrue("ManagedClusterConditionAvailable"), condTrue("ManagedClusterJoined")}},
	})
	mc.SetLabels(map[string]string{"clustertemplates.clcm.openshift.io/templateId": "tmpl-1"})
	return []runtime.Object{
		pr, ag, mc,
		kubetest.Obj("clcm.openshift.io/v1alpha1", "NodeAllocationRequest", "oran-o2ims", testUUID, map[string]any{
			"status": map[string]any{"conditions": []any{condTrue("Provisioned")}},
		}),
		kubetest.Obj("clcm.openshift.io/v1alpha1", "AllocatedNode", "oran-o2ims", "node-a", map[string]any{
			"spec": map[string]any{"nodeAllocationRequest": testUUID, "groupName": "controller", "hwMgrNodeNs": "pool", "hwMgrNodeId": "host-a"},
		}),
		kubetest.Obj("siteconfig.open-cluster-management.io/v1alpha1", "ClusterInstance", "example", "example", map[string]any{
			"status": map[string]any{"conditions": []any{condTrue("Provisioned")}},
		}),
		kubetest.Obj("extensions.hive.openshift.io/v1beta1", "AgentClusterInstall", "example", "example", map[string]any{
			"status": map[string]any{
				"debugInfo": map[string]any{"state": "adding-hosts", "stateInfo": "Cluster is installed"},
				"progress":  map[string]any{"totalPercentage": int64(100)},
			},
		}),
	}
}

func TestProvisionCreate(t *testing.T) {
	c := templateHub(true)
	useClients(t, c)
	values := writeProvisionValues(t, provisionValuesYAML)
	statePath := filepath.Join(filepath.Dir(values), ".ocloud", "state.yaml")

	out := mustRun(t, "provision", "create", "-f", values, "--dry-run")
	if !strings.Contains(out, "would create") {
		t.Errorf("dry run:\n%s", out)
	}
	if _, err := os.Stat(statePath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("dry run wrote state: %v", err)
	}

	out = mustRun(t, "provision", "create", "-f", values)
	if !strings.Contains(out, "created") {
		t.Errorf("create:\n%s", out)
	}
	info, err := os.Stat(statePath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("state file: %v %v", info, err)
	}
	state, err := loadProvisionState(statePath)
	if err != nil || state.Requests["example"] == "" {
		t.Fatalf("state = %+v, %v", state, err)
	}
	id := state.Requests["example"]
	if _, err := c.Dyn.Resource(kube.GVRProvisioningRequest).Get(context.Background(), id, metav1.GetOptions{}); err != nil {
		t.Errorf("request %s not on the hub: %v", id, err)
	}

	// Re-running finds the request and changes nothing.
	if out := mustRun(t, "provision", "create", "-f", values, "-o", "json"); !strings.Contains(out, `"unchanged"`) {
		t.Errorf("rerun:\n%s", out)
	}

	// After the request is deleted, the saved UUID is reused.
	if err := c.Dyn.Resource(kube.GVRProvisioningRequest).Delete(context.Background(), id, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	mustRun(t, "provision", "create", "-f", values)
	if _, err := c.Dyn.Resource(kube.GVRProvisioningRequest).Get(context.Background(), id, metav1.GetOptions{}); err != nil {
		t.Errorf("saved UUID not reused: %v", err)
	}
}

func TestProvisionCreateErrors(t *testing.T) {
	useClients(t, templateHub(true))
	good := writeProvisionValues(t, provisionValuesYAML)
	dir := t.TempDir()
	stateDir := filepath.Join(dir, "state.yaml")
	if err := os.Mkdir(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	badState := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(badState, []byte("requests: ["), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := map[string][]string{
		"bad values":        {"-f", writeProvisionValues(t, "name: x\n")},
		"schema mismatch":   {"-f", writeProvisionValues(t, strings.Replace(provisionValuesYAML, "nodeClusterName: example", "other: 1", 1))},
		"unreadable state":  {"-f", good, "--state", badState},
		"state is a dir":    {"-f", good, "--state", stateDir},
		"state dir blocked": {"-f", good, "--state", filepath.Join(blocker, "state.yaml")},
		"uuid conflict":     {"-f", writeProvisionValues(t, "uuid: 99999999-2222-3333-4444-555555555555\n"+provisionValuesYAML)},
	}
	// The conflict case needs an existing request for the cluster.
	c := templateHub(true)
	_, _ = c.Dyn.Resource(kube.GVRProvisioningRequest).Create(context.Background(),
		ocloud.ProvisionObject(testUUID, &ocloud.ProvisionValues{Name: "example", TemplateName: "example", TemplateVersion: "v1",
			TemplateParameters: map[string]any{"nodeClusterName": "other"}}), metav1.CreateOptions{})
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			if name == "uuid conflict" {
				useClients(t, c)
			}
			if _, err := run(t, append([]string{"provision", "create"}, args...)...); err == nil {
				t.Error("expected an error")
			}
		})
	}

	// An existing request with a different spec is refused.
	useClients(t, c)
	if _, err := run(t, "provision", "create", "-f", good); err == nil || !strings.Contains(err.Error(), "different spec") {
		t.Errorf("different spec: %v", err)
	}
}

func TestProvisionList(t *testing.T) {
	useClients(t, kubetest.Clients(nil, provisionedObjects("fulfilled")...))
	out := mustRun(t, "provision", "list")
	if !strings.Contains(out, testUUID) || !strings.Contains(out, "example.v1") || !strings.Contains(out, "fulfilled") {
		t.Errorf("list:\n%s", out)
	}
	var prs []ocloud.ProvisionSummary
	if err := json.Unmarshal([]byte(mustRun(t, "provision", "list", "-o", "json")), &prs); err != nil || len(prs) != 1 {
		t.Errorf("json = %+v, %v", prs, err)
	}
	if out := mustRun(t, "provision", "list", "-o", "yaml"); !strings.Contains(out, "phase: fulfilled") {
		t.Errorf("yaml:\n%s", out)
	}
	useClients(t, kubetest.Clients(nil))
	if out := mustRun(t, "provision", "list"); !strings.Contains(out, "(none)") {
		t.Errorf("empty:\n%s", out)
	}
}

func TestProvisionStatus(t *testing.T) {
	useClients(t, kubetest.Clients(nil, provisionedObjects("fulfilled")...))
	out := mustRun(t, "provision", "status")
	for _, want := range []string{
		"ProvisioningRequest " + testUUID, "phase:    fulfilled (it is fulfilled)", "ztp:      ZTP Done", "node cluster: nc-1",
		"ClusterProvisioned", "pool/host-a", "a.example.com", "Node allocation request:", "Cluster instance:",
		"Install: adding-hosts, 100% (Cluster is installed)", "agent-1", "installed",
		"Managed cluster: available=True joined=True templateId=tmpl-1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status missing %q:\n%s", want, out)
		}
	}
	var s ocloud.ProvisionStatus
	if err := json.Unmarshal([]byte(mustRun(t, "provision", "status", testUUID, "-o", "json")), &s); err != nil || s.Install == nil || s.UUID != testUUID {
		t.Errorf("json = %+v, %v", s, err)
	}
	if out := mustRun(t, "provision", "status", testUUID, "-o", "yaml"); !strings.Contains(out, "ztpStatus: ZTP Done") {
		t.Errorf("yaml:\n%s", out)
	}
}

func TestProvisionStatusMinimal(t *testing.T) {
	// A fresh request: no install, nodes or managed cluster yet, and a read
	// error that shows up as a warning.
	pr := kubetest.Obj("clcm.openshift.io/v1alpha1", "ProvisioningRequest", "", testUUID, map[string]any{
		"spec": map[string]any{"name": "example", "templateName": "example", "templateVersion": "v1"},
	})
	c := kubetest.Clients(nil, pr)
	failList(t, c, "agents")
	useClients(t, c)
	out := mustRun(t, "provision", "status", testUUID)
	if !strings.Contains(out, "phase:    - (-)") || strings.Contains(out, "Install:") || strings.Contains(out, "Managed cluster") ||
		!strings.Contains(out, "warning: agents: boom") {
		t.Errorf("minimal:\n%s", out)
	}
}

func TestProvisionStatusImportFailed(t *testing.T) {
	objs := provisionedObjects("progressing")
	for _, o := range objs {
		u, ok := o.(*unstructured.Unstructured)
		if !ok || u.GetKind() != "ManagedCluster" {
			continue
		}
		_ = unstructured.SetNestedSlice(u.Object, []any{
			condTrue("ManagedClusterConditionAvailable"),
			map[string]any{
				"type": "ManagedClusterImportSucceeded", "status": "False", "reason": "ManagedClusterImportFailed",
				"message": "failed to apply manifest: dial tcp 192.0.2.32:6443: i/o timeout",
			},
		}, "status", "conditions")
	}
	useClients(t, kubetest.Clients(nil, objs...))
	out := mustRun(t, "provision", "status")
	for _, want := range []string{
		"import:    False",
		"reason:    failed to apply manifest: dial tcp 192.0.2.32:6443: i/o timeout",
		"next step: the hub cannot reach the spoke API at 192.0.2.32:6443",
		"ocloud lab dns-check",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("status missing %q:\n%s", want, out)
		}
	}
}

func TestProvisionStatusWatch(t *testing.T) {
	useClients(t, kubetest.Clients(nil, provisionedObjects("fulfilled")...))
	if out := mustRun(t, "provision", "status", testUUID, "--watch", "--interval", "1ms"); !strings.Contains(out, "ProvisioningRequest "+testUUID) {
		t.Errorf("watch:\n%s", out)
	}

	useClients(t, kubetest.Clients(nil, provisionedObjects("failed")...))
	out, err := run(t, "provision", "status", testUUID, "-w", "--interval", "1ms", "--grace", "0s")
	if err == nil || !strings.Contains(err.Error(), "failed") || !strings.Contains(out, "it is failed") {
		t.Errorf("failed: out=%s err=%v", out, err)
	}

	useClients(t, kubetest.Clients(nil, provisionedObjects("progressing")...))
	start := time.Now()
	if _, err := run(t, "provision", "status", testUUID, "-w", "--interval", "1ms", "--timeout", "20ms"); err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("timeout: %v", err)
	}

	useClients(t, kubetest.Clients(nil))
	if _, err := run(t, "provision", "status", testUUID, "-w"); err == nil {
		t.Error("absent: expected an error")
	}
}

func TestProvisionStatusPick(t *testing.T) {
	two := append(provisionedObjects("fulfilled"), kubetest.Obj("clcm.openshift.io/v1alpha1", "ProvisioningRequest", "", "other", nil))
	useClients(t, kubetest.Clients(nil, two...))
	if _, err := run(t, "provision", "status"); err == nil || !strings.Contains(err.Error(), "has 2 ProvisioningRequests") {
		t.Errorf("two: %v", err)
	}
	if _, err := run(t, "provision", "status", "absent"); err == nil {
		t.Error("absent: expected an error")
	}
	listFails := kubetest.Clients(nil)
	failList(t, listFails, "provisioningrequests")
	useClients(t, listFails)
	for _, args := range [][]string{{"status"}, {"list"}} {
		if _, err := run(t, append([]string{"provision"}, args...)...); err == nil {
			t.Errorf("%v: expected an error", args)
		}
	}
}

func TestProvisionClientErrors(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no hub") }
	t.Cleanup(func() { newClients = prev })
	values := writeProvisionValues(t, provisionValuesYAML)
	for _, args := range [][]string{{"create", "-f", values}, {"list"}, {"status"}, {"delete", testUUID, "--confirm"}, {"logs"}} {
		if _, err := run(t, append([]string{"provision"}, args...)...); err == nil || !strings.Contains(err.Error(), "no hub") {
			t.Errorf("%v: err = %v", args, err)
		}
	}
}

func TestErrWriter(t *testing.T) {
	w := &errWriter{w: &failingWriter{}}
	w.printf("x")
	w.printf("y")
	w.section("t", table{[]string{"A"}, [][]string{{"a"}}})
	if w.err == nil {
		t.Error("expected the first write error to stick")
	}
	cmd := NewRootCommand("test")
	cmd.SetOut(&failingWriter{})
	if err := printProvisionStatus(cmd, &ocloud.ProvisionStatus{}); err == nil {
		t.Error("printProvisionStatus: expected an error")
	}
}

// failList makes every list of resource on c fail.
func failList(t *testing.T, c *kube.Clients, resource string) {
	t.Helper()
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("list", resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom")
	})
}

func TestProvisionStateSaveErrors(t *testing.T) {
	ro := filepath.Join(t.TempDir(), "ro")
	if err := os.Mkdir(ro, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ro, 0o700) })
	st := &provisionState{Requests: map[string]string{"a": "b"}}
	if err := st.save(filepath.Join(ro, "sub", "state.yaml")); err == nil || !strings.Contains(err.Error(), "creating") {
		t.Errorf("mkdir: %v", err)
	}
	if err := st.save(filepath.Join(ro, "state.yaml")); err == nil || !strings.Contains(err.Error(), "writing") {
		t.Errorf("write: %v", err)
	}

	// create reports the save failure after the request exists.
	useClients(t, templateHub(true))
	values := writeProvisionValues(t, provisionValuesYAML)
	if _, err := run(t, "provision", "create", "-f", values, "--state", filepath.Join(ro, "state.yaml")); err == nil {
		t.Error("create with unwritable state: expected an error")
	}
}
