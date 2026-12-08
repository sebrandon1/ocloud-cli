package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func writeParams(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "params.yaml")
	body := "templateParameters:\n  nodeClusterName: changed\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// day2Hub is the provisioned hub plus the profiling objects.
func day2Hub() *kube.Clients {
	return kubetest.Clients(nil, day2HubObjects()...)
}

func day2HubObjects() []runtime.Object {
	profile := kubetest.Obj("clcm.openshift.io/v1alpha1", "HardwareProfile", "oran-o2ims", "p1", nil)
	return append(provisionedObjects("fulfilled"), profile, templateObject())
}

func TestProvisionUpdate(t *testing.T) {
	c := day2Hub()
	useClients(t, c)
	file := writeParams(t)

	out := mustRun(t, "provision", "update", testUUID, "-f", file, "--dry-run")
	if !strings.Contains(out, "templateParameters.") {
		t.Errorf("diff:\n%s", out)
	}
	pr, _ := c.Dyn.Resource(kube.GVRProvisioningRequest).Get(context.Background(), testUUID, metav1.GetOptions{})
	if params, _, _ := unstructured.NestedMap(pr.Object, "spec", "templateParameters"); params["nodeClusterName"] == "changed" {
		t.Error("dry run wrote")
	}
	mustRun(t, "provision", "update", testUUID, "-f", file)
	pr, _ = c.Dyn.Resource(kube.GVRProvisioningRequest).Get(context.Background(), testUUID, metav1.GetOptions{})
	if params, _, _ := unstructured.NestedMap(pr.Object, "spec", "templateParameters"); params["nodeClusterName"] != "changed" {
		t.Errorf("params = %v", params)
	}

	if _, err := run(t, "provision", "update", testUUID, "-f", filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Error("absent file: expected an error")
	}
	if _, err := run(t, "provision", "update", testUUID, "-f", writeEmptyParams(t)); err == nil ||
		!strings.Contains(err.Error(), "templateParameters is required") {
		t.Errorf("no params: %v", err)
	}
	if _, err := run(t, "provision", "update", "absent", "-f", file); err == nil {
		t.Error("absent request: expected an error")
	}
}

func writeEmptyParams(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "empty.yaml")
	if err := os.WriteFile(p, []byte("name: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestProvisionUpgrade(t *testing.T) {
	// A validated v2 template beside the v1 one.
	v2 := kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "example", "example.v2", map[string]any{
		"spec": map[string]any{"name": "example", "version": "v2", "release": "4.22.2"},
		"status": map[string]any{"conditions": []any{map[string]any{
			"type": "ClusterTemplateValidated", "status": "True", "reason": "Completed",
		}}},
	})
	c := kubetest.Clients(nil, append(provisionedObjects("fulfilled"), v2, templateObject())...)
	useClients(t, c)

	out := mustRun(t, "provision", "upgrade", testUUID, "--template-version", "v2", "--dry-run")
	if !strings.Contains(out, "v1 -> v2") {
		t.Errorf("diff:\n%s", out)
	}
	mustRun(t, "provision", "upgrade", testUUID, "--template-version", "v2")
	pr, _ := c.Dyn.Resource(kube.GVRProvisioningRequest).Get(context.Background(), testUUID, metav1.GetOptions{})
	if v, _, _ := unstructured.NestedString(pr.Object, "spec", "templateVersion"); v != "v2" {
		t.Errorf("version = %q", v)
	}
	if _, err := run(t, "provision", "upgrade", testUUID, "--template-version", "v9", "--dry-run"); err == nil {
		t.Error("missing template: expected an error")
	}
}

// templateObject is the v1 template the provisioned request was built from.
func templateObject() runtime.Object {
	return kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "example", "example.v1", map[string]any{
		"spec": map[string]any{"name": "example", "version": "v1", "release": "4.22.1",
			"templateParameterSchema": map[string]any{"type": "object"}},
		"status": map[string]any{"conditions": []any{map[string]any{
			"type": "ClusterTemplateValidated", "status": "True", "reason": "Completed",
		}}},
	})
}

func TestProvisionHWProfileChange(t *testing.T) {
	c := day2Hub()
	useClients(t, c)
	out := mustRun(t, "provision", "hwprofile-change", testUUID, "--node-group", "controller", "--hwprofile", "p1", "--dry-run")
	if !strings.Contains(out, "spec.hwProfile of AllocatedNode node-a") {
		t.Errorf("diff:\n%s", out)
	}
	an, _ := c.Dyn.Resource(kube.GVRAllocatedNode).Namespace("oran-o2ims").Get(context.Background(), "node-a", metav1.GetOptions{})
	if v, _, _ := unstructured.NestedString(an.Object, "spec", "hwProfile"); v != "" {
		t.Errorf("dry run wrote %q", v)
	}
	mustRun(t, "provision", "hwprofile-change", testUUID, "--node-group", "controller", "--hwprofile", "p1")
	an, _ = c.Dyn.Resource(kube.GVRAllocatedNode).Namespace("oran-o2ims").Get(context.Background(), "node-a", metav1.GetOptions{})
	if v, _, _ := unstructured.NestedString(an.Object, "spec", "hwProfile"); v != "p1" {
		t.Errorf("hwProfile = %q", v)
	}
	if _, err := run(t, "provision", "hwprofile-change", testUUID, "--node-group", "worker", "--hwprofile", "p1"); err == nil {
		t.Error("no such group: expected an error")
	}
}

// transitionSequence makes the next gets of the request show the condition
// moving from Progressing to Completed (or Failed).
func transitionSequence(t *testing.T, c *kube.Clients, resource, condType, finalStatus, finalReason string) {
	t.Helper()
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	_ = ok
	var n atomic.Int32
	d.PrependReactor("get", resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		i := n.Add(1)
		var u *unstructured.Unstructured
		if resource == "provisioningrequests" {
			u = kubetest.Obj("clcm.openshift.io/v1alpha1", "ProvisioningRequest", "", testUUID, map[string]any{
				"spec": map[string]any{"name": "example", "templateName": "example", "templateVersion": "v1"},
			})
		} else {
			u = kubetest.Obj("clcm.openshift.io/v1alpha1", "AllocatedNode", "oran-o2ims", "node-a", map[string]any{
				"spec": map[string]any{"nodeAllocationRequest": testUUID, "groupName": "controller"},
			})
		}
		status, reason := "False", "Progressing"
		if i > 1 {
			status, reason = finalStatus, finalReason
		}
		_ = unstructured.SetNestedSlice(u.Object, []any{map[string]any{
			"type": condType, "status": status, "reason": reason, "message": "step",
			"lastTransitionTime": time.Now().Format(time.RFC3339),
		}}, "status", "conditions")
		return true, u, nil
	})
	_ = ok
}

// requestSequence makes gets of the request show the change as unobserved,
// then in the given phase.
func requestSequence(t *testing.T, c *kube.Clients, phase string) {
	t.Helper()
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	var n atomic.Int32
	d.PrependReactor("get", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		observed, now := int64(1), "fulfilled"
		if n.Add(1) > 1 {
			observed, now = 2, phase
		}
		u := kubetest.Obj("clcm.openshift.io/v1alpha1", "ProvisioningRequest", "", testUUID, map[string]any{
			"spec": map[string]any{"name": "example", "templateName": "example", "templateVersion": "v1"},
			"status": map[string]any{"observedGeneration": observed,
				"provisioningStatus": map[string]any{"provisioningPhase": now, "provisioningDetails": "details"}},
		})
		u.SetGeneration(2)
		return true, u, nil
	})
}

func v2Template() runtime.Object {
	return kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "example", "example.v2", map[string]any{
		"spec": map[string]any{"name": "example", "version": "v2"},
		"status": map[string]any{"conditions": []any{map[string]any{
			"type": "ClusterTemplateValidated", "status": "True", "reason": "Completed",
		}}},
	})
}

func TestProvisionDay2Watch(t *testing.T) {
	// A parameter update re-renders the ClusterInstance and finishes.
	c := kubetest.Clients(nil, append(provisionedObjects("fulfilled"), templateObject())...)
	useClients(t, c)
	requestSequence(t, c, "fulfilled")
	if out, err := run(t, "provision", "update", testUUID, "-f", writeParams(t), "--watch", "--timeout", "5s"); err != nil {
		t.Errorf("update watch: %v (%s)", err, out)
	}

	// An upgrade completes.
	c2 := kubetest.Clients(nil, append(provisionedObjects("fulfilled"), templateObject(), v2Template())...)
	useClients(t, c2)
	requestSequence(t, c2, "fulfilled")
	if out, err := run(t, "provision", "upgrade", testUUID, "--template-version", "v2", "--watch", "--timeout", "5s"); err != nil {
		t.Errorf("upgrade watch: %v (%s)", err, out)
	}

	// A failed upgrade exits non-zero.
	c3 := kubetest.Clients(nil, append(provisionedObjects("fulfilled"), templateObject(), v2Template())...)
	useClients(t, c3)
	requestSequence(t, c3, "failed")
	if _, err := run(t, "provision", "upgrade", testUUID, "--template-version", "v2", "--watch", "--timeout", "5s"); err == nil ||
		!strings.Contains(err.Error(), "failed") {
		t.Errorf("failed upgrade: %v", err)
	}
}

func TestProvisionHWProfileWatch(t *testing.T) {
	c := day2Hub()
	useClients(t, c)
	transitionSequence(t, c, "allocatednodes", "Provisioned", "True", "Completed")
	if _, err := run(t, "provision", "hwprofile-change", testUUID, "--node-group", "controller", "--hwprofile", "p1",
		"--watch", "--timeout", "5s"); err != nil {
		t.Errorf("watch: %v", err)
	}
}

func TestProvisionDay2ClientErrors(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no hub") }
	t.Cleanup(func() { newClients = prev })
	for _, args := range [][]string{
		{"provision", "update", testUUID, "-f", writeParams(t)},
		{"provision", "upgrade", testUUID, "--template-version", "v2"},
		{"provision", "hwprofile-change", testUUID, "--node-group", "c", "--hwprofile", "p"},
	} {
		if _, err := run(t, args...); err == nil || !strings.Contains(err.Error(), "no hub") {
			t.Errorf("%v: err = %v", args, err)
		}
	}
}

func TestDay2Warnings(t *testing.T) {
	// A rendered request warns about cluster instance parameter changes.
	pr := kubetest.Obj("clcm.openshift.io/v1alpha1", "ProvisioningRequest", "", testUUID, map[string]any{
		"spec": map[string]any{"name": "example", "templateName": "example", "templateVersion": "v1",
			"templateParameters": map[string]any{"clusterInstanceParameters": map[string]any{"clusterName": "old"}}},
		"status": map[string]any{"conditions": []any{map[string]any{
			"type": "ClusterInstanceRendered", "status": "True", "reason": "Completed",
		}}},
	})
	useClients(t, kubetest.Clients(nil, pr, templateObject()))
	file := filepath.Join(t.TempDir(), "params.yaml")
	body := "templateParameters:\n  clusterInstanceParameters:\n    clusterName: new\n"
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := run(t, "provision", "update", testUUID, "-f", file, "--dry-run")
	if err != nil || !strings.Contains(out, "clusterInstanceParameters.clusterName") {
		t.Errorf("warnings: out=%s err=%v", out, err)
	}
}

// runDay2JSON runs a day-2 command and decodes the one document it printed.
func runDay2JSON(t *testing.T, args ...string) (day2Result, error) {
	t.Helper()
	out, err := run(t, append(args, "-o", "json")...)
	var r day2Result
	if jerr := json.Unmarshal([]byte(out), &r); jerr != nil {
		t.Fatalf("ocloud %s: %v\n%s", strings.Join(args, " "), jerr, out)
	}
	return r, err
}

func TestProvisionDay2StructuredOutput(t *testing.T) {
	useClients(t, kubetest.Clients(nil, append(day2HubObjects(), v2Template())...))
	for _, args := range [][]string{
		{"provision", "update", testUUID, "-f", writeParams(t), "--dry-run"},
		{"provision", "upgrade", testUUID, "--template-version", "v2", "--dry-run"},
		{"provision", "hwprofile-change", testUUID, "--node-group", "controller", "--hwprofile", "p1", "--dry-run"},
	} {
		r, err := runDay2JSON(t, args...)
		if err != nil || r.ProvisioningRequest != testUUID || r.Action != "would update" || len(r.Changes) == 0 || r.Watched {
			t.Errorf("%s: %v %+v", args[1], err, r)
		}
	}
}

func TestProvisionDay2StructuredOutputAfterWatch(t *testing.T) {
	upgrade := []string{"provision", "upgrade", testUUID, "--template-version", "v2", "--watch", "--timeout", "5s"}
	for _, tc := range []struct {
		phase   string
		watched bool
	}{{"fulfilled", true}, {"failed", false}} {
		c := kubetest.Clients(nil, append(provisionedObjects("fulfilled"), templateObject(), v2Template())...)
		useClients(t, c)
		requestSequence(t, c, tc.phase)
		r, err := runDay2JSON(t, upgrade...)
		if (err == nil) != tc.watched || r.Action != "updated" || r.Watched != tc.watched {
			t.Errorf("%s: %v %+v", tc.phase, err, r)
		}
	}

	for _, tc := range []struct {
		status, reason string
		watched        bool
	}{{"True", "Completed", true}, {"False", "Failed", false}} {
		c := day2Hub()
		useClients(t, c)
		transitionSequence(t, c, "allocatednodes", "Provisioned", tc.status, tc.reason)
		r, err := runDay2JSON(t, "provision", "hwprofile-change", testUUID, "--node-group", "controller",
			"--hwprofile", "p1", "--watch", "--timeout", "5s")
		if (err == nil) != tc.watched || r.Action != "updated" || r.Watched != tc.watched {
			t.Errorf("hwprofile %s: %v %+v", tc.reason, err, r)
		}
	}
}
