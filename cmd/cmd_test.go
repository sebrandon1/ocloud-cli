package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

// run executes the CLI with args and returns stdout and the error.
func run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := NewRootCommand("test")
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs(args)
	err := root.ExecuteContext(context.Background())
	return out.String(), err
}

func mustRun(t *testing.T, args ...string) string {
	t.Helper()
	out, err := run(t, args...)
	if err != nil {
		t.Fatalf("ocloud %s: %v", strings.Join(args, " "), err)
	}
	return out
}

func TestVersion(t *testing.T) {
	if got := mustRun(t, "version"); got != "ocloud version test\n" {
		t.Errorf("version output = %q", got)
	}

	var result versionResult
	if err := json.Unmarshal([]byte(mustRun(t, "version", "-o", "json")), &result); err != nil {
		t.Fatalf("decoding json: %v", err)
	}
	if result.Version != "test" {
		t.Errorf("json version = %q", result.Version)
	}

	if got := mustRun(t, "version", "-o", "yaml"); !strings.Contains(got, "version: test") {
		t.Errorf("yaml output = %q", got)
	}
}

func TestVersionFlag(t *testing.T) {
	if got := mustRun(t, "--version"); got != "ocloud version test\n" {
		t.Errorf("--version output = %q", got)
	}
}

func TestCompletion(t *testing.T) {
	if got := mustRun(t, "completion", "bash"); !strings.Contains(got, "ocloud") {
		t.Error("completion output does not mention ocloud")
	}
}

func TestBadOutputFormat(t *testing.T) {
	if _, err := run(t, "version", "-o", "xml"); err == nil {
		t.Error("expected an error for -o xml")
	}
}

// fakeHub returns a fake cluster with an O-Cloud Manager CSV and one pod.
func fakeHub(t *testing.T) *kube.Clients {
	t.Helper()
	return kubetest.Clients(
		[]runtime.Object{&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "o2ims-server", Namespace: "oran-o2ims", Labels: map[string]string{"app": "o2ims"}},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning},
		}},
		kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "oran-o2ims", "oran-o2ims.v4.22.3",
			map[string]any{
				"spec":   map[string]any{"version": "4.22.3"},
				"status": map[string]any{"phase": "Succeeded"},
			}),
		kubetest.Obj("ocloud.openshift.io/v1alpha1", "Inventory", "oran-o2ims", "default", map[string]any{
			"status": map[string]any{
				"conditions":  []any{map[string]any{"type": "Ready", "status": "True", "reason": "Ready"}},
				"ingressHost": "o2.example.com",
			},
		}),
	)
}

func useFakeHub(t *testing.T) {
	t.Helper()
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return fakeHub(t), nil }
	t.Cleanup(func() { newClients = prev })
}

func TestHubInfoTable(t *testing.T) {
	useFakeHub(t)
	out := mustRun(t, "hub", "info")
	for _, want := range []string{"COMPONENT", "O-Cloud Manager", "4.22.3", "INVENTORY", "o2.example.com", "POD", "o2ims-server"} {
		if !strings.Contains(out, want) {
			t.Errorf("table output missing %q:\n%s", want, out)
		}
	}
}

func TestHubInfoJSON(t *testing.T) {
	useFakeHub(t)
	out := mustRun(t, "hub", "info", "-o", "json")

	var info ocloud.HubInfo
	if err := json.Unmarshal([]byte(out), &info); err != nil {
		t.Fatalf("decoding json: %v", err)
	}
	if !info.OCloudManager.Found || info.OCloudManager.Profile != "4.22" {
		t.Errorf("OCloudManager = %+v", info.OCloudManager)
	}
	if info.ServerVersion != "v1.35.9" {
		t.Errorf("ServerVersion = %q", info.ServerVersion)
	}
	if info.Inventory == nil || info.Inventory.IngressHost != "o2.example.com" {
		t.Errorf("Inventory = %+v", info.Inventory)
	}
}

func TestHubInfoYAML(t *testing.T) {
	useFakeHub(t)
	out := mustRun(t, "hub", "info", "-o", "yaml")
	if !strings.Contains(out, "serverVersion: v1.35.9") {
		t.Errorf("yaml output =\n%s", out)
	}
}

func TestHubInfoClientError(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no kubeconfig") }
	t.Cleanup(func() { newClients = prev })

	if _, err := run(t, "hub", "info"); err == nil || !strings.Contains(err.Error(), "no kubeconfig") {
		t.Errorf("err = %v", err)
	}
}

func TestHubInfoEmptyPods(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return kubetest.Clients(nil), nil }
	t.Cleanup(func() { newClients = prev })

	out := mustRun(t, "hub", "info")
	if !strings.Contains(out, "(none)") {
		t.Errorf("empty-pod table =\n%s", out)
	}
}
