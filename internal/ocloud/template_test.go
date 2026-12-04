package ocloud

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	kfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func templateObjs(spec map[string]any) []*unstructured.Unstructured {
	return []*unstructured.Unstructured{
		kubetest.Obj("v1", "Namespace", "", "example", nil),
		kubetest.Obj("v1", "Secret", "example", "pull-secret", map[string]any{
			"type": "kubernetes.io/dockerconfigjson",
			"data": map[string]any{".dockerconfigjson": "e30="},
		}),
		kubetest.Obj("v1", "ConfigMap", "example", "example-defaults-v1", map[string]any{
			"data": map[string]any{"clusterinstance-defaults": "baseDomain: example.com\n"},
		}),
		kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "example", "example.v1", map[string]any{"spec": spec}),
	}
}

func actions(results []Result) string {
	var out []string
	for _, r := range results {
		out = append(out, r.Kind+":"+string(r.Action))
	}
	return strings.Join(out, ",")
}

func TestApplyTemplateObjects(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil)
	objs := templateObjs(map[string]any{"name": "example", "version": "v1"})

	res, err := ApplyTemplateObjects(ctx, c, objs, true)
	if err != nil || actions(res) != "Namespace:would create,Secret:would create,ConfigMap:would create,ClusterTemplate:would create" {
		t.Fatalf("dry run = %s, %v", actions(res), err)
	}

	res, err = ApplyTemplateObjects(ctx, c, objs, false)
	if err != nil || actions(res) != "Namespace:created,Secret:created,ConfigMap:created,ClusterTemplate:created" {
		t.Fatalf("create = %s, %v", actions(res), err)
	}
	secret, err := c.Kube.CoreV1().Secrets("example").Get(ctx, "pull-secret", metav1.GetOptions{})
	if err != nil || string(secret.Data[".dockerconfigjson"]) != "{}" || secret.Type != corev1.SecretTypeDockerConfigJson {
		t.Errorf("secret = %+v, %v", secret, err)
	}

	res, err = ApplyTemplateObjects(ctx, c, objs, false)
	if err != nil || actions(res) != "Namespace:unchanged,Secret:unchanged,ConfigMap:unchanged,ClusterTemplate:unchanged" {
		t.Fatalf("re-apply = %s, %v", actions(res), err)
	}

	changed := templateObjs(map[string]any{"name": "example", "version": "v1", "release": "4.22.1"})
	_ = unstructured.SetNestedField(changed[2].Object, "baseDomain: example.org\n", "data", "clusterinstance-defaults")
	res, err = ApplyTemplateObjects(ctx, c, changed, true)
	if err != nil || actions(res) != "Namespace:unchanged,Secret:unchanged,ConfigMap:would update,ClusterTemplate:would update" {
		t.Fatalf("dry-run update = %s, %v", actions(res), err)
	}
	res, err = ApplyTemplateObjects(ctx, c, changed, false)
	if err != nil || actions(res) != "Namespace:unchanged,Secret:unchanged,ConfigMap:updated,ClusterTemplate:updated" {
		t.Fatalf("update = %s, %v", actions(res), err)
	}
}

func TestApplyTemplateObjectsRefusesImmutableAndValidated(t *testing.T) {
	ctx := context.Background()
	immutable := true
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "example-defaults-v1", Namespace: "example"},
		Data:       map[string]string{"clusterinstance-defaults": "old\n"},
		Immutable:  &immutable,
	}
	c := kubetest.Clients([]runtime.Object{cm})
	_, err := ApplyTemplateObjects(ctx, c, templateObjs(nil)[2:3], false)
	if err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Errorf("immutable ConfigMap err = %v", err)
	}

	validated := kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "example", "example.v1", map[string]any{
		"spec":   map[string]any{"name": "example"},
		"status": map[string]any{"conditions": []any{map[string]any{"type": "ClusterTemplateValidated", "status": "True"}}},
	})
	c = kubetest.Clients(nil, validated)
	_, err = ApplyTemplateObjects(ctx, c, templateObjs(map[string]any{"name": "changed"})[3:], false)
	if err == nil || !strings.Contains(err.Error(), "already validated") {
		t.Errorf("validated template err = %v", err)
	}
}

func TestTemplateValidated(t *testing.T) {
	cases := map[string]struct {
		status map[string]any
		want   bool
	}{
		"no status":     {nil, false},
		"validated":     {map[string]any{"conditions": []any{map[string]any{"type": "ClusterTemplateValidated", "status": "True"}}}, true},
		"not validated": {map[string]any{"conditions": []any{"junk", map[string]any{"type": "ClusterTemplateValidated", "status": "False"}}}, false},
		"other only":    {map[string]any{"conditions": []any{map[string]any{"type": "Other", "status": "True"}}}, false},
	}
	for name, tc := range cases {
		u := kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "example", "t", map[string]any{"status": tc.status})
		if got := templateValidated(u); got != tc.want {
			t.Errorf("%s: got %v", name, got)
		}
	}
}

func TestApplyTemplateObjectsErrors(t *testing.T) {
	ctx := context.Background()
	boom := apierrors.NewInternalError(errors.New("boom"))

	if _, err := ApplyTemplateObjects(ctx, kubetest.Clients(nil), []*unstructured.Unstructured{
		kubetest.Obj("v1", "Pod", "example", "p", nil),
	}, false); err == nil || !strings.Contains(err.Error(), "unexpected kind Pod") {
		t.Errorf("unexpected kind err = %v", err)
	}

	badSecret := kubetest.Obj("v1", "Secret", "example", "s", map[string]any{"data": "not-a-map"})
	if _, err := ApplyTemplateObjects(ctx, kubetest.Clients(nil), []*unstructured.Unstructured{badSecret}, false); err == nil {
		t.Error("bad secret: expected an error")
	}
	badCM := kubetest.Obj("v1", "ConfigMap", "example", "c", map[string]any{"data": "not-a-map"})
	if _, err := ApplyTemplateObjects(ctx, kubetest.Clients(nil), []*unstructured.Unstructured{badCM}, false); err == nil {
		t.Error("bad ConfigMap: expected an error")
	}

	// ConfigMap API errors on get, create and update.
	for _, verb := range []string{"get", "create", "update"} {
		c := kubetest.Clients(nil)
		k, ok := c.Kube.(*kfake.Clientset)
		if !ok {
			t.Fatal("unexpected typed client")
		}
		if verb == "update" {
			if _, err := ApplyTemplateObjects(ctx, c, templateObjs(nil)[2:3], false); err != nil {
				t.Fatal(err)
			}
		}
		k.PrependReactor(verb, "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, boom })
		objs := templateObjs(nil)[2:3]
		_ = unstructured.SetNestedField(objs[0].Object, "changed\n", "data", "clusterinstance-defaults")
		if _, err := ApplyTemplateObjects(ctx, c, objs, false); err == nil {
			t.Errorf("ConfigMap %s: expected an error", verb)
		}
	}

	// ClusterTemplate API errors on get, create and update.
	for _, verb := range []string{"get", "create", "update"} {
		var c = kubetest.Clients(nil)
		if verb == "update" {
			c = kubetest.Clients(nil, kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "example", "example.v1",
				map[string]any{"spec": map[string]any{"name": "old"}}))
		}
		d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
		if !ok {
			t.Fatal("unexpected dynamic client")
		}
		d.PrependReactor(verb, "clustertemplates", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, boom })
		if _, err := ApplyTemplateObjects(ctx, c, templateObjs(map[string]any{"name": "new"})[3:], false); err == nil {
			t.Errorf("ClusterTemplate %s: expected an error", verb)
		}
	}
}

func TestUpsertConfigMapExplicitlyMutable(t *testing.T) {
	// immutable: false behaves like unset: the ConfigMap is updated.
	mutable := false
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "example-defaults-v1", Namespace: "example"},
		Data:       map[string]string{"clusterinstance-defaults": "old\n"},
		Immutable:  &mutable,
	}
	res, err := ApplyTemplateObjects(context.Background(), kubetest.Clients([]runtime.Object{cm}), templateObjs(nil)[2:3], false)
	if err != nil || actions(res) != "ConfigMap:updated" {
		t.Errorf("res = %s, err = %v", actions(res), err)
	}
}
