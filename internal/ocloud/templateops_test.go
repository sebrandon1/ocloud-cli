package ocloud

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	kfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
	"github.com/sebrandon1/ocloud-cli/internal/registry"
)

const ctNS = "example"

var p422 = version.Profiles["4.22"]

func clusterTemplate(validated string, annotations map[string]any) *unstructured.Unstructured {
	obj := map[string]any{
		"metadata": map[string]any{"annotations": annotations},
		"spec": map[string]any{
			"name": "example", "version": "v1", "release": "4.22.1",
			"templateDefaults": map[string]any{
				"clusterInstanceDefaults": "example-ci-defaults-v1",
				"policyTemplateDefaults":  "example-pt-defaults-v1",
			},
			"templateParameterSchema": map[string]any{"type": "object"},
		},
	}
	if validated != "" {
		obj["status"] = map[string]any{"conditions": []any{map[string]any{
			"type": "ClusterTemplateValidated", "status": validated, "reason": "Completed", "message": "ok",
		}}}
	}
	return kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", ctNS, "example.v1", obj)
}

func imageSet(name, releaseImage string, labels map[string]any) *unstructured.Unstructured {
	return kubetest.Obj("hive.openshift.io/v1", "ClusterImageSet", "", name, map[string]any{
		"metadata": map[string]any{"labels": labels},
		"spec":     map[string]any{"releaseImage": releaseImage},
	})
}

const goodDefaults = `clusterImageSetNameRef: img4.22.1
pullSecretRef:
  name: pull-secret
extraLabels:
  ManagedCluster:
    cluster-version: v1
`

// templateHub is a hub with a complete, valid template setup.
func templateHub(defaults string, dyn ...runtime.Object) *kube.Clients {
	typed := []runtime.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ztp-" + ctNS}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "example-ci-defaults-v1", Namespace: ctNS},
			Data: map[string]string{"clusterinstance-defaults": defaults, "clusterInstallationTimeout": "150m"}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "example-pt-defaults-v1", Namespace: ctNS},
			Data: map[string]string{"policytemplate-defaults": "x: y\n"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "pull-secret", Namespace: ctNS},
			Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)}},
	}
	if len(dyn) == 0 {
		dyn = []runtime.Object{clusterTemplate("", nil), imageSet("img4.22.1", "quay.example.com/ocp/release@sha256:abc",
			map[string]any{"releaseTag": "4.22.1-x86_64"})}
	}
	return kubetest.Clients(typed, dyn...)
}

func statuses(checks []Check) string {
	var out []string
	for _, c := range checks {
		out = append(out, c.Name+"="+string(c.Status))
	}
	return strings.Join(out, ",")
}

func imagesOK(context.Context, string, []byte) error { return nil }

func TestPrecheckTemplateAllOK(t *testing.T) {
	c := templateHub(goodDefaults)
	checks := PrecheckTemplate(context.Background(), c, clusterTemplate("", nil), p422, imagesOK)
	want := "cluster instance defaults=OK,cluster-version label=OK,image set version=OK,release image=OK,policy template defaults=OK,policy namespace=OK"
	if got := statuses(checks); got != want || AnyFailed(checks) {
		t.Errorf("checks = %s", got)
	}
	// Without an image checker the release image is not checked.
	if got := statuses(PrecheckTemplate(context.Background(), c, clusterTemplate("", nil), p422, nil)); strings.Contains(got, "release image") {
		t.Errorf("checks = %s", got)
	}
}

func TestPrecheckTemplateFailures(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name, defaults, want string
		ct                   *unstructured.Unstructured
		dyn                  []runtime.Object
		images               ImageChecker
	}{
		{name: "no cluster-version", defaults: "clusterImageSetNameRef: img4.22.1\n", want: "cluster-version label=FAIL"},
		{name: "defaults not a map", defaults: "[a, b]", want: "cluster instance defaults=FAIL"},
		{name: "defaults empty", defaults: "{}", want: "cluster instance defaults=FAIL"},
		{name: "no image set ref", defaults: "extraLabels: {ManagedCluster: {cluster-version: v1}}\n", want: "image set version=FAIL"},
		{name: "image set missing", defaults: goodDefaults, want: "image set version=FAIL",
			dyn: []runtime.Object{clusterTemplate("", nil)}},
		{name: "version mismatch", defaults: goodDefaults, want: "image set version=FAIL",
			dyn: []runtime.Object{clusterTemplate("", nil), imageSet("img4.22.1", "quay.example.com/ocp/release:4.22.2-x86_64", nil)}},
		{name: "no version at all", defaults: goodDefaults, want: "image set version=FAIL",
			dyn: []runtime.Object{clusterTemplate("", nil), imageSet("img4.22.1", "quay.example.com/ocp/release@sha256:abc", nil)}},
		{name: "skip annotation", defaults: goodDefaults, want: "image set version=WARN",
			ct:  clusterTemplate("", map[string]any{"clcm.openshift.io/skip-clusterimageset-validation": "TRUE"}),
			dyn: []runtime.Object{clusterTemplate("", nil), imageSet("img4.22.1", "quay.example.com/ocp/release:4.21.0", nil)}},
		{name: "image pruned", defaults: goodDefaults, want: "release image=FAIL",
			images: func(context.Context, string, []byte) error { return fmt.Errorf("x: %w", registry.ErrNotFound) }},
		{name: "registry unreachable", defaults: goodDefaults, want: "release image=WARN",
			images: func(context.Context, string, []byte) error { return errors.New("dial tcp: timeout") }},
		{name: "no pull secret", defaults: strings.Replace(goodDefaults, "name: pull-secret", "name: other", 1), want: "release image=FAIL"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ct := tc.ct
			if ct == nil {
				ct = clusterTemplate("", nil)
			}
			images := tc.images
			if images == nil {
				images = imagesOK
			}
			checks := PrecheckTemplate(ctx, templateHub(tc.defaults, tc.dyn...), ct, p422, images)
			if got := statuses(checks); !strings.Contains(got, tc.want) {
				t.Errorf("checks = %s, want %s", got, tc.want)
			}
			if strings.HasSuffix(tc.want, "=FAIL") != AnyFailed(checks) {
				t.Errorf("AnyFailed = %v for %s", AnyFailed(checks), statuses(checks))
			}
		})
	}
}

func TestPrecheckTemplateMissingObjects(t *testing.T) {
	ctx := context.Background()
	// No ConfigMaps and no policy namespace.
	bare := kubetest.Clients(nil, clusterTemplate("", nil))
	got := statuses(PrecheckTemplate(ctx, bare, clusterTemplate("", nil), p422, nil))
	if got != "cluster instance defaults=FAIL,policy template defaults=FAIL,policy namespace=FAIL" {
		t.Errorf("checks = %s", got)
	}
	// The template references no ConfigMaps at all.
	empty := kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", ctNS, "empty", map[string]any{"spec": map[string]any{}})
	got = statuses(PrecheckTemplate(ctx, bare, empty, p422, nil))
	if !strings.HasPrefix(got, "cluster instance defaults=FAIL,policy template defaults=FAIL") {
		t.Errorf("checks = %s", got)
	}
}

func TestImageSetVersion(t *testing.T) {
	cases := map[string]*unstructured.Unstructured{
		"4.22.1":     imageSet("a", "q.example.com/r@sha256:x", map[string]any{"releaseTag": "4.22.1-x86_64"}),
		"4.22.0-rc1": imageSet("b", "q.example.com/r:4.22.0-rc1-x86_64", nil),
		"":           imageSet("c", "q.example.com/r@sha256:x", nil),
		" ":          imageSet("e", "q.example.com/r", nil),
		"4.20.3":     imageSet("d", "q.example.com/r:4.20.3", map[string]any{"releaseTag": "garbage"}),
	}
	for want, cis := range cases {
		if got := ImageSetVersion(cis); got != strings.TrimSpace(want) {
			t.Errorf("%s: got %q, want %q", cis.GetName(), got, want)
		}
	}
}

func TestListAndGetTemplates(t *testing.T) {
	other := clusterTemplate("False", nil)
	other.SetNamespace("aaa")
	c := kubetest.Clients(nil, clusterTemplate("True", nil), other,
		kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", ctNS, "aaa.v1", nil))
	infos, err := ListTemplates(context.Background(), c.Dyn, "")
	if err != nil || len(infos) != 3 {
		t.Fatalf("infos = %+v, err = %v", infos, err)
	}
	if infos[0].Namespace != "aaa" || infos[0].Validated != "False" || infos[1].Name != "aaa.v1" || infos[1].Validated != "Unknown" ||
		infos[2].Validated != "True" || infos[2].Release != "4.22.1" || infos[2].Message != "ok" {
		t.Errorf("infos = %+v", infos)
	}
	if _, err := GetTemplate(context.Background(), c.Dyn, ctNS, "absent"); err == nil {
		t.Error("expected an error")
	}

	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("list", "clustertemplates", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewInternalError(errors.New("boom"))
	})
	if _, err := ListTemplates(context.Background(), c.Dyn, ""); err == nil {
		t.Error("list error: expected an error")
	}
}

func TestParseRef(t *testing.T) {
	if ns, name, err := ParseRef("a/b"); err != nil || ns != "a" || name != "b" {
		t.Errorf("ParseRef = %q %q %v", ns, name, err)
	}
	for _, bad := range []string{"a", "/b", "a/", "a/b/c"} {
		if _, _, err := ParseRef(bad); err == nil {
			t.Errorf("ParseRef(%q): expected an error", bad)
		}
	}
}

func TestWaitValidated(t *testing.T) {
	prev := validatePoll
	validatePoll = time.Millisecond
	t.Cleanup(func() { validatePoll = prev })
	ctx := context.Background()

	info, err := WaitValidated(ctx, kubetest.Clients(nil, clusterTemplate("True", nil)).Dyn, ctNS, "example.v1", time.Second)
	if err != nil || info.Validated != "True" {
		t.Errorf("validated: %+v, %v", info, err)
	}

	failed := clusterTemplate("False", nil)
	conds, _, _ := unstructured.NestedSlice(failed.Object, "status", "conditions")
	cond, _ := conds[0].(map[string]any)
	cond["reason"], cond["message"] = "Failed", "bad schema"
	_ = unstructured.SetNestedSlice(failed.Object, conds, "status", "conditions")
	if _, err := WaitValidated(ctx, kubetest.Clients(nil, failed).Dyn, ctNS, "example.v1", time.Second); err == nil ||
		!strings.Contains(err.Error(), "bad schema") {
		t.Errorf("failed: %v", err)
	}

	if _, err := WaitValidated(ctx, kubetest.Clients(nil, clusterTemplate("", nil)).Dyn, ctNS, "example.v1", 20*time.Millisecond); err == nil ||
		!strings.Contains(err.Error(), "timed out") {
		t.Errorf("pending: %v", err)
	}
	if _, err := WaitValidated(ctx, kubetest.Clients(nil).Dyn, ctNS, "absent", time.Second); err == nil {
		t.Error("absent: expected an error")
	}
}

func TestBumpTemplate(t *testing.T) {
	ctx := context.Background()
	ct := clusterTemplate("True", map[string]any{"clcm.openshift.io/skip-clusterimageset-validation": "true"})
	_ = unstructured.SetNestedField(ct.Object, "11111111-2222-3333-4444-555555555555", "spec", "templateId")
	c := templateHub(goodDefaults, ct)
	opts := BumpOptions{Version: "v2", Release: "4.22.2", ImageSet: "img4.22.2", ClusterVersion: "v2"}

	dry := opts
	dry.DryRun = true
	res, err := BumpTemplate(ctx, c, ctNS, "example.v1", dry, p422)
	if err != nil || actions(res) != "ConfigMap:would create,ConfigMap:would create,ClusterTemplate:would create" {
		t.Fatalf("dry run = %s, %v", actions(res), err)
	}

	if _, err := BumpTemplate(ctx, c, ctNS, "example.v1", opts, p422); err != nil {
		t.Fatal(err)
	}
	next, err := GetTemplate(ctx, c.Dyn, ctNS, "example.v2")
	if err != nil {
		t.Fatal(err)
	}
	spec, _, _ := unstructured.NestedMap(next.Object, "spec")
	ciName, _, _ := unstructured.NestedString(spec, "templateDefaults", "clusterInstanceDefaults")
	if _, kept := spec["templateId"]; kept {
		t.Errorf("new template kept the original templateId: %v", spec["templateId"])
	}
	if spec["version"] != "v2" || spec["release"] != "4.22.2" || ciName != "example-ci-defaults-v2" ||
		next.GetAnnotations()["clcm.openshift.io/skip-clusterimageset-validation"] != "true" {
		t.Errorf("new template = %v", next.Object)
	}
	cm, err := c.Kube.CoreV1().ConfigMaps(ctNS).Get(ctx, "example-ci-defaults-v2", metav1.GetOptions{})
	if err != nil || !strings.Contains(cm.Data["clusterinstance-defaults"], "img4.22.2") ||
		!strings.Contains(cm.Data["clusterinstance-defaults"], "cluster-version: v2") || cm.Data["clusterInstallationTimeout"] != "150m" {
		t.Errorf("new defaults = %v, %v", cm.Data, err)
	}
	pt, err := c.Kube.CoreV1().ConfigMaps(ctNS).Get(ctx, "example-pt-defaults-v2", metav1.GetOptions{})
	if err != nil || pt.Data["policytemplate-defaults"] != "x: y\n" {
		t.Errorf("policy defaults copied unchanged = %v, %v", pt.Data, err)
	}
}

func TestBumpTemplateNames(t *testing.T) {
	// ConfigMap names without the version get it appended; no edits keeps data as is.
	ct := clusterTemplate("", nil)
	_ = unstructured.SetNestedField(ct.Object, "ci-defaults", "spec", "templateDefaults", "clusterInstanceDefaults")
	unstructured.RemoveNestedField(ct.Object, "spec", "templateDefaults", "policyTemplateDefaults")
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "ci-defaults", Namespace: ctNS}, Data: map[string]string{"clusterinstance-defaults": "a: b\n"}}
	c := kubetest.Clients([]runtime.Object{cm}, ct)
	res, err := BumpTemplate(context.Background(), c, ctNS, "example.v1", BumpOptions{Version: "v2"}, p422)
	if err != nil || len(res) != 2 || res[0].Name != "ci-defaults-v2" {
		t.Errorf("res = %+v, %v", res, err)
	}
}

func TestBumpTemplateErrors(t *testing.T) {
	ctx := context.Background()
	c := templateHub(goodDefaults)
	for name, opts := range map[string]BumpOptions{
		"bad version":  {Version: "V2!"},
		"same version": {Version: "v1"},
	} {
		if _, err := BumpTemplate(ctx, c, ctNS, "example.v1", opts, p422); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	if _, err := BumpTemplate(ctx, c, ctNS, "absent", BumpOptions{Version: "v2"}, p422); err == nil {
		t.Error("absent template: expected an error")
	}
	if _, err := BumpTemplate(ctx, kubetest.Clients(nil, clusterTemplate("", nil)), ctNS, "example.v1", BumpOptions{Version: "v2"}, p422); err == nil {
		t.Error("missing ConfigMap: expected an error")
	}
	bad := templateHub("not: [yaml")
	if _, err := BumpTemplate(ctx, bad, ctNS, "example.v1", BumpOptions{Version: "v2", ImageSet: "x"}, p422); err == nil {
		t.Error("unparsable defaults: expected an error")
	}
	// The ManagedCluster labels are not a map, so the label cannot be set.
	odd := templateHub("extraLabels: {ManagedCluster: oops}\n")
	if _, err := BumpTemplate(ctx, odd, ctNS, "example.v1", BumpOptions{Version: "v2", ClusterVersion: "v2"}, p422); err == nil {
		t.Error("bad label map: expected an error")
	}
}

func TestPrecheckPullSecretReadError(t *testing.T) {
	c := templateHub(goodDefaults)
	k, ok := c.Kube.(*kfake.Clientset)
	if !ok {
		t.Fatal("unexpected typed client")
	}
	k.PrependReactor("get", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(corev1.Resource("secrets"), "pull-secret", errors.New("no"))
	})
	got := statuses(PrecheckTemplate(context.Background(), c, clusterTemplate("", nil), p422, imagesOK))
	if !strings.Contains(got, "release image=FAIL") {
		t.Errorf("checks = %s", got)
	}
}

func TestRegistryImageChecker(t *testing.T) {
	if err := RegistryImageChecker(context.Background(), "quay.example.com/r:1", []byte("{")); err == nil {
		t.Error("bad pull secret: expected an error")
	}
	if err := RegistryImageChecker(context.Background(), "no-host:1", []byte(`{"auths":{}}`)); err == nil {
		t.Error("bad image: expected an error")
	}
}
