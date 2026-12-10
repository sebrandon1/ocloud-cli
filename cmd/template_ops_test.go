package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

// templateHub is a hub with one validated template and everything it needs.
func templateHub(validated bool) *kube.Clients {
	status := map[string]any{}
	if validated {
		status["conditions"] = []any{map[string]any{"type": "ClusterTemplateValidated", "status": "True", "reason": "Completed", "message": "ok"}}
	}
	ct := kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "example", "example.v1", map[string]any{
		"spec": map[string]any{
			"name": "example", "version": "v1", "release": "4.22.1",
			"templateDefaults": map[string]any{
				"clusterInstanceDefaults": "example-ci-defaults-v1",
				"policyTemplateDefaults":  "example-pt-defaults-v1",
			},
			"templateParameterSchema": map[string]any{"type": "object", "required": []any{"nodeClusterName"}},
		},
		"status": status,
	})
	cis := kubetest.Obj("hive.openshift.io/v1", "ClusterImageSet", "", "img4.22.1", map[string]any{
		"spec": map[string]any{"releaseImage": "quay.example.com/ocp/release:4.22.1-x86_64"},
	})
	csv := kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "oran-o2ims", "o-cloud-manager.v4.22.3", map[string]any{
		"spec": map[string]any{"version": "4.22.3"}, "status": map[string]any{"phase": "Succeeded"},
	})
	typed := []runtime.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ztp-example"}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "example-ci-defaults-v1", Namespace: "example"},
			Data: map[string]string{"clusterinstance-defaults": "clusterImageSetNameRef: img4.22.1\nextraLabels:\n  ManagedCluster:\n    cluster-version: v1\n"}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "example-pt-defaults-v1", Namespace: "example"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "pull-secret", Namespace: "example"}},
	}
	return kubetest.Clients(typed, ct, cis, csv)
}

func useImageChecker(t *testing.T, fn ocloud.ImageChecker) {
	t.Helper()
	prev := imageChecker
	imageChecker = fn
	t.Cleanup(func() { imageChecker = prev })
}

func TestTemplateList(t *testing.T) {
	useClients(t, templateHub(true))
	out := mustRun(t, "template", "list")
	if !strings.Contains(out, "example.v1") || !strings.Contains(out, "Completed") {
		t.Errorf("list:\n%s", out)
	}
	var infos []ocloud.TemplateInfo
	if err := json.Unmarshal([]byte(mustRun(t, "template", "list", "-o", "json")), &infos); err != nil || len(infos) != 1 {
		t.Errorf("json = %v, %v", infos, err)
	}
	if out := mustRun(t, "template", "list", "-o", "yaml"); !strings.Contains(out, "validated: \"True\"") {
		t.Errorf("yaml:\n%s", out)
	}

	useClients(t, kubetest.Clients(nil))
	if out := mustRun(t, "template", "list", "-n", "absent"); !strings.Contains(out, "(none)") {
		t.Errorf("empty:\n%s", out)
	}
}

func TestTemplateShowAndSchema(t *testing.T) {
	useClients(t, templateHub(true))
	if out := mustRun(t, "template", "show", "example/example.v1"); !strings.Contains(out, "kind: ClusterTemplate") {
		t.Errorf("show:\n%s", out)
	}
	out := mustRun(t, "template", "schema", "example/example.v1", "-o", "json")
	var schema map[string]any
	if err := json.Unmarshal([]byte(out), &schema); err != nil || schema["type"] != "object" {
		t.Errorf("schema = %s, %v", out, err)
	}
	if out := mustRun(t, "template", "show", "example.v1"); !strings.Contains(out, "kind: ClusterTemplate") {
		t.Errorf("show by bare name:\n%s", out)
	}
	for _, args := range [][]string{{"show", "absent"}, {"schema", "example/absent"}} {
		if _, err := run(t, append([]string{"template"}, args...)...); err == nil {
			t.Errorf("%v: expected an error", args)
		}
	}
}

func TestTemplateValidate(t *testing.T) {
	useImageChecker(t, func(context.Context, string, []byte) error { return nil })
	useClients(t, templateHub(true))
	out := mustRun(t, "template", "validate", "example/example.v1", "--wait", "--timeout", "1s")
	if strings.Contains(out, "FAIL") || !strings.Contains(out, "release image") || !strings.Contains(out, "operator validation") {
		t.Errorf("validate:\n%s", out)
	}

	// --skip-image-check never calls the registry.
	useImageChecker(t, func(context.Context, string, []byte) error { t.Error("registry called"); return nil })
	out = mustRun(t, "template", "validate", "example/example.v1", "--skip-image-check", "-o", "json")
	if strings.Contains(out, "release image") {
		t.Errorf("skip:\n%s", out)
	}
}

func TestTemplateValidateFailures(t *testing.T) {
	useImageChecker(t, func(context.Context, string, []byte) error { return nil })

	// Not yet validated by the operator: --wait times out and fails.
	useClients(t, templateHub(false))
	out, err := run(t, "template", "validate", "example/example.v1", "--wait", "--timeout", "10ms", "-o", "yaml")
	if !errors.Is(err, errChecksFailed) || !strings.Contains(out, "timed out") {
		t.Errorf("out = %s, err = %v", out, err)
	}

	// A failing pre-check skips the wait.
	c := templateHub(false)
	_ = c.Kube.CoreV1().Namespaces().Delete(context.Background(), "ztp-example", metav1.DeleteOptions{})
	useClients(t, c)
	start := time.Now()
	out, err = run(t, "template", "validate", "example/example.v1", "--wait", "--timeout", "1m")
	if !errors.Is(err, errChecksFailed) || !strings.Contains(out, "policy namespace") || time.Since(start) > 10*time.Second {
		t.Errorf("out = %s, err = %v", out, err)
	}

	for _, ref := range []string{"bad", "example/absent"} {
		if _, err := run(t, "template", "validate", ref); err == nil {
			t.Errorf("%s: expected an error", ref)
		}
	}
}

func TestTemplateBump(t *testing.T) {
	useClients(t, templateHub(true))
	out := mustRun(t, "template", "bump", "example/example.v1", "--to-version", "v2", "--release", "4.22.2", "--image-set", "img4.22.2", "--dry-run")
	if strings.Count(out, "would create") != 3 || !strings.Contains(out, "example.v2") {
		t.Errorf("dry run:\n%s", out)
	}
	if _, err := run(t, "template", "bump", "example/example.v1", "--to-version", "v1"); err == nil {
		t.Error("same version: expected an error")
	}
	if _, err := run(t, "template", "bump", "bad", "--to-version", "v2"); err == nil {
		t.Error("bad ref: expected an error")
	}
}

func TestTemplateCommandsUnknownProfile(t *testing.T) {
	// A hub without O-Cloud Manager falls back to the default profile.
	c := templateHub(true)
	_ = c.Dyn.Resource(kube.GVRCSV).Namespace("oran-o2ims").Delete(context.Background(), "o-cloud-manager.v4.22.3", metav1.DeleteOptions{})
	useClients(t, c)
	useImageChecker(t, func(context.Context, string, []byte) error { return nil })
	if _, err := run(t, "template", "validate", "example/example.v1"); err != nil {
		t.Errorf("validate with default profile: %v", err)
	}
}

func TestTemplateOpsClientErrors(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no hub") }
	t.Cleanup(func() { newClients = prev })
	for _, args := range [][]string{
		{"list"}, {"show", "a/b"}, {"validate", "a/b"}, {"bump", "a/b", "--to-version", "v2"},
	} {
		if _, err := run(t, append([]string{"template"}, args...)...); err == nil || !strings.Contains(err.Error(), "no hub") {
			t.Errorf("%v: err = %v", args, err)
		}
	}
}

func TestTemplateListError(t *testing.T) {
	c := kubetest.Clients(nil)
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("list", "clustertemplates", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom")
	})
	useClients(t, c)
	if _, err := run(t, "template", "list"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("err = %v", err)
	}
}
