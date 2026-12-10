package cmd

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func TestHubInstall(t *testing.T) {
	useClients(t, kubetest.Clients(nil))

	out := mustRun(t, "hub", "install", "--dry-run")
	for _, want := range []string{"would create", "Namespace", "OperatorGroup", "Subscription"} {
		if !strings.Contains(out, want) {
			t.Errorf("dry run output missing %q:\n%s", want, out)
		}
	}

	out = mustRun(t, "hub", "install")
	if !strings.Contains(out, "created") {
		t.Errorf("install output:\n%s", out)
	}
	out = mustRun(t, "hub", "install")
	if !strings.Contains(out, "unchanged") {
		t.Errorf("second install output:\n%s", out)
	}

	var results []ocloud.Result
	if err := json.Unmarshal([]byte(mustRun(t, "hub", "install", "-o", "json")), &results); err != nil {
		t.Fatalf("json: %v", err)
	}
	if len(results) != 3 {
		t.Errorf("results = %+v", results)
	}
}

func TestHubInstallWait(t *testing.T) {
	hub := kubetest.Clients(nil,
		kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "oran-o2ims",
			"o-cloud-manager.v5.0.0", map[string]any{
				"spec":   map[string]any{"version": "5.0.0"},
				"status": map[string]any{"phase": "Succeeded"},
			}),
		kubetest.Obj("ocloud.openshift.io/v1alpha1", "Inventory", "oran-o2ims", "default",
			map[string]any{"status": map[string]any{"conditions": []any{
				map[string]any{"type": "Ready", "status": "True", "reason": "AllReady"},
			}}}),
	)
	useClients(t, hub)
	out := mustRun(t, "hub", "install", "--wait", "--interval", "10ms", "--timeout", "2s")
	if !strings.Contains(out, "O-Cloud Manager 5.0.0 Succeeded") {
		t.Errorf("wait output:\n%s", out)
	}
}
