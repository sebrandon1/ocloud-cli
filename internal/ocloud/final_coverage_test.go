package ocloud

import (
	"context"
	"testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func TestPathIgnoredEmptyCandidate(t *testing.T) {
	if !pathIgnored("spec.templateName", []string{"", "spec.templateName"}) {
		t.Error("exact path not ignored")
	}
	if pathIgnored("spec.templateName", []string{"other"}) {
		t.Error("unrelated path ignored")
	}
}

func TestMustGatherLogsNoTarget(t *testing.T) {
	ctx := context.Background()
	clients := mustGatherHub(t)
	status := collectMustGatherLogs(ctx, clients, MustGatherOptions{}, "", func(string, []byte) error { return nil })
	if status.Status == CollectorFailed {
		t.Errorf("logs = %+v", status)
	}
}

func TestApplyFixPlanVersionMismatch(t *testing.T) {
	ctx := context.Background()
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	pr.SetResourceVersion("1")
	pr.SetLabels(map[string]string{"env": "dev"})
	clients := kubetest.Clients(nil, pr)
	desired := pr.DeepCopy()
	desired.SetLabels(map[string]string{"env": "prod"})
	if _, err := ApplyFixPlan(ctx, clients.Dyn, prUUID, desired, "2", nil, true); err == nil {
		t.Error("stale resource version accepted")
	}
}

func TestRolloutProfileFallback(t *testing.T) {
	if got := rolloutProfile(context.Background(), kubetest.Clients(nil).Dyn); got.Release != "4.22" {
		t.Errorf("profile = %q", got.Release)
	}
}
