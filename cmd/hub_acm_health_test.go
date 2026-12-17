/*
SPDX-FileCopyrightText: Red Hat

SPDX-License-Identifier: Apache-2.0
*/

package cmd

import (
	"encoding/json"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

// acmHealthHub is a healthy ACM stack. It deliberately omits the Thanos
// service so the reporting check comes back as a warning, not a proxy call.
func acmHealthHub() *kube.Clients {
	condition := func(typ string) map[string]any {
		return map[string]any{"type": typ, "status": "True"}
	}
	typed := []runtime.Object{
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "open-cluster-management", Name: "controller"},
			Status: corev1.PodStatus{Phase: corev1.PodRunning,
				Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
		},
	}
	dynamic := []runtime.Object{
		kubetest.Obj("operator.open-cluster-management.io/v1", "MultiClusterHub", "open-cluster-management", "multiclusterhub", map[string]any{
			"status": map[string]any{"phase": "Running", "conditions": []any{
				map[string]any{"type": "Complete", "status": "True", "message": "All hub components ready."},
			}},
		}),
		kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "open-cluster-management", "advanced-cluster-management.v5.0.1", map[string]any{
			"spec": map[string]any{"version": "5.0.1"}, "status": map[string]any{"phase": "Succeeded"},
		}),
		kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "multicluster-engine", "multicluster-engine.v5.0.1", map[string]any{
			"spec": map[string]any{"version": "5.0.1"}, "status": map[string]any{"phase": "Succeeded"},
		}),
		kubetest.Obj("operators.coreos.com/v1alpha1", "Subscription", "open-cluster-management", "acm-operator-subscription", map[string]any{
			"spec":   map[string]any{"name": "advanced-cluster-management"},
			"status": map[string]any{"state": "AtLatestKnown", "installedCSV": "advanced-cluster-management.v5.0.1"},
		}),
		kubetest.Obj("operators.coreos.com/v1alpha1", "Subscription", "multicluster-engine", "multicluster-engine", map[string]any{
			"spec":   map[string]any{"name": "multicluster-engine"},
			"status": map[string]any{"state": "AtLatestKnown", "installedCSV": "multicluster-engine.v5.0.1"},
		}),
		kubetest.Obj("cluster.open-cluster-management.io/v1", "ManagedCluster", "", "local-cluster", map[string]any{
			"status": map[string]any{"conditions": []any{
				condition("ManagedClusterJoined"),
				condition("ManagedClusterConditionAvailable"),
			}},
		}),
		kubetest.Obj("observability.open-cluster-management.io/v1beta2", "MultiClusterObservability", "", "observability", map[string]any{
			"status": map[string]any{"conditions": []any{condition("Ready")}},
		}),
	}
	return kubetest.Clients(typed, dynamic...)
}

func TestHubACMHealth(t *testing.T) {
	useClients(t, acmHealthHub())

	out := mustRun(t, "hub", "acm-health")
	if strings.Contains(out, "FAIL") {
		t.Errorf("healthy stack failed:\n%s", out)
	}
	for _, want := range []string{"multiclusterhub", "acm operator", "managed clusters", "observability"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}

	var checks []ocloud.Check
	if err := json.Unmarshal([]byte(mustRun(t, "hub", "acm-health", "-o", "json")), &checks); err != nil {
		t.Fatalf("json: %v", err)
	}
	if len(checks) == 0 || ocloud.AnyFailed(checks) {
		t.Errorf("json checks = %+v", checks)
	}
}
