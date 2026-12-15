package ocloud

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	fakediscovery "k8s.io/client-go/discovery/fake"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func withAPIResources(t *testing.T, c *kube.Clients, groups ...string) {
	t.Helper()
	fd, ok := c.Discovery.(*fakediscovery.FakeDiscovery)
	if !ok {
		t.Fatal("unexpected discovery client")
	}
	for _, gv := range groups {
		fd.Resources = append(fd.Resources, &metav1.APIResourceList{GroupVersion: gv, APIResources: []metav1.APIResource{{Name: "x"}}})
	}
}

func TestCheckProfile(t *testing.T) {
	cases := map[string]struct {
		comp Component
		want CheckStatus
	}{
		"not installed": {Component{}, CheckFail},
		"unknown":       {Component{Found: true, Version: "9.9"}, CheckWarn},
		"unverified":    {Component{Found: true, Version: "5.1.0"}, CheckWarn},
		"verified":      {Component{Found: true, Version: "4.22.3"}, CheckOK},
	}
	for name, tc := range cases {
		if got := checkProfile(tc.comp); got.Status != tc.want {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func pods() []runtime.Object {
	mk := func(name string, phase corev1.PodPhase, ready bool) *corev1.Pod {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "oran-o2ims", Name: name}, Status: corev1.PodStatus{Phase: phase}}
		if ready {
			p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		}
		return p
	}
	return []runtime.Object{
		mk("hardwaremanager-server-1", corev1.PodRunning, true),
		mk("alarms-cleanup-1", corev1.PodSucceeded, false),
	}
}

func TestCheckOperands(t *testing.T) {
	if got := checkOperands(kubetest.Clients(nil), "oran-o2ims"); got.Status != CheckFail {
		t.Errorf("no pods: %+v", got)
	}
	if got := checkOperands(kubetest.Clients(pods()), "oran-o2ims"); got.Status != CheckOK ||
		!strings.Contains(got.Detail, "2 pods ready") {
		t.Errorf("ready: %+v", got)
	}
	broken := append(pods(), &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "oran-o2ims", Name: "crashing"},
		Status: corev1.PodStatus{Phase: corev1.PodPending}})
	if got := checkOperands(kubetest.Clients(broken), "oran-o2ims"); got.Status != CheckFail || !strings.Contains(got.Detail, "crashing") {
		t.Errorf("crashing: %+v", got)
	}
}

func TestCheckAlarmsObservability(t *testing.T) {
	ctx := context.Background()
	alarms := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "oran-o2ims",
		Name: "alarms-server-5d9f-abcde", Labels: map[string]string{"app": "alarms-server"}}}
	withAlarms := []runtime.Object{&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "oran-o2ims",
		Name: "hardwaremanager-server-1", Labels: map[string]string{"app": "hardwaremanager-server"}}}, alarms}

	// No alarms server, such as on 4.22: nothing to warn about.
	if got := checkAlarmsObservability(ctx, kubetest.Clients(pods()), "oran-o2ims"); got.Status != CheckOK ||
		!strings.Contains(got.Detail, "not deployed") {
		t.Errorf("no alarms server: %+v", got)
	}
	// Deployed without ACM Observability: it crash-loops.
	if got := checkAlarmsObservability(ctx, kubetest.Clients(withAlarms), "oran-o2ims"); got.Status != CheckFail ||
		!strings.Contains(got.Detail, "ACM Observability") {
		t.Errorf("no observability: %+v", got)
	}
	// The namespace without the Alertmanager service is still incomplete.
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: observabilityNamespace}}
	withNS := append(slices.Clone(withAlarms), ns)
	if got := checkAlarmsObservability(ctx, kubetest.Clients(withNS), "oran-o2ims"); got.Status != CheckFail ||
		!strings.Contains(got.Detail, "alertmanager") {
		t.Errorf("no alertmanager: %+v", got)
	}
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: observabilityNamespace, Name: "alertmanager"}}
	full := append(slices.Clone(withNS), svc)
	if got := checkAlarmsObservability(ctx, kubetest.Clients(full), "oran-o2ims"); got.Status != CheckOK {
		t.Errorf("with observability: %+v", got)
	}
}

func TestCheckCRDs(t *testing.T) {
	all := make([]string, 0, len(RequiredCRDs))
	for _, gv := range RequiredCRDs {
		all = append(all, gv.String())
	}
	c := kubetest.Clients(nil)
	withAPIResources(t, c, all...)
	if checks := checkCRDs(c, RequiredCRDs); checks[0].Status != CheckOK {
		t.Errorf("all: %+v", checks)
	}
	partial := kubetest.Clients(nil)
	withAPIResources(t, partial, all[:2]...)
	checks := checkCRDs(partial, RequiredCRDs)
	if checks[0].Status != CheckFail || !strings.Contains(checks[0].Detail, all[2]) {
		t.Errorf("partial: %+v", checks)
	}
}

func provisioningCR(exporter bool, network string) *runtime.Object {
	obj := kubetest.Obj("metal3.io/v1alpha1", "Provisioning", "", "provisioning-configuration", map[string]any{
		"spec": map[string]any{"prometheusExporter": map[string]any{"enabled": exporter}, "provisioningNetwork": network},
	})
	var o runtime.Object = obj
	return &o
}

func TestCheckIronicExporter(t *testing.T) {
	ctx := context.Background()
	on := provisioningCR(true, "Disabled")
	checks := checkIronicExporter(ctx, kubetest.Clients(nil, *on))
	if statuses(checks) != "ironic exporter=OK,provisioning network=OK" || !strings.Contains(checks[1].Detail, "BMC must be reachable") {
		t.Errorf("on: %+v", checks)
	}
	off := provisioningCR(false, "")
	checks = checkIronicExporter(ctx, kubetest.Clients(nil, *off))
	if checks[0].Status != CheckWarn || !strings.Contains(checks[1].Detail, "not set") {
		t.Errorf("off: %+v", checks)
	}
	checks = checkIronicExporter(ctx, kubetest.Clients(nil))
	if checks[0].Status != CheckFail || !strings.Contains(checks[0].Detail, "provisioning-configuration") {
		t.Errorf("missing: %+v", checks)
	}
}

func imageSetObj(name, image string) runtime.Object {
	return kubetest.Obj("hive.openshift.io/v1", "ClusterImageSet", "", name, map[string]any{
		"spec": map[string]any{"releaseImage": image},
	})
}

func TestCheckImageSets(t *testing.T) {
	ctx := context.Background()
	opts := DoctorOptions{PullSecret: []byte("{}"), Images: func(context.Context, string, []byte) error { return nil }}

	sets := []runtime.Object{imageSetObj("a", "q.io/a:1"), imageSetObj("b", "q.io/a:1"), imageSetObj("c", "q.io/c:1"), imageSetObj("d", "")}
	checks := checkImageSets(ctx, kubetest.Clients(nil, sets...), opts)
	if len(checks) != 1 || checks[0].Status != CheckOK || !strings.Contains(checks[0].Detail, "2 of 2 release images") {
		t.Errorf("all pullable: %+v", checks)
	}

	pruned := opts
	pruned.Images = func(_ context.Context, image string, _ []byte) error {
		if image == "q.io/c:1" {
			return fmt.Errorf("%s: %w", image, errPruned)
		}
		return nil
	}
	checks = checkImageSets(ctx, kubetest.Clients(nil, sets...), pruned)
	if len(checks) != 2 || checks[1].Status != CheckFail || !strings.Contains(checks[1].Detail, "c (q.io/c:1)") {
		t.Errorf("pruned: %+v", checks)
	}

	if checks := checkImageSets(ctx, kubetest.Clients(nil, sets...), DoctorOptions{}); !strings.Contains(checks[0].Detail, "not checked") {
		t.Errorf("skipped: %+v", checks)
	}
	if checks := checkImageSets(ctx, kubetest.Clients(nil), opts); checks[0].Status != CheckFail {
		t.Errorf("none: %+v", checks)
	}
	failing := kubetest.Clients(nil)
	breakList(t, failing, "clusterimagesets")
	if checks := checkImageSets(ctx, failing, opts); checks[0].Status != CheckFail {
		t.Errorf("list error: %+v", checks)
	}
}

var errPruned = errors.New("image pruned")

func TestCheckImageSetsCaps(t *testing.T) {
	var sets []runtime.Object
	for i := 0; i < 12; i++ {
		sets = append(sets, imageSetObj(fmt.Sprintf("s%02d", i), fmt.Sprintf("q.io/i%d:1", i)))
	}
	opts := DoctorOptions{PullSecret: []byte("{}"), Images: func(context.Context, string, []byte) error { return errPruned }}
	checks := checkImageSets(context.Background(), kubetest.Clients(nil, sets...), opts)
	if !strings.Contains(checks[1].Detail, "and 2 more") {
		t.Errorf("capped: %s", checks[1].Detail)
	}
}

func argoApp(name string, managesCI bool) runtime.Object {
	resources := []any{map[string]any{"kind": "Namespace", "name": "x"}}
	if managesCI {
		resources = append(resources, map[string]any{"kind": "ClusterInstance", "name": "x", "namespace": "x"})
	}
	return kubetest.Obj("argoproj.io/v1alpha1", "Application", DefaultArgoNamespace, name, map[string]any{
		"status": map[string]any{"resources": resources},
	})
}

func TestCheckArgoApps(t *testing.T) {
	ctx := context.Background()
	if got := checkArgoApps(ctx, kubetest.Clients(nil)); got.Status != CheckOK {
		t.Errorf("empty: %+v", got)
	}
	noArgo := kubetest.Clients(nil)
	breakList(t, noArgo, "applications")
	if got := checkArgoApps(ctx, noArgo); got.Status != CheckWarn {
		t.Errorf("no argo: %+v", got)
	}
	if got := checkArgoApps(ctx, kubetest.Clients(nil, argoApp("other", false))); got.Status != CheckOK || !strings.Contains(got.Detail, "no Application manages") {
		t.Errorf("none: %+v", got)
	}
	if got := checkArgoApps(ctx, kubetest.Clients(nil, argoApp("clusters", true), argoApp("other", false))); !strings.Contains(got.Detail, "clusters") {
		t.Errorf("one: %+v", got)
	}
}

func bmhWithAddress(ns, name, addr string) runtime.Object {
	return kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", ns, name, map[string]any{
		"spec": map[string]any{"bmc": map[string]any{"address": addr}},
	})
}

func TestCheckBMCConflicts(t *testing.T) {
	ctx := context.Background()
	if got := checkBMCConflicts(ctx, kubetest.Clients(nil,
		bmhWithAddress("pool", "a", "idrac://10.0.0.1"),
		bmhWithAddress("spoke", "b", "idrac://10.0.0.2"))); got.Status != CheckOK {
		t.Errorf("none: %+v", got)
	}
	got := checkBMCConflicts(ctx, kubetest.Clients(nil,
		bmhWithAddress("pool", "a", "idrac://10.0.0.1"),
		bmhWithAddress("spoke", "b", "idrac://10.0.0.1"),
		kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "pool", "no-address", nil)))
	if got.Status != CheckFail || !strings.Contains(got.Detail, "pool/a and spoke/b") {
		t.Errorf("conflict: %+v", got)
	}
	failing := kubetest.Clients(nil)
	breakList(t, failing, "baremetalhosts")
	if got := checkBMCConflicts(ctx, failing); got.Status != CheckFail {
		t.Errorf("list error: %+v", got)
	}
}

func TestCheckObservability(t *testing.T) {
	ctx := context.Background()
	if checks := checkObservability(ctx, kubetest.Clients(nil)); len(checks) != 1 || checks[0].Status != CheckWarn {
		t.Errorf("absent: %+v", checks)
	}
	mco := kubetest.Obj("observability.open-cluster-management.io/v1beta2", "MultiClusterObservability", "", "observability", nil)
	if checks := checkObservability(ctx, kubetest.Clients(nil, mco)); len(checks) != 2 || checks[1].Name != "metric allowlist" {
		t.Errorf("no allowlist: %+v", checks)
	}
	allow := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "open-cluster-management-observability", Name: "observability-metrics-custom-allowlist"}}
	checks := checkObservability(ctx, kubetest.Clients([]runtime.Object{allow}, mco))
	if len(checks) != 1 || !strings.Contains(checks[0].Detail, "allowlist") {
		t.Errorf("allowlist: %+v", checks)
	}
}

func TestDoctor(t *testing.T) {
	class := &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "standard",
		Annotations: map[string]string{annoDefaultClass: "true"}}}
	c := kubetest.Clients(append(pods(), class),
		prereqCSV("advanced-cluster-management.v2.15.0", "2.15.0"),
		prereqCSV("openshift-gitops-operator.v1.13.3", "1.13.3"),
		prereqCSV("topology-aware-lifecycle-manager.v4.22.1", "4.22.1"),
		overrides("operator.open-cluster-management.io/v1", "MultiClusterHub", "hub", "siteconfig", true),
		kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "oran-o2ims", "o-cloud-manager.v4.22.3", map[string]any{
			"spec": map[string]any{"version": "4.22.3"}, "status": map[string]any{"phase": "Succeeded"},
		}),
		*provisioningCR(true, "Managed"),
		imageSetObj("img", "quay.io/openshift-release-dev/ocp-release@sha256:abc"),
		bmhWithAddress("pool", "a", "idrac://192.0.2.1"),
	)
	all := make([]string, 0, len(RequiredCRDs))
	for _, gv := range RequiredCRDs {
		all = append(all, gv.String())
	}
	withAPIResources(t, c, all...)
	// Without Images the registry checker is the default; without a pull
	// secret it is not reached.
	checks := Doctor(context.Background(), c, DoctorOptions{})
	if AnyFailed(checks) {
		t.Errorf("doctor: %+v", checks)
	}
	names := make([]string, 0, len(checks))
	for _, ch := range checks {
		names = append(names, string(ch.Status)+" "+ch.Name)
	}
	want := "OK version profile,OK operand pods,OK alarms server,OK required CRDs,OK acm version,OK openshift gitops," +
		"OK topology aware lifecycle manager,OK siteconfig,OK default storage class,OK ironic exporter,OK provisioning network," +
		"OK cluster image sets,OK argo applications,OK bmc conflicts,WARN observability"
	if got := strings.Join(names, ","); got != want {
		t.Errorf("checks = %s", got)
	}
}

// A release with no profile is checked as the default one, so it is not asked
// for the 5.x-only add-on.
func TestDoctorUnknownRelease(t *testing.T) {
	c := kubetest.Clients(nil,
		kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "oran-o2ims", "o-cloud-manager.v4.20.0", map[string]any{
			"spec": map[string]any{"version": "4.20.0"},
		}))
	names := map[string]bool{}
	for _, check := range Doctor(context.Background(), c, DoctorOptions{}) {
		names[check.Name] = true
	}
	if !names["siteconfig"] || names["managed service account"] {
		t.Errorf("checks = %v", names)
	}
}
