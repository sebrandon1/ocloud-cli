package ocloud

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func hwProfileObj(name string) *unstructured.Unstructured {
	return kubetest.Obj("clcm.openshift.io/v1alpha1", "HardwareProfile", "oran-o2ims", name, map[string]any{
		"spec": map[string]any{
			"bios":         map[string]any{"attributes": map[string]any{"SysProfile": "Custom", "WorkloadProfile": "Telco"}},
			"biosFirmware": map[string]any{"version": "2.7.5", "url": "https://f.example.com/bios.bin"},
			"bmcFirmware":  map[string]any{"version": "7.20", "url": "https://f.example.com/bmc.bin"},
			"nicFirmware": []any{
				map[string]any{"version": "22.36", "url": "https://f.example.com/mlx.bin"},
			},
			"firmwareImages": []any{"img-a"},
		},
	})
}

func TestListAndGetHardwareProfiles(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil, hwProfileObj("b"), hwProfileObj("a"))
	profiles, err := ListHardwareProfiles(ctx, c.Dyn, "")
	if err != nil || len(profiles) != 2 || profiles[0].Name != "a" {
		t.Fatalf("profiles = %+v, %v", profiles, err)
	}
	p := profiles[0]
	if p.BIOSAttributes["SysProfile"] != "Custom" || p.BIOSFirmware != "2.7.5" || p.BMCFirmware != "7.20" ||
		len(p.NICFirmware) != 1 || p.NICFirmware[0] != "22.36" || len(p.FirmwareImages) != 1 {
		t.Errorf("profile = %+v", p)
	}
	if _, err := GetHardwareProfile(ctx, c.Dyn, "a"); err != nil {
		t.Errorf("get: %v", err)
	}
	if _, err := GetHardwareProfile(ctx, c.Dyn, "absent"); err == nil || !strings.Contains(err.Error(), "no HardwareProfile") {
		t.Errorf("absent: %v", err)
	}
	if _, err := ListHardwareProfiles(ctx, failingList(t, "hardwareprofiles"), ""); err == nil {
		t.Error("list error: expected an error")
	}
	if _, err := GetHardwareProfile(ctx, failingList(t, "hardwareprofiles"), "a"); err == nil {
		t.Error("get list error: expected an error")
	}
	if ReportHardwareProfile(hwProfileObj("a")).Name != "a" {
		t.Error("report")
	}
	loose := hwProfileObj("loose")
	_ = unstructured.SetNestedSlice(loose.Object, []any{"not-a-map"}, "spec", "nicFirmware")
	if len(ListHardwareProfiles2(t, loose)) != 1 {
		t.Error("loose nic firmware")
	}
	empty := hwProfileObj("empty")
	unstructured.RemoveNestedField(empty.Object, "spec", "firmwareImages")
	unstructured.RemoveNestedField(empty.Object, "spec", "bios", "attributes")
	if p := ReportHardwareProfile(empty); p.FirmwareImages != nil || p.BIOSAttributes != nil {
		t.Errorf("empty = %+v", p)
	}
}

func TestHardwareProfileUsage(t *testing.T) {
	ctx := context.Background()
	ct := clusterTemplate("True", nil)
	defaults := "nodeGroups:\n  - name: master\n    hwProfile: p1\n    nodes: []\n"
	typed := []runtime.Object{
		cmObj("example-ci-defaults-v1", "example", map[string]string{"clusterinstance-defaults": defaults}),
		cmObj("bad-defaults", "example", map[string]string{"clusterinstance-defaults": "[oops"}),
	}
	// A template pointing at a missing ConfigMap is skipped.
	missing := clusterTemplate("True", nil)
	_ = unstructured.SetNestedField(missing.Object, "absent-cm", "spec", "templateDefaults", "clusterInstanceDefaults")
	missing.SetName("missing")

	an := kubetest.Obj("clcm.openshift.io/v1alpha1", "AllocatedNode", "oran-o2ims", "node-a", map[string]any{
		"status": map[string]any{"hwProfile": "p1"},
	})
	anSpec := kubetest.Obj("clcm.openshift.io/v1alpha1", "AllocatedNode", "oran-o2ims", "node-b", map[string]any{
		"spec": map[string]any{"hwProfile": "p1"},
	})
	other := kubetest.Obj("clcm.openshift.io/v1alpha1", "AllocatedNode", "oran-o2ims", "node-c", map[string]any{
		"status": map[string]any{"hwProfile": "p2"},
	})
	// A template with no defaults, and one whose defaults do not parse.
	noDefaults := clusterTemplate("True", nil)
	noDefaults.SetName("no-defaults")
	unstructured.RemoveNestedField(noDefaults.Object, "spec", "templateDefaults")
	badRef := clusterTemplate("True", nil)
	badRef.SetName("badref")
	_ = unstructured.SetNestedField(badRef.Object, "bad-defaults", "spec", "templateDefaults", "clusterInstanceDefaults")
	c := kubetest.Clients(typed, ct, missing, noDefaults, badRef, an, anSpec, other)
	users, err := HardwareProfileUsage(ctx, c, "p1")
	if err != nil {
		t.Fatal(err)
	}
	want := "AllocatedNode node-a,AllocatedNode node-b,ClusterTemplate example.v1"
	if strings.Join(users, ",") != want {
		t.Errorf("users = %v", users)
	}
	if users, err := HardwareProfileUsage(ctx, c, "absent"); err != nil || len(users) != 0 {
		t.Errorf("unused = %v, %v", users, err)
	}
	failing := kubetest.Clients(nil)
	breakList(t, failing, "clustertemplates")
	if _, err := HardwareProfileUsage(ctx, failing, "p1"); err == nil {
		t.Error("template list error: expected an error")
	}
	failing2 := kubetest.Clients(nil)
	breakList(t, failing2, "allocatednodes")
	if _, err := HardwareProfileUsage(ctx, failing2, "p1"); err == nil {
		t.Error("node list error: expected an error")
	}
}

func TestReferencesProfile(t *testing.T) {
	tree := map[string]any{"nodeGroups": []any{map[string]any{"hwProfile": "p1"}}}
	if !referencesProfile(tree, "p1") || referencesProfile(tree, "p2") {
		t.Error("walk")
	}
	if referencesProfile("string", "p1") {
		t.Error("scalar")
	}
}

func TestValidateHardwareProfile(t *testing.T) {
	good := hwProfileObj("good")
	unstructured.RemoveNestedField(good.Object, "spec", "firmwareImages")
	if got := statuses(ValidateHardwareProfile(good)); got != "bios=OK,firmware urls=OK,firmware components=OK" {
		t.Errorf("good = %s", got)
	}

	noBios := hwProfileObj("x")
	unstructured.RemoveNestedField(noBios.Object, "spec", "bios")
	if got := statuses(ValidateHardwareProfile(noBios)); !strings.HasPrefix(got, "bios=FAIL") {
		t.Errorf("no bios = %s", got)
	}

	badURL := hwProfileObj("x")
	_ = unstructured.SetNestedField(badURL.Object, "firmware.bin", "spec", "biosFirmware", "url")
	_ = unstructured.SetNestedSlice(badURL.Object, []any{"not-a-map", map[string]any{"url": "ftp://x"}}, "spec", "nicFirmware")
	checks := ValidateHardwareProfile(badURL)
	if got := statuses(checks); !strings.Contains(got, "firmware urls=FAIL") || !strings.Contains(checks[1].Detail, "not an absolute") {
		t.Errorf("urls = %s", got)
	}

	dupes := hwProfileObj("x")
	_ = unstructured.SetNestedStringSlice(dupes.Object, []string{"a", "a"}, "spec", "firmwareImages")
	_ = unstructured.SetNestedSlice(dupes.Object, []any{
		map[string]any{"version": "1"}, map[string]any{"version": "1"},
	}, "spec", "nicFirmware")
	checks = ValidateHardwareProfile(dupes)
	if got := statuses(checks); !strings.Contains(got, "firmware components=FAIL") ||
		!strings.Contains(checks[2].Detail, "firmwareImages a") || !strings.Contains(checks[2].Detail, "nicFirmware 1") {
		t.Errorf("dupes = %+v", checks)
	}
}

func TestApplyHardwareProfile(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil)
	obj := hwProfileObj("p1")

	if res, err := ApplyHardwareProfile(ctx, c.Dyn, obj, true); err != nil || res.Action != "would create" {
		t.Errorf("dry run: %+v, %v", res, err)
	}
	if res, err := ApplyHardwareProfile(ctx, c.Dyn, obj, false); err != nil || res.Action != "created" {
		t.Errorf("create: %+v, %v", res, err)
	}
	if res, err := ApplyHardwareProfile(ctx, c.Dyn, hwProfileObj("p1"), false); err != nil || res.Action != "unchanged" {
		t.Errorf("unchanged: %+v, %v", res, err)
	}
	changed := hwProfileObj("p1")
	_ = unstructured.SetNestedField(changed.Object, "7.21", "spec", "bmcFirmware", "version")
	if res, err := ApplyHardwareProfile(ctx, c.Dyn, changed, true); err != nil || res.Action != "would update" {
		t.Errorf("dry update: %+v, %v", res, err)
	}
	if res, err := ApplyHardwareProfile(ctx, c.Dyn, changed, false); err != nil || res.Action != "updated" {
		t.Errorf("update: %+v, %v", res, err)
	}

	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("create", "hardwareprofiles", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewBadRequest("no")
	})
	if _, err := ApplyHardwareProfile(ctx, c.Dyn, hwProfileObj("new"), false); err == nil {
		t.Error("create error: expected an error")
	}
	d.PrependReactor("update", "hardwareprofiles", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewBadRequest("no")
	})
	changed2 := hwProfileObj("p1")
	_ = unstructured.SetNestedField(changed2.Object, "9.9", "spec", "bmcFirmware", "version")
	if _, err := ApplyHardwareProfile(ctx, c.Dyn, changed2, false); err == nil {
		t.Error("update error: expected an error")
	}
	d.PrependReactor("get", "hardwareprofiles", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(kube.GVRHardwareProfile.GroupResource(), "", nil)
	})
	if _, err := ApplyHardwareProfile(ctx, c.Dyn, obj, false); err == nil {
		t.Error("get error: expected an error")
	}
	// The spec that cannot be marshalled is compared with a readable one.
	compare := kubetest.Clients(nil, hwProfileObj("p1"))
	bad := hwProfileObj("p1")
	bad.Object["spec"] = map[string]any{"f": func() {}}
	if _, err := ApplyHardwareProfile(ctx, compare.Dyn, bad, false); err == nil {
		t.Error("compare error: expected an error")
	}
}

func TestDeleteHardwareProfile(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil, hwProfileObj("p1"))
	if res, err := DeleteHardwareProfile(ctx, c, "p1", true); err != nil || res[0].Action != "would delete" {
		t.Errorf("dry run: %+v, %v", res, err)
	}
	// A NAMESPACE/NAME reference resolves to the same profile.
	if res, err := DeleteHardwareProfile(ctx, c, "oran-o2ims/p1", true); err != nil || res[0].Action != "would delete" {
		t.Errorf("qualified dry run: %+v, %v", res, err)
	}
	if _, err := DeleteHardwareProfile(ctx, c, "absent", false); err == nil {
		t.Error("absent: expected an error")
	}
	used := kubetest.Clients([]runtime.Object{
		cmObj("ci", "oran-o2ims", map[string]string{"clusterinstance-defaults": "hwProfile: p1\n"}),
	}, hwProfileObj("p1"), clusterTemplateForProfiles("ci"))
	if _, err := DeleteHardwareProfile(ctx, used, "p1", false); err == nil || !strings.Contains(err.Error(), "still used by") {
		t.Errorf("used: %v", err)
	}
	// The in-use check must also fire for a NAMESPACE/NAME reference.
	if _, err := DeleteHardwareProfile(ctx, used, "oran-o2ims/p1", false); err == nil || !strings.Contains(err.Error(), "still used by") {
		t.Errorf("used, qualified: %v", err)
	}
	broken := kubetest.Clients(nil, hwProfileObj("p4"))
	breakList(t, broken, "clustertemplates")
	if _, err := DeleteHardwareProfile(ctx, broken, "p4", false); err == nil {
		t.Error("usage error: expected an error")
	}
	if res, err := DeleteHardwareProfile(ctx, c, "p1", false); err != nil || res[0].Action != "deleted" {
		t.Errorf("delete: %+v, %v", res, err)
	}
	c2 := kubetest.Clients(nil, hwProfileObj("p2"))
	d := c2.Dyn.(*dynfake.FakeDynamicClient)
	d.PrependReactor("delete", "hardwareprofiles", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(kube.GVRHardwareProfile.GroupResource(), "p2", nil)
	})
	if _, err := DeleteHardwareProfile(ctx, c2, "p2", false); err == nil {
		t.Error("delete error: expected an error")
	}
	// Already gone counts as deleted.
	c3 := kubetest.Clients(nil, hwProfileObj("p3"))
	d3 := c3.Dyn.(*dynfake.FakeDynamicClient)
	d3.PrependReactor("delete", "hardwareprofiles", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(kube.GVRHardwareProfile.GroupResource(), "p3")
	})
	if res, err := DeleteHardwareProfile(ctx, c3, "p3", false); err != nil || res[0].Action != "deleted" {
		t.Errorf("already gone: %+v, %v", res, err)
	}
}

func TestLoadHardwareProfile(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	good := write("good.yaml", `apiVersion: clcm.openshift.io/v1alpha1
kind: HardwareProfile
metadata: {name: p1, namespace: oran-o2ims}
spec:
  bios: {attributes: {SysProfile: Custom}}
`)
	if u, err := LoadHardwareProfile(good); err != nil || u.GetName() != "p1" {
		t.Errorf("good = %v, %v", u, err)
	}
	cases := map[string]string{
		"bad yaml":   "a: [",
		"wrong kind": "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: x, namespace: y}\n",
		"no ns":      "apiVersion: clcm.openshift.io/v1alpha1\nkind: HardwareProfile\nmetadata: {name: x}\n",
	}
	for name, body := range cases {
		if _, err := LoadHardwareProfile(write(strings.ReplaceAll(name, " ", "-")+".yaml", body)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	if _, err := LoadHardwareProfile(filepath.Join(dir, "absent.yaml")); err == nil {
		t.Error("absent: expected an error")
	}
	if _, err := LoadHardwareProfile(write("list.yaml", "- just\n- a list\n")); err == nil {
		t.Error("not an object: expected an error")
	}
}

// The examples must pass validation for both releases.
// ListHardwareProfiles2 lists one profile from a fake hub.
func ListHardwareProfiles2(t *testing.T, objs ...runtime.Object) []HardwareProfileInfo {
	t.Helper()
	profiles, err := ListHardwareProfiles(context.Background(), kubetest.Clients(nil, objs...).Dyn, "")
	if err != nil {
		t.Fatal(err)
	}
	return profiles
}

func TestHardwareProfileExamples(t *testing.T) {
	for _, name := range []string{"hardwareprofile-4.22.yaml", "hardwareprofile-5.1.yaml"} {
		u, err := LoadHardwareProfile(filepath.Join("..", "..", "examples", name))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if checks := ValidateHardwareProfile(u); AnyFailed(checks) {
			t.Errorf("%s: %+v", name, checks)
		}
	}
}

func TestFirmwareCatalogs(t *testing.T) {
	ctx := context.Background()
	catalog := kubetest.Obj("clcm.openshift.io/v1alpha1", "FirmwareCatalog", "oran-o2ims", "dell", map[string]any{
		"spec": map[string]any{"images": []any{
			map[string]any{"name": "dell-bios-2.7.5", "component": "bios", "version": "2.7.5"},
			"not-a-map",
		}},
		"status": map[string]any{"imageStatuses": []any{
			map[string]any{"name": "dell-bios-2.7.5", "valid": true},
			"not-a-map",
		}},
	})
	c := kubetest.Clients(nil, catalog)
	catalogs, err := ListFirmwareCatalogs(ctx, c.Dyn)
	if err != nil || len(catalogs) != 1 {
		t.Fatalf("catalogs = %+v, %v", catalogs, err)
	}
	if catalogs[0].Namespace != "oran-o2ims" {
		t.Errorf("namespace = %q", catalogs[0].Namespace)
	}
	if len(catalogs[0].Images) != 1 || catalogs[0].Images[0].Component != "bios" || catalogs[0].Status["dell-bios-2.7.5"] != "valid=true" {
		t.Errorf("catalog = %+v", catalogs[0])
	}
	if _, err := GetFirmwareCatalog(ctx, c.Dyn, "oran-o2ims", "dell"); err != nil {
		t.Errorf("get: %v", err)
	}
	if _, err := GetFirmwareCatalog(ctx, c.Dyn, "oran-o2ims", "absent"); err == nil || !strings.Contains(err.Error(), "no FirmwareCatalog absent in namespace oran-o2ims") {
		t.Errorf("absent: %v", err)
	}
	// A namespaced Get reports a catalog in another namespace as missing, so
	// the error says where it was found.
	if _, err := GetFirmwareCatalog(ctx, c.Dyn, "other-ns", "dell"); err == nil || !strings.Contains(err.Error(), "found in oran-o2ims") {
		t.Errorf("other namespace: %v", err)
	}
	// A miss whose cluster-wide lookup also fails still names the namespace.
	if _, err := GetFirmwareCatalog(ctx, failingList(t, "firmwarecatalogs"), "oran-o2ims", "dell"); err == nil ||
		!strings.Contains(err.Error(), "no FirmwareCatalog dell in namespace oran-o2ims") {
		t.Errorf("miss with failed lookup: %v", err)
	}
	if _, err := ListFirmwareCatalogs(ctx, failingList(t, "firmwarecatalogs")); err == nil {
		t.Error("list error: expected an error")
	}
	// The namespace sorts first, then the name within it.
	sameNS := kubetest.Obj("clcm.openshift.io/v1alpha1", "FirmwareCatalog", "oran-o2ims", "abc", nil)
	otherNS := kubetest.Obj("clcm.openshift.io/v1alpha1", "FirmwareCatalog", "zzz-ns", "a-catalog", nil)
	if catalogs, err := ListFirmwareCatalogs(ctx, kubetest.Clients(nil, catalog, otherNS, sameNS).Dyn); err != nil ||
		len(catalogs) != 3 || catalogs[0].Name != "abc" || catalogs[1].Name != "dell" || catalogs[2].Name != "a-catalog" {
		t.Errorf("sorted = %+v, %v", catalogs, err)
	}
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("get", "firmwarecatalogs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(kube.GVRFirmwareCatalog.GroupResource(), "", nil)
	})
	if _, err := GetFirmwareCatalog(ctx, c.Dyn, "oran-o2ims", "dell"); err == nil {
		t.Error("get error: expected an error")
	}
}

// cmObj builds a typed ConfigMap.
func cmObj(name, ns string, data map[string]string) runtime.Object {
	return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}, Data: data}
}

// clusterTemplateForProfiles is a template whose defaults use one ConfigMap.
func clusterTemplateForProfiles(cm string) *unstructured.Unstructured {
	ct := clusterTemplate("True", nil)
	ct.SetNamespace("oran-o2ims")
	_ = unstructured.SetNestedField(ct.Object, cm, "spec", "templateDefaults", "clusterInstanceDefaults")
	return ct
}
