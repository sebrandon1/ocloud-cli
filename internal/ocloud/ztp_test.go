package ocloud

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebrandon1/go-toolbox/yamlx"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

const (
	ztpCluster = "spoke"
	argoNS     = "openshift-gitops"
)

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func ztpCI(extraNodes ...map[string]any) *unstructured.Unstructured {
	nodes := []any{
		map[string]any{"hostName": "host-a", "bmcAddress": "idrac-virtualmedia://10.0.0.1/redfish/v1/Systems/1",
			"bmcCredentialsName": map[string]any{"name": "bmc-a"}},
	}
	for _, n := range extraNodes {
		nodes = append(nodes, n)
	}
	return kubetest.Obj("siteconfig.open-cluster-management.io/v1alpha1", "ClusterInstance", ztpCluster, ztpCluster, map[string]any{
		"metadata": map[string]any{"uid": "uid-1", "resourceVersion": "7", "managedFields": []any{}},
		"spec": map[string]any{
			"pullSecretRef": map[string]any{"name": "pull-secret"},
			"nodes":         nodes,
		},
		"status": map[string]any{"conditions": []any{}},
	})
}

func ztpSecret(ns, name, user, pass string) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Data: map[string][]byte{"username": []byte(user), "password": []byte(pass)}}
}

func ztpApp(name string, automated bool) *unstructured.Unstructured {
	app := kubetest.Obj("argoproj.io/v1alpha1", "Application", argoNS, name, map[string]any{
		"spec": map[string]any{},
		"status": map[string]any{"resources": []any{
			map[string]any{"kind": "ClusterInstance", "name": ztpCluster, "namespace": ztpCluster},
			map[string]any{"kind": "Namespace", "name": ztpCluster},
		}},
	})
	if automated {
		_ = unstructured.SetNestedMap(app.Object, map[string]any{
			"automated":   map[string]any{"prune": true, "selfHeal": true},
			"syncOptions": []any{"CreateNamespace=true"},
		}, "spec", "syncPolicy")
	}
	return app
}

// ztpHub is a GitOps ZTP spoke. Extra typed objects (Namespaces) and
// unstructured ones may be added.
func ztpHub(objs ...runtime.Object) *kube.Clients {
	typed := []runtime.Object{
		ztpSecret(ztpCluster, "pull-secret", "", ""),
		ztpSecret(ztpCluster, "bmc-a", "admin", "secret"),
	}
	dynamic := []runtime.Object{
		ztpCI(),
		kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", ztpCluster, "host-a", nil),
		kubetest.Obj("cluster.open-cluster-management.io/v1", "ManagedCluster", "", ztpCluster, nil),
		ztpApp("clusters", true),
	}
	for _, o := range objs {
		switch o.(type) {
		case *corev1.Namespace, *corev1.Secret:
			typed = append(typed, o)
		default:
			dynamic = append(dynamic, o)
		}
	}
	return kubetest.Clients(typed, dynamic...)
}

// breakList makes lists of resource on c fail.
func breakList(t *testing.T, c *kube.Clients, resource string) {
	t.Helper()
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("list", resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewInternalError(errors.New("boom"))
	})
}

// breakGet makes gets of resource on c fail.
func breakGet(t *testing.T, c *kube.Clients, resource string) {
	t.Helper()
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("get", resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewInternalError(errors.New("boom"))
	})
}

func kinds(objs []*unstructured.Unstructured) string {
	var out []string
	for _, o := range objs {
		out = append(out, o.GetKind()+":"+o.GetName())
	}
	return strings.Join(out, ",")
}

func TestBackupZTP(t *testing.T) {
	objs, notes, err := BackupZTP(context.Background(), ztpHub(), ztpCluster, argoNS, nil)
	if err != nil || len(notes) != 0 {
		t.Fatalf("notes = %v, err = %v", notes, err)
	}
	want := "ClusterInstance:" + ztpCluster + ",Secret:bmc-a,Secret:pull-secret,BareMetalHost:host-a,ManagedCluster:" + ztpCluster + ",Application:clusters"
	if got := kinds(objs); got != want {
		t.Errorf("objects = %s", got)
	}
	ci := objs[0]
	if ci.GetUID() != "" || ci.GetResourceVersion() != "" || ci.Object["status"] != nil {
		t.Errorf("ClusterInstance not sanitized: %v", ci.Object)
	}

	// Explicit applications.
	if objs, _, err := BackupZTP(context.Background(), ztpHub(), ztpCluster, argoNS, []string{"clusters"}); err != nil ||
		!strings.HasSuffix(kinds(objs), "Application:clusters") {
		t.Errorf("explicit app: %s, %v", kinds(objs), err)
	}
}

func TestBackupZTPOptional(t *testing.T) {
	// The pull secret is gone, and the BMHs, the ManagedCluster and the
	// Argo CD Applications cannot be read.
	c := ztpHub()
	breakList(t, c, "baremetalhosts")
	breakList(t, c, "applications")
	_ = c.Kube.CoreV1().Secrets(ztpCluster).Delete(context.Background(), "pull-secret", metav1.DeleteOptions{})
	_ = c.Dyn.Resource(kube.GVRManagedCluster).Delete(context.Background(), ztpCluster, metav1.DeleteOptions{})

	objs, notes, err := BackupZTP(context.Background(), c, ztpCluster, argoNS, nil)
	if got := kinds(objs); err != nil || got != "ClusterInstance:"+ztpCluster+",Secret:bmc-a" {
		t.Errorf("objects = %s, err = %v", got, err)
	}
	if len(notes) != 4 {
		t.Errorf("notes = %v", notes)
	}

	// A missing ClusterInstance is fatal; a missing app too.
	if _, _, err := BackupZTP(context.Background(), c, "absent", argoNS, nil); err == nil {
		t.Error("absent cluster: expected an error")
	}
	if _, _, err := BackupZTP(context.Background(), ztpHub(), ztpCluster, argoNS, []string{"absent"}); err == nil {
		t.Error("absent app: expected an error")
	}
}

func TestClusterInstanceSecrets(t *testing.T) {
	ci := ztpCI(map[string]any{"hostName": "host-b", "bmcCredentialsName": map[string]any{"name": "bmc-a"}},
		map[string]any{"hostName": "host-c", "bmcCredentialsName": map[string]any{"name": "bmc-c"}})
	if got := strings.Join(clusterInstanceSecrets(ci), ","); got != "bmc-a,bmc-c,pull-secret" {
		t.Errorf("secrets = %s", got)
	}
	if got := clusterInstanceSecrets(kubetest.Obj("v1", "ClusterInstance", "x", "x", nil)); len(got) != 0 {
		t.Errorf("empty = %v", got)
	}
}

// writeBackup writes objs into a directory the way `ztp backup` does.
func writeBackup(t *testing.T, objs ...*unstructured.Unstructured) string {
	t.Helper()
	dir := t.TempDir()
	for i, o := range objs {
		b, err := yamlx.Marshal(o.Object)
		if err != nil {
			t.Fatal(err)
		}
		name := fmt.Sprintf("%02d-%s-%s.yaml", i, o.GetKind(), o.GetName())
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestLoadBackupAndTargets(t *testing.T) {
	objs, _, err := BackupZTP(context.Background(), ztpHub(), ztpCluster, argoNS, nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := writeBackup(t, objs...)
	b, err := LoadBackup(dir)
	if err != nil || len(b.Objects) != len(objs) {
		t.Fatalf("backup = %d objects, %v", len(b.Objects), err)
	}
	if _, err := b.ClusterInstance(ztpCluster); err != nil {
		t.Errorf("ClusterInstance: %v", err)
	}
	if _, err := b.ClusterInstance("absent"); err == nil || !strings.Contains(err.Error(), "run `ocloud ztp backup absent`") {
		t.Errorf("absent: %v", err)
	}
	targets, err := b.BMCTargets(ztpCluster)
	if err != nil || len(targets) != 1 || targets[0].Host != "host-a" || targets[0].Username != "admin" || targets[0].Password != "secret" {
		t.Errorf("targets = %+v, %v", targets, err)
	}

	bad := t.TempDir()
	if err := os.WriteFile(filepath.Join(bad, "a.yaml"), []byte("a: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBackup(bad); err == nil {
		t.Error("bad yaml: expected an error")
	}
	notObject := t.TempDir()
	if err := os.WriteFile(filepath.Join(notObject, "a.yaml"), []byte("- just\n- a list\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBackup(notObject); err == nil {
		t.Error("not an object: expected an error")
	}
	if _, err := LoadBackup(filepath.Join(t.TempDir(), "absent")); err != nil {
		t.Errorf("absent dir is empty, not an error: %v", err)
	}
}

func TestBMCTargetsErrors(t *testing.T) {
	ci := ztpCI()
	cases := map[string]struct {
		ci      *unstructured.Unstructured
		secrets []*unstructured.Unstructured
		want    string
	}{
		"no bmc address": {ci: kubetest.Obj("v1", "ClusterInstance", ztpCluster, ztpCluster, map[string]any{
			"spec": map[string]any{"nodes": []any{map[string]any{"hostName": "host-b"}}},
		}), want: "no bmcAddress"},
		"no secret": {ci: ci, want: "no BMC Secret"},
		"no username": {ci: ci, secrets: []*unstructured.Unstructured{{Object: map[string]any{
			"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "bmc-a", "namespace": ztpCluster},
			"data": map[string]any{"password": b64("p")},
		}}}, want: "no username"},
		"bad base64": {ci: ci, secrets: []*unstructured.Unstructured{{Object: map[string]any{
			"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "bmc-a", "namespace": ztpCluster},
			"data": map[string]any{"username": "!!!", "password": b64("p")},
		}}}, want: "not base64"},
		"no cluster instance": {ci: kubetest.Obj("v1", "ConfigMap", ztpCluster, ztpCluster, nil), want: "no ClusterInstance"},
		"no password": {ci: ci, secrets: []*unstructured.Unstructured{{Object: map[string]any{
			"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "bmc-a", "namespace": ztpCluster},
			"data": map[string]any{"username": b64("u")},
		}}}, want: "no password"},
		"no nodes": {ci: kubetest.Obj("v1", "ClusterInstance", ztpCluster, ztpCluster, map[string]any{"spec": map[string]any{}}),
			secrets: []*unstructured.Unstructured{}, want: "has no nodes"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			b := &Backup{Objects: append([]*unstructured.Unstructured{tc.ci}, tc.secrets...)}
			if _, err := b.BMCTargets(ztpCluster); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func appSync(t *testing.T, c *kube.Clients) map[string]any {
	t.Helper()
	app, err := c.Dyn.Resource(kube.GVRApplication).Namespace(argoNS).Get(context.Background(), "clusters", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	policy, _, _ := unstructured.NestedMap(app.Object, "spec", "syncPolicy")
	return policy
}

func TestTeardownZTPDryRun(t *testing.T) {
	c := ztpHub()
	res, err := TeardownZTP(context.Background(), c, ztpCluster, TeardownOptions{ArgoNamespace: argoNS, DryRun: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := "Application:would turn off sync,ClusterInstance:would delete,ManagedCluster:would delete"; actions(res) != want {
		t.Errorf("actions = %s", actions(res))
	}
	if len(appSync(t, c)) == 0 {
		t.Error("dry run turned sync off")
	}
	if _, err := c.Dyn.Resource(kube.GVRClusterInstance).Namespace(ztpCluster).Get(context.Background(), ztpCluster, metav1.GetOptions{}); err != nil {
		t.Error("dry run deleted the ClusterInstance")
	}
}

func TestTeardownZTP(t *testing.T) {
	ctx := context.Background()
	c := ztpHub()
	res, err := TeardownZTP(ctx, c, ztpCluster, TeardownOptions{ArgoNamespace: argoNS, Apps: []string{"clusters"}}, nil)
	if err != nil || actions(res) != "Application:sync turned off,ClusterInstance:deleted,ManagedCluster:deleted" {
		t.Fatalf("res = %v, err = %v", actions(res), err)
	}
	if len(appSync(t, c)) != 0 {
		t.Error("sync still on")
	}
	if _, err := c.Dyn.Resource(kube.GVRClusterInstance).Namespace(ztpCluster).Get(ctx, ztpCluster, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("ClusterInstance still there: %v", err)
	}
	if _, err := c.Dyn.Resource(kube.GVRManagedCluster).Get(ctx, ztpCluster, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("ManagedCluster still there: %v", err)
	}

	// Already off, and missing objects are not errors.
	again, err := TeardownZTP(ctx, c, ztpCluster, TeardownOptions{ArgoNamespace: argoNS, Apps: []string{"clusters"}}, nil)
	if err != nil || actions(again) != "Application:sync already off,ClusterInstance:not found,ManagedCluster:not found" {
		t.Errorf("again = %s, %v", actions(again), err)
	}
}

func TestTeardownZTPWait(t *testing.T) {
	ctx := context.Background()
	// teardown does not delete the hosts; their finalizer does, so remove
	// them here to watch the later steps.
	noHosts := func(objs ...runtime.Object) *kube.Clients {
		c := ztpHub(objs...)
		if err := c.Dyn.Resource(kube.GVRBareMetalHost).Namespace(ztpCluster).Delete(ctx, "host-a", metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		return c
	}
	withNS := func() *kube.Clients {
		return noHosts(
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ztpCluster}},
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "other"}},
		)
	}
	opts := TeardownOptions{ArgoNamespace: argoNS, Apps: []string{"clusters"}, Wait: true, Interval: time.Millisecond, Timeout: 5 * time.Second}

	// The hosts go and the ManagedCluster goes; the namespace is not part of
	// teardown, so the wait gives up there.
	opts.Timeout = 30 * time.Millisecond
	if _, err := TeardownZTP(ctx, withNS(), ztpCluster, opts, func(string) {}); err == nil ||
		!strings.Contains(err.Error(), "namespace "+ztpCluster) {
		t.Errorf("stuck namespace: %v", err)
	}

	// With no namespace on the hub the wait completes and reports each step.
	opts.Timeout = 5 * time.Second
	var lines []string
	if _, err := TeardownZTP(ctx, noHosts(), ztpCluster, opts, func(l string) { lines = append(lines, l) }); err != nil {
		t.Fatal(err)
	}
	if want := "BareMetalHosts in " + ztpCluster + " deleted|ManagedCluster " + ztpCluster + " deleted|namespace " + ztpCluster + " deleted"; strings.Join(lines, "|") != want {
		t.Errorf("lines = %v", lines)
	}
}

func TestTeardownZTPNoApplication(t *testing.T) {
	ctx := context.Background()
	unmanaged := func() *kube.Clients {
		c := ztpHub()
		if err := c.Dyn.Resource(kube.GVRApplication).Namespace(argoNS).Delete(ctx, "clusters", metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		return c
	}
	for _, dryRun := range []bool{true, false} {
		c := unmanaged()
		res, err := TeardownZTP(ctx, c, ztpCluster, TeardownOptions{ArgoNamespace: argoNS, DryRun: dryRun}, nil)
		if err == nil || !strings.Contains(err.Error(), "--no-argo") || len(res) != 0 {
			t.Errorf("dryRun=%v: res = %s, err = %v", dryRun, actions(res), err)
		}
		if _, err := c.Dyn.Resource(kube.GVRManagedCluster).Get(ctx, ztpCluster, metav1.GetOptions{}); err != nil {
			t.Errorf("dryRun=%v: ManagedCluster deleted: %v", dryRun, err)
		}
	}

	c := unmanaged()
	opts := TeardownOptions{ArgoNamespace: argoNS, NoArgo: true}
	res, err := TeardownZTP(ctx, c, ztpCluster, opts, nil)
	if err != nil || actions(res) != "ClusterInstance:deleted,ManagedCluster:deleted" {
		t.Fatalf("--no-argo: res = %s, err = %v", actions(res), err)
	}
	// A re-run after the ClusterInstance is gone needs no flag.
	opts.NoArgo = false
	if _, err := TeardownZTP(ctx, c, ztpCluster, opts, nil); err != nil {
		t.Errorf("re-run: %v", err)
	}

	c = unmanaged()
	breakGet(t, c, "clusterinstances")
	if _, err := TeardownZTP(ctx, c, ztpCluster, opts, nil); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("unreadable ClusterInstance: %v", err)
	}
}

func TestTeardownZTPErrors(t *testing.T) {
	ctx := context.Background()
	opts := TeardownOptions{ArgoNamespace: argoNS}

	// A parent app puts the policy back.
	c := ztpHub()
	d := c.Dyn.(*dynfake.FakeDynamicClient)
	d.PrependReactor("patch", "applications", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, ztpApp("clusters", true), nil
	})
	if _, err := TeardownZTP(ctx, c, ztpCluster, opts, nil); err == nil || !strings.Contains(err.Error(), "still on") {
		t.Errorf("parent app: %v", err)
	}

	c = ztpHub()
	breakList(t, c, "applications")
	if _, err := TeardownZTP(ctx, c, ztpCluster, opts, nil); err == nil {
		t.Error("list apps: expected an error")
	}

	c = ztpHub()
	c.Dyn.(*dynfake.FakeDynamicClient).PrependReactor("delete", "clusterinstances", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "clusterinstances"}, "", errors.New("no"))
	})
	if _, err := TeardownZTP(ctx, c, ztpCluster, TeardownOptions{ArgoNamespace: argoNS, Apps: []string{"clusters"}}, nil); err == nil ||
		!strings.Contains(err.Error(), "deleting ClusterInstance") {
		t.Errorf("delete error: %v", err)
	}

	c = ztpHub()
	c.Dyn.(*dynfake.FakeDynamicClient).PrependReactor("get", "applications", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom")
	})
	if _, err := TeardownZTP(ctx, c, ztpCluster, opts, nil); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("get error: %v", err)
	}

	// The confirmation read after the patch fails.
	var gets atomic.Int32
	c = ztpHub()
	c.Dyn.(*dynfake.FakeDynamicClient).PrependReactor("get", "applications", func(k8stesting.Action) (bool, runtime.Object, error) {
		if gets.Add(1) == 1 {
			return false, nil, nil
		}
		return true, nil, errors.New("boom after patch")
	})
	if _, err := TeardownZTP(ctx, c, ztpCluster, opts, nil); err == nil || !strings.Contains(err.Error(), "boom after patch") {
		t.Errorf("re-read error: %v", err)
	}

	// The ManagedCluster read fails before deleting it.
	c = ztpHub()
	c.Dyn.(*dynfake.FakeDynamicClient).PrependReactor("get", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "managedclusters"}, "", errors.New("no"))
	})
	if _, err := TeardownZTP(ctx, c, ztpCluster, TeardownOptions{ArgoNamespace: argoNS, Apps: []string{"clusters"}}, nil); err == nil ||
		!strings.Contains(err.Error(), "reading ManagedCluster") {
		t.Errorf("managedcluster get error: %v", err)
	}

	c = ztpHub()
	c.Dyn.(*dynfake.FakeDynamicClient).PrependReactor("patch", "applications", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("denied")
	})
	if _, err := TeardownZTP(ctx, c, ztpCluster, opts, nil); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Errorf("patch error: %v", err)
	}
}

type fakeBMC struct {
	state  string
	getErr error
	setErr error
	set    []string
	// stuck accepts a reset and stays on.
	stuck bool
}

func (f *fakeBMC) PowerState(context.Context) (string, error) { return f.state, f.getErr }
func (f *fakeBMC) SetPower(_ context.Context, reset string) error {
	f.set = append(f.set, reset)
	if f.setErr == nil && !f.stuck {
		f.state = "Off"
	}
	return f.setErr
}

func TestPowerOff(t *testing.T) {
	ctx := context.Background()
	on, off := &fakeBMC{state: "On"}, &fakeBMC{state: "Off"}
	byHost := map[string]*fakeBMC{"on": on, "off": off}
	connect := func(t BMCTarget) (Power, error) {
		if t.Host == "broken" {
			return nil, errors.New("bad address")
		}
		return byHost[t.Host], nil
	}
	targets := []BMCTarget{{Host: "on", Address: "https://b1/x"}, {Host: "off", Address: "https://b2/x"}, {Host: "broken"}}

	res, err := PowerOff(ctx, targets, connect, false)
	if err == nil || !strings.Contains(err.Error(), "broken: bad address") {
		t.Errorf("err = %v", err)
	}
	if got := string(res[0].Action) + "," + string(res[1].Action) + "," + string(res[2].Action); got != "powered off,already off,failed" {
		t.Errorf("actions = %s", got)
	}
	if len(on.set) != 1 || on.set[0] != "ForceOff" || len(off.set) != 0 {
		t.Errorf("on set = %v, off set %v", on.set, off.set)
	}

	stateErr := &fakeBMC{getErr: errors.New("no bmc")}
	if _, err := PowerOff(ctx, []BMCTarget{{Host: "x"}}, func(BMCTarget) (Power, error) { return stateErr, nil }, false); err == nil {
		t.Error("state error: expected an error")
	}
	setErr := &fakeBMC{state: "On", setErr: errors.New("refused")}
	if _, err := PowerOff(ctx, []BMCTarget{{Host: "x"}}, func(BMCTarget) (Power, error) { return setErr, nil }, false); err == nil {
		t.Error("set error: expected an error")
	}
	dry := &fakeBMC{state: "On"}
	res, err = PowerOff(ctx, []BMCTarget{{Host: "x"}}, func(BMCTarget) (Power, error) { return dry, nil }, true)
	if err != nil || res[0].Action != "would power off (now On)" || len(dry.set) != 0 {
		t.Errorf("dry run = %+v, %v", res, err)
	}
}

func TestPowerOffUnconfirmed(t *testing.T) {
	interval, timeout := powerOffInterval, powerOffTimeout
	powerOffInterval, powerOffTimeout = time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { powerOffInterval, powerOffTimeout = interval, timeout })
	connect := func(bmc Power) func(BMCTarget) (Power, error) {
		return func(BMCTarget) (Power, error) { return bmc, nil }
	}
	targets := []BMCTarget{{Host: "x"}}

	res, err := PowerOff(context.Background(), targets, connect(&fakeBMC{state: "On", stuck: true}), false)
	if err == nil || !strings.Contains(err.Error(), "power state On") || res[0].Action != "failed" {
		t.Errorf("stays on: %+v, %v", res, err)
	}
	// A BMC that stops answering after the reset is not a confirmation either.
	if _, err := PowerOff(context.Background(), targets, connect(&silentBMC{}), false); err == nil ||
		!strings.Contains(err.Error(), "unreachable") {
		t.Errorf("silent: %v", err)
	}
}

// silentBMC reports On until it is reset, then fails every read.
type silentBMC struct{ reset bool }

func (s *silentBMC) PowerState(context.Context) (string, error) {
	if s.reset {
		return "", errors.New("unreachable")
	}
	return "On", nil
}

func (s *silentBMC) SetPower(context.Context, string) error {
	s.reset = true
	return nil
}

func TestRedactAddress(t *testing.T) {
	cases := map[string]string{
		"https://user:pass@bmc/x": "https://bmc/x",
		"https://bmc/x":           "https://bmc/x",
		"weird@bmc":               "weird@bmc",
	}
	for in, want := range cases {
		if got := RedactAddress(in); got != want {
			t.Errorf("redact(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRestoreSync(t *testing.T) {
	ctx := context.Background()
	c := ztpHub()
	objs, _, err := BackupZTP(ctx, c, ztpCluster, argoNS, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := &Backup{Objects: objs}

	// Sync was turned off after the backup: the backup still holds the policy.
	if _, err := TeardownZTP(ctx, c, ztpCluster, TeardownOptions{ArgoNamespace: argoNS, Apps: []string{"clusters"}}, nil); err != nil {
		t.Fatal(err)
	}
	res, err := RestoreSync(ctx, c.Dyn, b, nil, nil, true)
	if err != nil || actions(res) != "Application:would restore sync" || len(appSync(t, c)) != 0 {
		t.Errorf("dry run = %s, %v", actions(res), err)
	}
	res, err = RestoreSync(ctx, c.Dyn, b, []string{"clusters"}, nil, false)
	if err != nil || actions(res) != "Application:sync restored" {
		t.Fatalf("restore = %s, %v", actions(res), err)
	}
	if p := appSync(t, c); p["automated"] == nil {
		t.Errorf("sync not restored: %v", p)
	}

	// A backup taken with sync off needs --automated.
	offBackup := &Backup{Objects: []*unstructured.Unstructured{ztpApp("clusters", false)}}
	res, err = RestoreSync(ctx, c.Dyn, offBackup, nil, nil, false)
	if err != nil || res[0].Action != "skipped" {
		t.Errorf("skipped = %+v, %v", res, err)
	}
	res, err = RestoreSync(ctx, c.Dyn, offBackup, nil, map[string]any{"automated": map[string]any{"prune": true, "selfHeal": true}}, false)
	if err != nil || res[0].Action != "sync restored" || appSync(t, c)["automated"] == nil {
		t.Errorf("automated = %+v, %v", res, err)
	}

	if _, err := RestoreSync(ctx, c.Dyn, &Backup{}, nil, nil, false); err == nil {
		t.Error("no apps: expected an error")
	}
	if _, err := RestoreSync(ctx, c.Dyn, b, []string{"absent"}, nil, false); err == nil {
		t.Error("unknown app: expected an error")
	}
	c.Dyn.(*dynfake.FakeDynamicClient).PrependReactor("patch", "applications", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("denied")
	})
	if _, err := RestoreSync(ctx, c.Dyn, b, nil, nil, false); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Errorf("patch error: %v", err)
	}
}

func TestImportFromBackupErrors(t *testing.T) {
	second := ztpCI()
	second.SetName("other")
	noLogin := ztpCI()
	for name, tc := range map[string]struct {
		objs []*unstructured.Unstructured
		want string
	}{
		"empty":        {want: "holds 0 ClusterInstances"},
		"two clusters": {objs: []*unstructured.Unstructured{ztpCI(), second}, want: "holds 2 ClusterInstances"},
		"no secret":    {objs: []*unstructured.Unstructured{noLogin}, want: "no BMC Secret"},
	} {
		_, err := ImportFromBackup(context.Background(), kubetest.Clients(nil), writeBackup(t, tc.objs...), ImportOptions{Pool: "pool"})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := ImportFromBackup(context.Background(), kubetest.Clients(nil), "[", ImportOptions{Pool: "pool"}); err == nil {
		t.Error("bad directory: expected an error")
	}
}

func TestNodeNMState(t *testing.T) {
	for name, tc := range map[string]struct {
		node map[string]any
		want string
	}{
		"none":   {node: map[string]any{}},
		"string": {node: map[string]any{"nodeNetwork": map[string]any{"config": "interfaces: []\n"}}, want: "interfaces: []\n"},
		"object": {node: map[string]any{"nodeNetwork": map[string]any{"config": map[string]any{"mtu": int64(1500)}}}, want: "mtu: 1500\n"},
	} {
		if got, err := nodeNMState(tc.node); err != nil || got != tc.want {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
}

func TestBackupCredentialsWithoutName(t *testing.T) {
	if _, err := (&Backup{}).credentials(ztpCluster, map[string]any{"hostName": "host-a"}); err == nil ||
		!strings.Contains(err.Error(), "no bmcCredentialsName") {
		t.Errorf("err = %v", err)
	}
}

// provisionedCI is a ClusterInstance O-Cloud Manager created from a
// ProvisioningRequest.
func provisionedCI() *unstructured.Unstructured {
	ci := ztpCI()
	ci.SetLabels(map[string]string{provisioningRequestLabel: "pr-1"})
	ci.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: "clcm.openshift.io/v1alpha1", Kind: "ProvisioningRequest", Name: "pr-1", UID: "u", Controller: pointer(true),
	}})
	return ci
}

func TestZTPRefusesProvisionedSpoke(t *testing.T) {
	ctx := context.Background()
	c := ztpHub()
	if _, err := c.Dyn.Resource(kube.GVRClusterInstance).Namespace(ztpCluster).Update(ctx, provisionedCI(), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	for _, dryRun := range []bool{true, false} {
		_, err := TeardownZTP(ctx, c, ztpCluster, TeardownOptions{ArgoNamespace: argoNS, DryRun: dryRun}, nil)
		if err == nil || !strings.Contains(err.Error(), "provision delete pr-1") {
			t.Errorf("teardown dry-run=%v: %v", dryRun, err)
		}
	}
	if _, err := c.Dyn.Resource(kube.GVRClusterInstance).Namespace(ztpCluster).Get(ctx, ztpCluster, metav1.GetOptions{}); err != nil {
		t.Errorf("ClusterInstance deleted: %v", err)
	}
	if len(appSync(t, c)) == 0 {
		t.Error("sync turned off for a provisioned spoke")
	}
	if _, _, err := BackupZTP(ctx, c, ztpCluster, argoNS, nil); err == nil || !strings.Contains(err.Error(), "ProvisioningRequest pr-1") {
		t.Errorf("backup: %v", err)
	}

	// Backups drop ownerReferences; the label alone is enough.
	labelOnly := ztpCI()
	labelOnly.SetLabels(map[string]string{provisioningRequestLabel: "pr-2"})
	if err := CheckNotProvisioned(labelOnly); err == nil || !strings.Contains(err.Error(), "pr-2") {
		t.Errorf("label only: %v", err)
	}
	if err := CheckNotProvisioned(ztpCI()); err != nil {
		t.Errorf("GitOps ZTP spoke: %v", err)
	}
	if err := CheckNotProvisioned(nil); err != nil {
		t.Errorf("nil: %v", err)
	}
}
