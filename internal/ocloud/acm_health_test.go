/*
SPDX-FileCopyrightText: Red Hat

SPDX-License-Identifier: Apache-2.0
*/

package ocloud

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

// acmFixture is a fake hub whose ACM stack is healthy until a test breaks it.
type acmFixture struct {
	typed   []runtime.Object
	dynamic []runtime.Object
}

func healthyACMFixture() *acmFixture {
	readyPod := func(ns, name string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
			Status: corev1.PodStatus{Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{Ready: true}}},
		}
	}
	condition := func(typ string) map[string]any {
		return map[string]any{"type": typ, "status": "True"}
	}
	return &acmFixture{
		typed: []runtime.Object{
			readyPod("open-cluster-management", "ocm-controller"),
			readyPod("multicluster-engine", "mce-controller"),
		},
		dynamic: []runtime.Object{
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
			kubetest.Obj("operators.coreos.com/v1alpha1", "Subscription", "openshift-cluster-observability-operator", "cluster-observability-operator", map[string]any{
				"spec":   map[string]any{"name": "cluster-observability-operator"},
				"status": map[string]any{"state": "AtLatestKnown", "installedCSV": "cluster-observability-operator.v1.5.6"},
			}),
			kubetest.Obj("cluster.open-cluster-management.io/v1", "ManagedCluster", "", "cnfdt16", map[string]any{
				"status": map[string]any{"conditions": []any{
					condition("ManagedClusterJoined"),
					condition("ManagedClusterConditionAvailable"),
				}},
			}),
			kubetest.Obj("cluster.open-cluster-management.io/v1", "ManagedCluster", "", "local-cluster", map[string]any{
				"status": map[string]any{"conditions": []any{
					condition("ManagedClusterJoined"),
					condition("ManagedClusterConditionAvailable"),
				}},
			}),
			kubetest.Obj("observability.open-cluster-management.io/v1beta2", "MultiClusterObservability", "", "observability", map[string]any{
				"spec":   map[string]any{"observabilityAddonSpec": map[string]any{"interval": int64(300)}},
				"status": map[string]any{"conditions": []any{condition("Ready")}},
			}),
		},
	}
}

func (f *acmFixture) clients() *kube.Clients {
	return kubetest.Clients(f.typed, f.dynamic...)
}

// object returns the fixture's dynamic object with the given kind and name.
func (f *acmFixture) object(t *testing.T, kind, name string) *unstructured.Unstructured {
	t.Helper()
	for _, obj := range f.dynamic {
		u, ok := obj.(*unstructured.Unstructured)
		if ok && u.GetKind() == kind && u.GetName() == name {
			return u
		}
	}
	t.Fatalf("fixture has no %s %q", kind, name)
	return nil
}

func stubThanos(t *testing.T, clusters []string, err error) {
	t.Helper()
	prev := thanosClusterLabels
	thanosClusterLabels = func(context.Context, *kube.Clients) ([]string, error) {
		return clusters, err
	}
	t.Cleanup(func() { thanosClusterLabels = prev })
}

func acmCheckNamed(t *testing.T, checks []Check, name string) Check {
	t.Helper()
	for _, c := range checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no check named %q in %+v", name, checks)
	return Check{}
}

func TestACMHealthHealthy(t *testing.T) {
	stubThanos(t, []string{"cnfdt16", "local-cluster"}, nil)
	checks := ACMHealth(context.Background(), healthyACMFixture().clients())

	if AnyFailed(checks) {
		t.Fatalf("healthy hub has failures: %+v", checks)
	}
	if len(checks) != 10 {
		t.Errorf("checks = %d, want 10: %+v", len(checks), checks)
	}
	for _, c := range checks {
		if c.Status != CheckOK {
			t.Errorf("%s = %s (%s), want OK", c.Name, c.Status, c.Detail)
		}
	}
	if got := acmCheckNamed(t, checks, "multiclusterhub").Detail; got != "multiclusterhub Running (All hub components ready.)" {
		t.Errorf("multiclusterhub detail = %q", got)
	}
	if got := acmCheckNamed(t, checks, "thanos reporting").Detail; got != "cnfdt16, local-cluster" {
		t.Errorf("thanos detail = %q", got)
	}
}

func TestACMHealthFailures(t *testing.T) {
	tests := []struct {
		name    string
		check   string
		want    CheckStatus
		breakIt func(*acmFixture, *testing.T)
	}{
		{
			name: "multiclusterhub not running", check: "multiclusterhub", want: CheckFail,
			breakIt: func(f *acmFixture, t *testing.T) {
				u := f.object(t, "MultiClusterHub", "multiclusterhub")
				_ = unstructured.SetNestedField(u.Object, "Progressing", "status", "phase")
			},
		},
		{
			name: "acm operator missing", check: "acm operator", want: CheckFail,
			breakIt: func(f *acmFixture, _ *testing.T) {
				f.dynamic = withoutKindName(f.dynamic, "ClusterServiceVersion", "advanced-cluster-management.v5.0.1")
			},
		},
		{
			name: "pod not ready", check: "acm pods", want: CheckFail,
			breakIt: func(f *acmFixture, _ *testing.T) {
				p := f.typed[0].(*corev1.Pod)
				p.Status.Phase = corev1.PodPending
			},
		},
		{
			name: "managed cluster unavailable", check: "managed clusters", want: CheckFail,
			breakIt: func(f *acmFixture, t *testing.T) {
				u := f.object(t, "ManagedCluster", "cnfdt16")
				_ = unstructured.SetNestedSlice(u.Object, []any{
					map[string]any{"type": "ManagedClusterJoined", "status": "True"},
					map[string]any{"type": "ManagedClusterConditionAvailable", "status": "False"},
				}, "status", "conditions")
			},
		},
		{
			name: "observability not ready", check: "observability", want: CheckFail,
			breakIt: func(f *acmFixture, t *testing.T) {
				u := f.object(t, "MultiClusterObservability", "observability")
				_ = unstructured.SetNestedSlice(u.Object, []any{
					map[string]any{"type": "Ready", "status": "False"},
				}, "status", "conditions")
			},
		},
		{
			name: "observability operator missing is a warning", check: "observability operator", want: CheckWarn,
			breakIt: func(f *acmFixture, _ *testing.T) {
				f.dynamic = withoutKindName(f.dynamic, "Subscription", "cluster-observability-operator")
			},
		},
		{
			name: "operator not succeeded", check: "acm operator", want: CheckFail,
			breakIt: func(f *acmFixture, t *testing.T) {
				u := f.object(t, "ClusterServiceVersion", "advanced-cluster-management.v5.0.1")
				_ = unstructured.SetNestedField(u.Object, "Failed", "status", "phase")
			},
		},
		{
			name: "subscription not current", check: "acm subscription", want: CheckWarn,
			breakIt: func(f *acmFixture, t *testing.T) {
				u := f.object(t, "Subscription", "acm-operator-subscription")
				_ = unstructured.SetNestedField(u.Object, "UpgradeAvailable", "status", "state")
			},
		},
		{
			name: "container not ready", check: "acm pods", want: CheckFail,
			breakIt: func(f *acmFixture, _ *testing.T) {
				p := f.typed[0].(*corev1.Pod)
				p.Status.ContainerStatuses[0].Ready = false
			},
		},
		{
			name: "observability missing", check: "observability", want: CheckWarn,
			breakIt: func(f *acmFixture, _ *testing.T) {
				f.dynamic = withoutKindName(f.dynamic, "MultiClusterObservability", "observability")
			},
		},
		{
			name: "no managed clusters", check: "managed clusters", want: CheckWarn,
			breakIt: func(f *acmFixture, _ *testing.T) {
				f.dynamic = withoutKindName(f.dynamic, "ManagedCluster", "cnfdt16")
				f.dynamic = withoutKindName(f.dynamic, "ManagedCluster", "local-cluster")
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stubThanos(t, []string{"local-cluster"}, nil)
			f := healthyACMFixture()
			tt.breakIt(f, t)
			got := acmCheckNamed(t, ACMHealth(context.Background(), f.clients()), tt.check)
			if got.Status != tt.want {
				t.Errorf("%s = %s (%s), want %s", tt.check, got.Status, got.Detail, tt.want)
			}
		})
	}
}

func TestACMHealthThanosUnavailableIsAWarning(t *testing.T) {
	stubThanos(t, nil, errors.New("Thanos unreachable"))
	checks := ACMHealth(context.Background(), healthyACMFixture().clients())
	if AnyFailed(checks) {
		t.Fatalf("Thanos outage must not fail the command: %+v", checks)
	}
	if got := acmCheckNamed(t, checks, "thanos reporting"); got.Status != CheckWarn {
		t.Errorf("thanos reporting = %s, want WARN", got.Status)
	}
}

func withoutKindName(objs []runtime.Object, kind, name string) []runtime.Object {
	out := make([]runtime.Object, 0, len(objs))
	for _, obj := range objs {
		u, ok := obj.(*unstructured.Unstructured)
		if ok && u.GetKind() == kind && u.GetName() == name {
			continue
		}
		out = append(out, obj)
	}
	return out
}

func TestQueryThanosClusterLabels(t *testing.T) {
	const serviceBody = `{"apiVersion":"v1","kind":"Service","metadata":{"name":"observability-thanos-query","namespace":"open-cluster-management-observability"}}`
	const notFound = `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`

	tests := []struct {
		name          string
		serviceStatus int
		serviceBody   string
		proxyBody     string
		want          []string
		wantErr       string
	}{
		{name: "success", serviceStatus: http.StatusOK, serviceBody: serviceBody,
			proxyBody: `{"status":"success","data":["spoke","local-cluster"]}`,
			want:      []string{"local-cluster", "spoke"}},
		{name: "observability not installed", serviceStatus: http.StatusNotFound,
			serviceBody: notFound, wantErr: "observability is not installed"},
		{name: "thanos error status", serviceStatus: http.StatusOK, serviceBody: serviceBody,
			proxyBody: `{"status":"error"}`, wantErr: "Thanos returned status"},
		{name: "bad body", serviceStatus: http.StatusOK, serviceBody: serviceBody,
			proxyBody: `{`, wantErr: "decoding Thanos response"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if strings.Contains(r.URL.Path, "/proxy/") {
					_, _ = io.WriteString(w, tt.proxyBody)
					return
				}
				w.WriteHeader(tt.serviceStatus)
				_, _ = io.WriteString(w, tt.serviceBody)
			}))
			defer srv.Close()
			c := &kube.Clients{Kube: kubernetes.NewForConfigOrDie(&rest.Config{Host: srv.URL})}

			got, err := queryThanosClusterLabels(context.Background(), c)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("queryThanosClusterLabels: %v", err)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("clusters = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestQueryThanosClusterLabelsTransportError(t *testing.T) {
	c := &kube.Clients{Kube: kubernetes.NewForConfigOrDie(&rest.Config{Host: "http://127.0.0.1:1"})}
	_, err := queryThanosClusterLabels(context.Background(), c)
	if err == nil || !strings.Contains(err.Error(), "reading the Thanos service") {
		t.Errorf("error = %v, want a service-read failure", err)
	}
}

func TestACMHealthMCOAMode(t *testing.T) {
	stubThanos(t, []string{"local-cluster"}, nil)
	f := healthyACMFixture()
	u := f.object(t, "MultiClusterObservability", "observability")
	_ = unstructured.SetNestedField(u.Object, true, "spec", "capabilities", "platform", "metrics", "default", "enabled")
	unstructured.RemoveNestedField(u.Object, "spec", "observabilityAddonSpec", "interval")

	got := acmCheckNamed(t, ACMHealth(context.Background(), f.clients()), "observability")
	if got.Status != CheckOK || !strings.Contains(got.Detail, "MCOA") || !strings.Contains(got.Detail, "300s") {
		t.Errorf("observability = %s (%s), want OK with MCOA and the default 300s", got.Status, got.Detail)
	}
}

func TestACMHelpers(t *testing.T) {
	if got := summarizeList([]string{"a", "b", "c", "d"}, 3); got != "a, b, c (+1 more)" {
		t.Errorf("summarizeList = %q", got)
	}
	if got := paren(""); got != "" {
		t.Errorf("paren(empty) = %q", got)
	}

	unready := &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning,
		ContainerStatuses: []corev1.ContainerStatus{{Ready: false}}}}
	if acmPodReady(unready) {
		t.Error("acmPodReady(container not ready) = true")
	}
	pending := &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodPending}}
	if got := podState(pending); got != "Pending" {
		t.Errorf("podState(pending) = %q", got)
	}
}
