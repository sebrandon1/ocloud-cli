package ocloud

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

const installedCSVYAML = `apiVersion: operators.coreos.com/v1alpha1
kind: ClusterServiceVersion
metadata:
  name: oran-o2ims.v5.0.0
  namespace: oran-o2ims
  labels:
    olm.operatorgroup: oran-o2ims
spec:
  version: 5.0.0
  customresourcedefinitions:
    owned:
    - name: inventories.ocloud.openshift.io
  install:
    spec:
      deployments:
      - name: oran-o2ims-controller-manager
        spec:
          selector:
            matchLabels:
              control-plane: controller-manager
          template:
            spec:
              containers:
              - name: manager
                image: quay.io/old:v5.0.0
                env:
                - name: IMAGE
                  value: quay.io/old:v5.0.0
                - name: POSTGRES_IMAGE
                  value: quay.io/postgres:16
      clusterPermissions:
      - serviceAccountName: oran-o2ims-controller-manager
        rules:
        - apiGroups: [""]
          resources: ["pods"]
          verbs: ["get"]
`

const bundleCSVYAML = `apiVersion: operators.coreos.com/v1alpha1
kind: ClusterServiceVersion
metadata:
  name: oran-o2ims.v5.1.0
  namespace: oran-o2ims
spec:
  version: 5.1.0
  replaces: oran-o2ims.v5.0.0
  customresourcedefinitions:
    owned:
    - name: inventories.ocloud.openshift.io
  install:
    spec:
      deployments:
      - name: oran-o2ims-controller-manager
        spec:
          selector:
            matchLabels:
              control-plane: controller-manager
          template:
            spec:
              containers:
              - name: manager
                image: quay.io/new:v5.1.0
                env:
                - name: IMAGE
                  value: quay.io/new:v5.1.0
      clusterPermissions:
      - serviceAccountName: oran-o2ims-controller-manager
        rules:
        - apiGroups: [""]
          resources: ["pods"]
          verbs: ["get"]
      - serviceAccountName: oran-o2ims-controller-manager
        rules:
        - apiGroups: [""]
          resources: ["secrets"]
          verbs: ["get"]
`

const crdYAML = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: inventories.ocloud.openshift.io
spec:
  versions:
  - name: v1alpha1
    served: true
    storage: true
`

// mustParse parses one YAML document.
func mustParse(t *testing.T, manifest string) *unstructured.Unstructured {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "manifest.yaml")
	if err := os.WriteFile(path, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	objects, err := readManifests(path)
	if err != nil || len(objects) != 1 {
		t.Fatalf("parsing: %v (%d objects)", err, len(objects))
	}
	return objects[0]
}

// writeBundle writes manifests to a directory and returns it.
func writeBundle(t *testing.T, manifests ...string) string {
	t.Helper()
	dir := t.TempDir()
	body := strings.Join(manifests, "\n---\n")
	if err := os.WriteFile(filepath.Join(dir, "bundle.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLoadDevBundle(t *testing.T) {
	dir := writeBundle(t, bundleCSVYAML, crdYAML, `apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
metadata:
  name: o2
  namespace: oran-o2ims
`)
	bundle, err := LoadDevBundle(dir)
	if err != nil {
		t.Fatal(err)
	}
	if bundle.CSV == nil || bundle.CSV.GetName() != "oran-o2ims.v5.1.0" {
		t.Errorf("csv = %+v", bundle.CSV)
	}
	if len(bundle.CRDs) != 1 || len(bundle.Others) != 1 || bundle.Others[0].GetKind() != "ServiceMonitor" {
		t.Errorf("crds = %d, others = %d", len(bundle.CRDs), len(bundle.Others))
	}
	if _, err := LoadDevBundle(t.TempDir()); err == nil || !strings.Contains(err.Error(), "no ClusterServiceVersion") {
		t.Errorf("empty bundle: %v", err)
	}
	if _, err := LoadDevBundle(writeBundle(t, bundleCSVYAML, bundleCSVYAML)); err == nil ||
		!strings.Contains(err.Error(), "more than one") {
		t.Errorf("two CSVs: %v", err)
	}
}

func TestCRDVersionDrift(t *testing.T) {
	installed := mustParse(t, crdYAML)
	added := mustParse(t, strings.Replace(crdYAML, "  - name: v1alpha1\n",
		"  - name: v1alpha2\n    served: true\n    storage: false\n  - name: v1alpha1\n", 1))
	if err := CRDVersionDrift(installed, added); err != nil {
		t.Errorf("adding a version = %v", err)
	}

	removed := mustParse(t, `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: inventories.ocloud.openshift.io
spec:
  versions:
  - name: v1alpha2
    served: true
    storage: true
`)
	if err := CRDVersionDrift(installed, removed); err == nil || !strings.Contains(err.Error(), "stop serving v1alpha1") {
		t.Errorf("removing a served version = %v", err)
	}

	movedStorage := mustParse(t, strings.Replace(crdYAML, "v1alpha1", "v1alpha2", 1))
	if err := CRDVersionDrift(installed, movedStorage); err == nil || !strings.Contains(err.Error(), "stop serving") {
		t.Errorf("moving storage alone = %v", err)
	}
}

func TestPatchDevCSV(t *testing.T) {
	installed := mustParse(t, installedCSVYAML)
	bundle := mustParse(t, bundleCSVYAML)
	patched, err := PatchDevCSV(installed, bundle, DevBuildInfo{Image: "quay.io/me/oran-o2ims:dev"})
	if err != nil {
		t.Fatal(err)
	}
	if patched.GetName() != "oran-o2ims.v5.0.0" || patched.GetNamespace() != "oran-o2ims" {
		t.Errorf("identity = %s/%s", patched.GetNamespace(), patched.GetName())
	}
	if labels, _, _ := unstructured.NestedStringMap(patched.Object, "metadata", "labels"); labels["olm.operatorgroup"] != "oran-o2ims" {
		t.Errorf("labels = %v", labels)
	}
	if _, found, _ := unstructured.NestedFieldNoCopy(patched.Object, "spec", "replaces"); found {
		t.Error("the replaced CSV keeps an upgrade chain")
	}
	deployments, _, _ := unstructured.NestedSlice(patched.Object, "spec", "install", "spec", "deployments")
	containers, _, _ := unstructured.NestedSlice(deployments[0].(map[string]any), "spec", "template", "spec", "containers")
	container := containers[0].(map[string]any)
	if container["image"] != "quay.io/me/oran-o2ims:dev" {
		t.Errorf("image = %v", container["image"])
	}
	env := map[string]string{}
	for _, entry := range container["env"].([]any) {
		variable := entry.(map[string]any)
		env[variable["name"].(string)] = variable["value"].(string)
	}
	if env["IMAGE"] != "quay.io/me/oran-o2ims:dev" || env["POSTGRES_IMAGE"] != "quay.io/postgres:16" {
		t.Errorf("env = %v", env)
	}

	// An immutable selector change is refused.
	changed := mustParse(t, strings.Replace(bundleCSVYAML, "control-plane: controller-manager", "app: other", 1))
	if _, err := PatchDevCSV(installed, changed, DevBuildInfo{Image: "quay.io/me/oran-o2ims:dev"}); err == nil ||
		!strings.Contains(err.Error(), "selector") {
		t.Errorf("selector change = %v", err)
	}
}

func TestSupplementalRBAC(t *testing.T) {
	installed := mustParse(t, installedCSVYAML)
	bundle := mustParse(t, bundleCSVYAML)
	objects := SupplementalRBAC(bundle, installed, "oran-o2ims")
	if len(objects) != 2 {
		t.Fatalf("objects = %d", len(objects))
	}
	role, binding := objects[0], objects[1]
	if role.GetKind() != "ClusterRole" || binding.GetKind() != "ClusterRoleBinding" {
		t.Errorf("kinds = %s, %s", role.GetKind(), binding.GetKind())
	}
	if role.GetName() != "oran-o2ims-dev-1" || role.GetNamespace() != "" {
		t.Errorf("role = %s/%s", role.GetNamespace(), role.GetName())
	}
	if role.GetLabels()[DevDeployLabel] != "oran-o2ims.v5.1.0" {
		t.Errorf("labels = %v", role.GetLabels())
	}
	subjects, _, _ := unstructured.NestedSlice(binding.Object, "subjects")
	subject := subjects[0].(map[string]any)
	if subject["name"] != "oran-o2ims-controller-manager" || subject["namespace"] != "oran-o2ims" {
		t.Errorf("subject = %v", subject)
	}
}

func TestDevBackupRoundTrip(t *testing.T) {
	dir := t.TempDir()
	csv := mustParse(t, installedCSVYAML)
	crd := mustParse(t, crdYAML)
	target, err := WriteDevBackup(dir, "oran-o2ims", csv, []*unstructured.Unstructured{crd})
	if err != nil {
		t.Fatal(err)
	}
	if target != filepath.Join(dir, "oran-o2ims") {
		t.Errorf("target = %s", target)
	}
	restored, crds, err := ReadDevBackup(dir, "oran-o2ims")
	if err != nil || restored.GetName() != csv.GetName() || len(crds) != 1 {
		t.Fatalf("restored = %+v, %d CRDs, %v", restored, len(crds), err)
	}
	if _, _, err := ReadDevBackup(dir, "missing"); err == nil {
		t.Error("a missing backup: expected an error")
	}
}

// applyAsUpdate makes the fake dynamic client accept server-side apply: its
// tracker only supports apply for typed objects, so the patch is applied as an
// update of the seeded object, and a dry run writes nothing.
func applyAsUpdate(t *testing.T, c *kube.Clients) {
	t.Helper()
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("patch", "*", func(action k8stesting.Action) (bool, runtime.Object, error) {
		patched, ok := action.(k8stesting.PatchActionImpl)
		if !ok || patched.PatchType != types.ApplyPatchType {
			return false, nil, nil
		}
		var raw map[string]any
		if err := json.Unmarshal(patched.Patch, &raw); err != nil {
			return true, nil, err
		}
		obj := &unstructured.Unstructured{Object: raw}
		if existing, err := d.Tracker().Get(patched.GetResource(), patched.GetNamespace(), patched.GetName()); err == nil {
			if status, found, _ := unstructured.NestedFieldNoCopy(existing.(*unstructured.Unstructured).Object, "status"); found {
				_ = unstructured.SetNestedField(obj.Object, status, "status")
			}
		}
		if len(patched.PatchOptions.DryRun) == 0 {
			if err := d.Tracker().Update(patched.GetResource(), obj, patched.GetNamespace()); err != nil {
				return true, nil, err
			}
		}
		return true, obj, nil
	})
}

const serviceMonitorYAML = `apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
metadata:
  name: o2
  namespace: oran-o2ims
`

// devClients seeds the objects dev-deploy applies, which the fake client
// requires to exist for a server-side apply.
func devClients(t *testing.T, typed []runtime.Object, extra ...runtime.Object) *kube.Clients {
	t.Helper()
	objects := []runtime.Object{
		mustParse(t, installedCSVYAML),
		mustParse(t, crdYAML),
		mustParse(t, serviceMonitorYAML),
		mustParse(t, `apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: oran-o2ims-dev-1
`),
		mustParse(t, `apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: oran-o2ims-dev-1
`),
	}
	c := kubetest.Clients(typed, append(objects, extra...)...)
	applyAsUpdate(t, c)
	return c
}

// devCluster is devClients with no typed objects.
func devCluster(t *testing.T, extra ...runtime.Object) *kube.Clients {
	t.Helper()
	return devClients(t, nil, extra...)
}

func TestDevDeploy(t *testing.T) {
	c := devCluster(t)
	bundleDir := writeBundle(t, bundleCSVYAML, crdYAML, serviceMonitorYAML)
	results, err := DevDeploy(context.Background(), c, DevDeployOptions{
		Image: "quay.io/me/oran-o2ims:dev", BundleDir: bundleDir,
		BackupDir: t.TempDir(), NoWait: true,
	})
	if err != nil {
		t.Fatalf("DevDeploy: %v", err)
	}
	var steps []string
	for _, r := range results {
		steps = append(steps, r.Step)
	}
	if got := strings.Join(steps, ","); !strings.Contains(got, "backup") || !strings.Contains(got, "crd") ||
		!strings.Contains(got, "rbac") || !strings.Contains(got, "csv") ||
		!strings.Contains(got, "manifest") || !strings.Contains(got, "database") {
		t.Errorf("steps = %v", steps)
	}

	csv, err := c.Dyn.Resource(kube.GVRCSV).Namespace("oran-o2ims").Get(context.Background(), "oran-o2ims.v5.0.0", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	version, _, _ := unstructured.NestedString(csv.Object, "spec", "version")
	if version != "5.1.0" {
		t.Errorf("version = %s", version)
	}
}

func TestDevDeployRefusals(t *testing.T) {
	bundleDir := writeBundle(t, bundleCSVYAML)
	// A Subscription would revert the edit.
	sub := mustParse(t, `apiVersion: operators.coreos.com/v1alpha1
kind: Subscription
metadata:
  name: oran-o2ims
  namespace: oran-o2ims
spec:
  name: oran-o2ims
`)
	if _, err := DevDeploy(context.Background(), devCluster(t, sub), DevDeployOptions{
		Image: "quay.io/me/oran-o2ims:dev", BundleDir: bundleDir, NoWait: true,
	}); err == nil || !strings.Contains(err.Error(), "subscription") {
		t.Errorf("subscription guard = %v", err)
	}

	// Not installed at all.
	if _, err := DevDeploy(context.Background(), kubetest.Clients(nil), DevDeployOptions{
		Image: "quay.io/me/oran-o2ims:dev", BundleDir: bundleDir, NoWait: true,
	}); err == nil || !strings.Contains(err.Error(), "no installed ClusterServiceVersion") {
		t.Errorf("missing CSV = %v", err)
	}

	// Missing arguments.
	if _, err := DevDeploy(context.Background(), kubetest.Clients(nil), DevDeployOptions{}); err == nil ||
		!strings.Contains(err.Error(), "--image") {
		t.Errorf("image = %v", err)
	}
	if _, err := DevDeploy(context.Background(), kubetest.Clients(nil), DevDeployOptions{Image: "x"}); err == nil ||
		!strings.Contains(err.Error(), "--bundle") {
		t.Errorf("bundle = %v", err)
	}
}

func TestDevDeployDryRun(t *testing.T) {
	c := devCluster(t)
	bundleDir := writeBundle(t, bundleCSVYAML)
	results, err := DevDeploy(context.Background(), c, DevDeployOptions{
		Image: "quay.io/me/oran-o2ims:dev", BundleDir: bundleDir, BackupDir: t.TempDir(), DryRun: true,
	})
	if err != nil {
		t.Fatalf("DevDeploy --dry-run: %v", err)
	}
	if results[len(results)-1].Step != "dry run" {
		t.Errorf("results = %+v", results)
	}
	csv, err := c.Dyn.Resource(kube.GVRCSV).Namespace("oran-o2ims").Get(context.Background(), "oran-o2ims.v5.0.0", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if version, _, _ := unstructured.NestedString(csv.Object, "spec", "version"); version != "5.0.0" {
		t.Errorf("dry run wrote version %s", version)
	}
}

func TestDevRollback(t *testing.T) {
	backupDir := t.TempDir()
	csv := mustParse(t, installedCSVYAML)
	if _, err := WriteDevBackup(backupDir, "oran-o2ims", csv, nil); err != nil {
		t.Fatal(err)
	}
	c := devCluster(t)
	results, err := DevRollback(context.Background(), c, backupDir, "oran-o2ims", false)
	if err != nil {
		t.Fatalf("DevRollback: %v", err)
	}
	if len(results) != 2 || results[1].Step != "rbac" {
		t.Errorf("results = %+v", results)
	}
}

func TestWaitForCSV(t *testing.T) {
	opts := DevDeployOptions{Timeout: time.Second, Interval: 5 * time.Millisecond}
	succeeded := kubetest.Clients(nil, mustParse(t, installedCSVYAML+"status:\n  phase: Succeeded\n"))
	if err := waitForCSV(context.Background(), succeeded, "oran-o2ims", "oran-o2ims.v5.0.0", opts); err != nil {
		t.Errorf("succeeded = %v", err)
	}

	failed := kubetest.Clients(nil, mustParse(t, installedCSVYAML+"status:\n  phase: Failed\n  reason: RequirementsNotMet\n"))
	if err := waitForCSV(context.Background(), failed, "oran-o2ims", "oran-o2ims.v5.0.0", opts); err == nil ||
		!strings.Contains(err.Error(), "RequirementsNotMet") {
		t.Errorf("failed = %v", err)
	}

	pending := kubetest.Clients(nil, mustParse(t, installedCSVYAML))
	opts.Timeout = 20 * time.Millisecond
	if err := waitForCSV(context.Background(), pending, "oran-o2ims", "oran-o2ims.v5.0.0", opts); err == nil ||
		!strings.Contains(err.Error(), "did not succeed") {
		t.Errorf("pending = %v", err)
	}
}

func devDeployment(image string, replicas int32) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "oran-o2ims", Name: "oran-o2ims-controller-manager"},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name:  "manager",
				Image: image,
				Env:   []corev1.EnvVar{{Name: "IMAGE", Value: image}},
			}}}},
		},
		Status: appsv1.DeploymentStatus{UpdatedReplicas: 1},
	}
}

func TestWaitForDevDeployments(t *testing.T) {
	const image = "quay.io/new:v5.1.0"
	c := kubetest.Clients([]runtime.Object{devDeployment(image, 1)})
	csv := mustParse(t, bundleCSVYAML)
	results, err := waitForDevDeployments(context.Background(), c, "oran-o2ims", csv,
		DevDeployOptions{Image: image, Timeout: time.Second, Interval: 5 * time.Millisecond})
	if err != nil || len(results) != 1 || !strings.Contains(results[0].Detail, "rolled out") {
		t.Errorf("results = %+v, %v", results, err)
	}

	// A deployment that never runs the image times out.
	if err := waitForDeployment(context.Background(), c, "oran-o2ims", "oran-o2ims-controller-manager",
		"other", time.Now().Add(20*time.Millisecond), 5*time.Millisecond); err == nil ||
		!strings.Contains(err.Error(), "did not roll out") {
		t.Errorf("wrong image = %v", err)
	}
}

func TestDeploymentRunsImage(t *testing.T) {
	const image = "quay.io/new:v5.1.0"
	if !deploymentRunsImage(devDeployment(image, 1), image) {
		t.Error("a rolled-out deployment does not report running its image")
	}
	if deploymentRunsImage(devDeployment(image, 2), image) {
		t.Error("an incomplete rollout reports success")
	}
	if deploymentRunsImage(devDeployment("old", 1), image) {
		t.Error("a container on another image reports success")
	}
	envMismatch := devDeployment(image, 1)
	envMismatch.Spec.Template.Spec.Containers[0].Env[0].Value = "old"
	if deploymentRunsImage(envMismatch, image) {
		t.Error("an IMAGE env on another image reports success")
	}
}

func TestDevDeployWaits(t *testing.T) {
	const image = "quay.io/me/oran-o2ims:dev"
	c := devClients(t, []runtime.Object{devDeployment(image, 1)})
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	// The installed CSV reports success, so the wait returns immediately.
	if err := d.Tracker().Update(kube.GVRCSV,
		mustParse(t, installedCSVYAML+"status:\n  phase: Succeeded\n"), "oran-o2ims"); err != nil {
		t.Fatal(err)
	}
	results, err := DevDeploy(context.Background(), c, DevDeployOptions{
		Image: image, BundleDir: writeBundle(t, bundleCSVYAML), BackupDir: t.TempDir(),
		Timeout: time.Second, Interval: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("DevDeploy: %v", err)
	}
	last := results[len(results)-1]
	if last.Step != "deployment" || !strings.Contains(last.Detail, "rolled out") {
		t.Errorf("last result = %+v", last)
	}
}

func TestDevDeployRefusesCRDDrift(t *testing.T) {
	bundleDir := writeBundle(t, bundleCSVYAML, `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: inventories.ocloud.openshift.io
spec:
  versions:
  - name: v1alpha2
    served: true
    storage: true
`)
	_, err := DevDeploy(context.Background(), devCluster(t), DevDeployOptions{
		Image: "quay.io/me/oran-o2ims:dev", BundleDir: bundleDir, NoWait: true,
	})
	if err == nil || !strings.Contains(err.Error(), "stop serving v1alpha1") {
		t.Errorf("CRD drift = %v", err)
	}
}

func TestDevDeployRefusesUnknownKind(t *testing.T) {
	bundleDir := writeBundle(t, bundleCSVYAML, `apiVersion: example.com/v1
kind: Widget
metadata:
  name: w
`)
	_, err := DevDeploy(context.Background(), devCluster(t), DevDeployOptions{
		Image: "quay.io/me/oran-o2ims:dev", BundleDir: bundleDir, NoWait: true,
	})
	if err == nil || !strings.Contains(err.Error(), "no resource known for Widget") {
		t.Errorf("unknown kind = %v", err)
	}
}

func TestDevBackupErrors(t *testing.T) {
	csv := mustParse(t, installedCSVYAML)
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteDevBackup(blocker, "oran-o2ims", csv, nil); err == nil {
		t.Error("writing under a file: expected an error")
	}

	dir := t.TempDir()
	namespaceDir := filepath.Join(dir, "oran-o2ims")
	if err := os.MkdirAll(namespaceDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(namespaceDir, "bad.json"), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadDevBackup(dir, "oran-o2ims"); err == nil {
		t.Error("bad JSON: expected an error")
	}
	if err := os.WriteFile(filepath.Join(namespaceDir, "bad.json"), []byte(`{"kind":"ConfigMap"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadDevBackup(dir, "oran-o2ims"); err == nil || !strings.Contains(err.Error(), "no CSV") {
		t.Errorf("no CSV = %v", err)
	}
}

func TestDevRollbackRemovesLabelledRBAC(t *testing.T) {
	backupDir := t.TempDir()
	if _, err := WriteDevBackup(backupDir, "oran-o2ims", mustParse(t, installedCSVYAML), nil); err != nil {
		t.Fatal(err)
	}
	labelled := func(kind, namespace string) runtime.Object {
		metadata := map[string]any{"name": "legacy-dev-role", "labels": map[string]any{DevDeployLabel: "oran-o2ims.v5.0.0"}}
		if namespace != "" {
			metadata["namespace"] = namespace
		}
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "rbac.authorization.k8s.io/v1", "kind": kind, "metadata": metadata,
		}}
	}
	c := devCluster(t, labelled("ClusterRole", ""), labelled("ClusterRoleBinding", ""),
		labelled("Role", "oran-o2ims"), labelled("RoleBinding", "oran-o2ims"))
	results, err := DevRollback(context.Background(), c, backupDir, "oran-o2ims", false)
	if err != nil {
		t.Fatalf("DevRollback: %v", err)
	}
	if !strings.Contains(results[1].Detail, "removed 4") {
		t.Errorf("results = %+v", results)
	}
	if _, err := DevRollback(context.Background(), c, backupDir, "", false); err == nil {
		t.Error("rollback without a namespace: expected an error")
	}
}

func TestDevDeployHelpers(t *testing.T) {
	if !isOperatorContainer(map[string]any{}, "manager") || !isOperatorContainer(map[string]any{}, "controller-manager") {
		t.Error("a manager container is not recognised")
	}
	withImage := map[string]any{"env": []any{map[string]any{"name": "IMAGE"}}}
	if !isOperatorContainer(withImage, "app") {
		t.Error("an IMAGE env does not identify the operator container")
	}
	if isOperatorContainer(map[string]any{}, "kube-rbac-proxy") {
		t.Error("a sidecar is taken for the operator container")
	}
	if csvBaseName("oran-o2ims.v5.0.0") != "oran-o2ims" || csvBaseName("plain") != "plain" {
		t.Error("csvBaseName")
	}
	DevDeployOptions{}.logf("nothing to log")
	logged := ""
	DevDeployOptions{Log: func(line string) { logged = line }}.logf("hello %s", "world")
	if logged != "hello world" {
		t.Errorf("logged = %q", logged)
	}

	noReplicas := devDeployment("x", 1)
	noReplicas.Spec.Replicas = nil
	if !deploymentRunsImage(noReplicas, "x") {
		t.Error("a deployment without a replica count is not reported ready")
	}
}

func TestLoadDevBundleErrors(t *testing.T) {
	if _, err := LoadDevBundle(filepath.Join(t.TempDir(), "missing")); err == nil ||
		!strings.Contains(err.Error(), "reading the bundle") {
		t.Errorf("missing dir = %v", err)
	}

	// A subdirectory and an unrelated file are skipped; a malformed manifest
	// is an error.
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.txt"), []byte("ignore me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bundle.yaml"), []byte(bundleCSVYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDevBundle(dir); err != nil {
		t.Errorf("skipped entries = %v", err)
	}

	broken := t.TempDir()
	if err := os.WriteFile(filepath.Join(broken, "bundle.yaml"), []byte("kind: [unclosed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadDevBundle(broken); err == nil || !strings.Contains(err.Error(), "decoding") {
		t.Errorf("malformed manifest = %v", err)
	}

	// Empty documents are skipped, and readManifests reports a missing file.
	empty := filepath.Join(t.TempDir(), "empty.yaml")
	if err := os.WriteFile(empty, []byte("---\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if objects, err := readManifests(empty); err != nil || len(objects) != 0 {
		t.Errorf("empty documents = %d, %v", len(objects), err)
	}
	if _, err := readManifests(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Error("a missing manifest: expected an error")
	}
}

func TestDevDeployReportsBundleErrors(t *testing.T) {
	broken := t.TempDir()
	if err := os.WriteFile(filepath.Join(broken, "bundle.yaml"), []byte("kind: [unclosed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := DevDeploy(context.Background(), devCluster(t), DevDeployOptions{
		Image: "quay.io/me/oran-o2ims:dev", BundleDir: broken,
	}); err == nil || !strings.Contains(err.Error(), "decoding") {
		t.Errorf("malformed bundle = %v", err)
	}

	// A selector change is reported, not applied.
	selectorDir := writeBundle(t, strings.Replace(bundleCSVYAML, "control-plane: controller-manager", "app: other", 1))
	if _, err := DevDeploy(context.Background(), devCluster(t), DevDeployOptions{
		Image: "quay.io/me/oran-o2ims:dev", BundleDir: selectorDir, NoWait: true,
	}); err == nil || !strings.Contains(err.Error(), "selector") {
		t.Errorf("selector change = %v", err)
	}

	// A CSV that never succeeds is reported after the timeout.
	waiting := writeBundle(t, bundleCSVYAML)
	if _, err := DevDeploy(context.Background(), devCluster(t), DevDeployOptions{
		Image: "quay.io/me/oran-o2ims:dev", BundleDir: waiting, BackupDir: t.TempDir(),
		Timeout: 20 * time.Millisecond, Interval: 5 * time.Millisecond,
	}); err == nil || !strings.Contains(err.Error(), "did not succeed") {
		t.Errorf("wait timeout = %v", err)
	}
}

func TestDevDeploySubscriptionGuards(t *testing.T) {
	bundleDir := writeBundle(t, bundleCSVYAML)
	other := mustParse(t, `apiVersion: operators.coreos.com/v1alpha1
kind: Subscription
metadata:
  name: another
  namespace: oran-o2ims
spec:
  name: something-else
`)
	// Another package's Subscription is not a reason to refuse.
	if _, err := DevDeploy(context.Background(), devCluster(t, other), DevDeployOptions{
		Image: "quay.io/me/oran-o2ims:dev", BundleDir: bundleDir, BackupDir: t.TempDir(), NoWait: true,
	}); err != nil {
		t.Errorf("unrelated subscription = %v", err)
	}

	// --force proceeds past the guard.
	managing := mustParse(t, `apiVersion: operators.coreos.com/v1alpha1
kind: Subscription
metadata:
  name: oran-o2ims
  namespace: oran-o2ims
spec:
  name: oran-o2ims
`)
	if _, err := DevDeploy(context.Background(), devCluster(t, managing), DevDeployOptions{
		Image: "quay.io/me/oran-o2ims:dev", BundleDir: bundleDir, BackupDir: t.TempDir(), NoWait: true, Force: true,
	}); err != nil {
		t.Errorf("--force = %v", err)
	}

	// A subscription list that cannot be read does not block the deploy.
	broken := devCluster(t)
	d := broken.Dyn.(*dynfake.FakeDynamicClient)
	d.PrependReactor("list", "subscriptions", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom")
	})
	if _, err := DevDeploy(context.Background(), broken, DevDeployOptions{
		Image: "quay.io/me/oran-o2ims:dev", BundleDir: bundleDir, BackupDir: t.TempDir(), NoWait: true,
	}); err != nil {
		t.Errorf("unreadable subscriptions = %v", err)
	}
}

func TestCheckCRDVersions(t *testing.T) {
	ctx := context.Background()
	// A CRD that is not installed yet is applied as is.
	fresh := mustParse(t, `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: firmwarecatalogs.clcm.openshift.io
spec:
  versions:
  - name: v1alpha1
    served: true
    storage: true
`)
	out, err := checkCRDVersions(ctx, devCluster(t), []*unstructured.Unstructured{fresh})
	if err != nil || len(out) != 1 {
		t.Errorf("fresh CRD = %d, %v", len(out), err)
	}

	// A read failure other than NotFound is reported.
	broken := devCluster(t)
	d := broken.Dyn.(*dynfake.FakeDynamicClient)
	d.PrependReactor("get", "customresourcedefinitions", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom")
	})
	if _, err := checkCRDVersions(ctx, broken, []*unstructured.Unstructured{fresh}); err == nil ||
		!strings.Contains(err.Error(), "reading CRD") {
		t.Errorf("read failure = %v", err)
	}

	// Moving storage while both versions are still served is refused.
	installed := mustParse(t, `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: inventories.ocloud.openshift.io
spec:
  versions:
  - name: v1alpha1
    served: true
    storage: true
  - name: v1alpha2
    served: true
    storage: false
`)
	moved := mustParse(t, `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: inventories.ocloud.openshift.io
spec:
  versions:
  - name: v1alpha1
    served: true
    storage: false
  - name: v1alpha2
    served: true
    storage: true
`)
	if err := CRDVersionDrift(installed, moved); err == nil || !strings.Contains(err.Error(), "move storage") {
		t.Errorf("storage move = %v", err)
	}

	// A malformed version entry is ignored rather than crashing.
	malformed := mustParse(t, `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: odd
spec:
  versions:
  - v1alpha1
`)
	if versions := crdVersions(malformed); len(versions) != 0 {
		t.Errorf("malformed versions = %v", versions)
	}
}

func TestServerSideApplyReportsFailures(t *testing.T) {
	c := devCluster(t)
	d := c.Dyn.(*dynfake.FakeDynamicClient)
	d.PrependReactor("patch", "servicemonitors", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("admission denied")
	})
	_, err := DevDeploy(context.Background(), c, DevDeployOptions{
		Image:     "quay.io/me/oran-o2ims:dev",
		BundleDir: writeBundle(t, bundleCSVYAML, serviceMonitorYAML), BackupDir: t.TempDir(), NoWait: true,
	})
	if err == nil || !strings.Contains(err.Error(), "admission denied") {
		t.Errorf("apply failure = %v", err)
	}
}

func TestDeleteDevDeployRBACErrors(t *testing.T) {
	labelled := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole",
		"metadata": map[string]any{"name": "legacy-dev-role",
			"labels": map[string]any{DevDeployLabel: "oran-o2ims.v5.0.0"}},
	}}
	for _, verb := range []string{"list", "delete"} {
		c := devCluster(t, labelled)
		d := c.Dyn.(*dynfake.FakeDynamicClient)
		d.PrependReactor(verb, "clusterroles", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("boom")
		})
		if _, err := deleteDevDeployRBAC(context.Background(), c, "oran-o2ims", "oran-o2ims.v5.0.0"); err == nil {
			t.Errorf("%s failure: expected an error", verb)
		}
	}
}

func TestPatchDevCSVErrors(t *testing.T) {
	installed := mustParse(t, installedCSVYAML)
	noSpec := mustParse(t, `apiVersion: operators.coreos.com/v1alpha1
kind: ClusterServiceVersion
metadata:
  name: oran-o2ims.v5.1.0
`)
	if _, err := PatchDevCSV(installed, noSpec, DevBuildInfo{Image: "image"}); err == nil || !strings.Contains(err.Error(), "no spec") {
		t.Errorf("no spec = %v", err)
	}

	noDeployments := mustParse(t, strings.Replace(bundleCSVYAML,
		"      deployments:\n", "      deployments: []\n      ignored:\n", 1))
	if _, err := PatchDevCSV(installed, noDeployments, DevBuildInfo{Image: "image"}); err == nil {
		t.Error("no deployments: expected an error")
	}

	// Unknown entries and containers are skipped.
	odd := mustParse(t, `apiVersion: operators.coreos.com/v1alpha1
kind: ClusterServiceVersion
metadata:
  name: oran-o2ims.v5.1.0
  namespace: oran-o2ims
spec:
  install:
    spec:
      deployments:
      - not-a-deployment
`)
	if _, err := PatchDevCSV(installed, odd, DevBuildInfo{Image: "image"}); err == nil {
		t.Error("a deployment list without a deployment: expected an error")
	}

	sidecarOnly := mustParse(t, `apiVersion: operators.coreos.com/v1alpha1
kind: ClusterServiceVersion
metadata:
  name: oran-o2ims.v5.1.0
  namespace: oran-o2ims
spec:
  install:
    spec:
      deployments:
      - name: oran-o2ims-controller-manager
        spec:
          selector:
            matchLabels:
              control-plane: controller-manager
          template:
            spec:
              containers:
              - odd-entry
              - name: kube-rbac-proxy
                image: proxy
`)
	if _, err := PatchDevCSV(installed, sidecarOnly, DevBuildInfo{Image: "image"}); err == nil ||
		!strings.Contains(err.Error(), "no controller-manager container") {
		t.Errorf("sidecar only = %v", err)
	}
}

func TestDevRollbackErrors(t *testing.T) {
	if _, err := DevRollback(context.Background(), devCluster(t), t.TempDir(), "oran-o2ims", false); err == nil {
		t.Error("a backup that does not exist: expected an error")
	}

	backupDir := t.TempDir()
	if _, err := WriteDevBackup(backupDir, "oran-o2ims", mustParse(t, installedCSVYAML), nil); err != nil {
		t.Fatal(err)
	}
	// A dry run reports the restore and deletes nothing.
	if results, err := DevRollback(context.Background(), devCluster(t), backupDir, "oran-o2ims", true); err != nil ||
		len(results) != 1 || results[0].Step != "restore" {
		t.Errorf("dry run = %+v, %v", results, err)
	}

	// A failed apply is reported.
	c := devCluster(t)
	d := c.Dyn.(*dynfake.FakeDynamicClient)
	d.PrependReactor("patch", "clusterserviceversions", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom")
	})
	if _, err := DevRollback(context.Background(), c, backupDir, "oran-o2ims", false); err == nil {
		t.Error("apply failure: expected an error")
	}
}

func TestDeleteDevDeployRBACRoleErrors(t *testing.T) {
	labelled := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "Role",
		"metadata": map[string]any{"name": "legacy-dev-role", "namespace": "oran-o2ims",
			"labels": map[string]any{DevDeployLabel: "oran-o2ims.v5.0.0"}},
	}}
	for _, verb := range []string{"list", "delete"} {
		c := devCluster(t, labelled)
		d := c.Dyn.(*dynfake.FakeDynamicClient)
		d.PrependReactor(verb, "roles", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("boom")
		})
		if _, err := deleteDevDeployRBAC(context.Background(), c, "oran-o2ims", "oran-o2ims.v5.0.0"); err == nil {
			t.Errorf("%s failure: expected an error", verb)
		}
	}
}

// productCSV is the installed CSV renamed the way a product build names it.
func productCSV(t *testing.T) *unstructured.Unstructured {
	t.Helper()
	return mustParse(t, strings.Replace(installedCSVYAML, "name: oran-o2ims.v5.0.0", "name: o-cloud-manager.v5.0.0", 1))
}

func TestFindInstalledCSVProductName(t *testing.T) {
	bundle := mustParse(t, bundleCSVYAML)
	other := mustParse(t, `apiVersion: operators.coreos.com/v1alpha1
kind: ClusterServiceVersion
metadata:
  name: openshift-gitops-operator.v1.13.3
  namespace: oran-o2ims
spec:
  customresourcedefinitions:
    owned:
    - name: applications.argoproj.io
`)
	c := kubetest.Clients(nil, other, productCSV(t))
	got, ns, err := findInstalledCSV(context.Background(), c, "", bundle)
	if err != nil {
		t.Fatalf("findInstalledCSV: %v", err)
	}
	if got.GetName() != "o-cloud-manager.v5.0.0" || ns != "oran-o2ims" {
		t.Errorf("found %s in %s, want o-cloud-manager.v5.0.0 in oran-o2ims", got.GetName(), ns)
	}

	// The package-name match wins over a CSV that merely shares a CRD.
	named := mustParse(t, installedCSVYAML)
	got, _, err = findInstalledCSV(context.Background(), kubetest.Clients(nil, productCSV(t), named), "", bundle)
	if err != nil || got.GetName() != "oran-o2ims.v5.0.0" {
		t.Errorf("with both installed, found %v (%v), want oran-o2ims.v5.0.0", got.GetName(), err)
	}

	// An unrelated operator that shares no CRD is not mistaken for it.
	if _, _, err := findInstalledCSV(context.Background(), kubetest.Clients(nil, other), "", bundle); err == nil ||
		!strings.Contains(err.Error(), "no installed ClusterServiceVersion") {
		t.Errorf("unrelated CSV = %v", err)
	}
}

func TestSubscriptionGuardProductName(t *testing.T) {
	sub := mustParse(t, `apiVersion: operators.coreos.com/v1alpha1
kind: Subscription
metadata:
  name: o-cloud-manager
  namespace: oran-o2ims
spec:
  name: o-cloud-manager
status:
  installedCSV: o-cloud-manager.v5.0.0
`)
	c := kubetest.Clients(nil, sub)
	err := checkNoSubscriptionReplaces(context.Background(), c, "oran-o2ims", "o-cloud-manager.v5.0.0", false)
	if err == nil || !strings.Contains(err.Error(), "subscription o-cloud-manager manages o-cloud-manager.v5.0.0") {
		t.Errorf("product subscription guard = %v", err)
	}
	if err := checkNoSubscriptionReplaces(context.Background(), c, "oran-o2ims", "o-cloud-manager.v5.0.0", true); err != nil {
		t.Errorf("--force = %v", err)
	}
	if err := checkNoSubscriptionReplaces(context.Background(), c, "oran-o2ims", "other.v1.0.0", false); err != nil {
		t.Errorf("unrelated subscription = %v", err)
	}

	// Mid-upgrade, only currentCSV names the CSV, and the package differs.
	upgrading := mustParse(t, `apiVersion: operators.coreos.com/v1alpha1
kind: Subscription
metadata:
  name: renamed
  namespace: oran-o2ims
spec:
  name: some-other-package
status:
  currentCSV: o-cloud-manager.v5.0.0
`)
	err = checkNoSubscriptionReplaces(context.Background(), kubetest.Clients(nil, upgrading), "oran-o2ims", "o-cloud-manager.v5.0.0", false)
	if err == nil || !strings.Contains(err.Error(), "subscription renamed") {
		t.Errorf("currentCSV match = %v", err)
	}
}

func TestServerSideApplyForcesConflicts(t *testing.T) {
	c := devCluster(t)
	if err := serverSideApply(context.Background(), c, mustParse(t, crdYAML), true); err != nil {
		t.Fatalf("serverSideApply: %v", err)
	}
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	for _, action := range d.Actions() {
		patch, ok := action.(k8stesting.PatchActionImpl)
		if !ok {
			continue
		}
		force := patch.PatchOptions.Force
		if force == nil || !*force || patch.PatchOptions.FieldManager != devDeployFieldManager {
			t.Errorf("patch options = %+v, want forced apply as %s", patch.PatchOptions, devDeployFieldManager)
		}
		return
	}
	t.Fatal("no patch action recorded")
}

func TestFindInstalledCSVSkipsOLMCopies(t *testing.T) {
	bundle := mustParse(t, bundleCSVYAML)
	copied := productCSV(t)
	copied.SetNamespace("assisted-installer")
	copied.SetLabels(map[string]string{olmCopiedFromLabel: "oran-o2ims"})
	c := kubetest.Clients(nil, copied, productCSV(t))
	got, ns, err := findInstalledCSV(context.Background(), c, "", bundle)
	if err != nil {
		t.Fatalf("findInstalledCSV: %v", err)
	}
	if ns != "oran-o2ims" {
		t.Errorf("found %s in %s, want the original in oran-o2ims", got.GetName(), ns)
	}
	if _, _, err := findInstalledCSV(context.Background(), kubetest.Clients(nil, copied), "", bundle); err == nil {
		t.Error("a copy alone was taken for the installed CSV")
	}
}

func TestApplyBodyDropsServerFields(t *testing.T) {
	live := mustParse(t, installedCSVYAML)
	live.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: "olm", Operation: metav1.ManagedFieldsOperationUpdate}})
	live.SetResourceVersion("42")
	live.SetUID("uid-1")
	live.SetGeneration(3)
	live.SetCreationTimestamp(metav1.Now())
	_ = unstructured.SetNestedField(live.Object, "Succeeded", "status", "phase")

	body := applyBody(live)
	if body.GetManagedFields() != nil || body.GetResourceVersion() != "" || body.GetUID() != "" ||
		body.GetGeneration() != 0 {
		t.Errorf("server metadata kept: %+v", body.Object["metadata"])
	}
	if _, found, _ := unstructured.NestedFieldNoCopy(body.Object, "metadata", "creationTimestamp"); found {
		t.Error("creationTimestamp kept")
	}
	if _, found, _ := unstructured.NestedFieldNoCopy(body.Object, "status"); found {
		t.Error("status kept")
	}
	if body.GetLabels()["olm.operatorgroup"] != "oran-o2ims" || body.GetName() != live.GetName() {
		t.Error("identity or labels lost")
	}
	if live.GetResourceVersion() != "42" {
		t.Error("applyBody changed its input")
	}
}

func TestPatchDevCSVMarksTheImage(t *testing.T) {
	patched, err := PatchDevCSV(mustParse(t, installedCSVYAML), mustParse(t, bundleCSVYAML), DevBuildInfo{Image: "quay.io/me/oran-o2ims:dev"})
	if err != nil {
		t.Fatalf("PatchDevCSV: %v", err)
	}
	if got := patched.GetAnnotations()[DevDeployImageAnnotation]; got != "quay.io/me/oran-o2ims:dev" {
		t.Errorf("%s = %q", DevDeployImageAnnotation, got)
	}
}

func TestDevDeployKeepsReleaseBackup(t *testing.T) {
	installed := mustParse(t, installedCSVYAML)
	installed.SetAnnotations(map[string]string{DevDeployImageAnnotation: "quay.io/me/oran-o2ims:old"})
	c := devCluster(t)
	if err := c.Dyn.(*dynfake.FakeDynamicClient).Tracker().Update(kube.GVRCSV, installed, "oran-o2ims"); err != nil {
		t.Fatal(err)
	}
	bundleDir := writeBundle(t, bundleCSVYAML)
	opts := DevDeployOptions{Image: "quay.io/me/oran-o2ims:dev", BundleDir: bundleDir, NoWait: true, Force: true}

	// No backup of the release to keep: refuse rather than save the dev CSV.
	opts.BackupDir = t.TempDir()
	if _, err := DevDeploy(context.Background(), c, opts); err == nil || !strings.Contains(err.Error(), "already a dev deploy") {
		t.Fatalf("redeploy without backup = %v", err)
	}

	// The first dev-deploy's backup is kept as it is.
	release := mustParse(t, installedCSVYAML)
	if _, err := WriteDevBackup(opts.BackupDir, "oran-o2ims", release, nil); err != nil {
		t.Fatal(err)
	}
	results, err := DevDeploy(context.Background(), c, opts)
	if err != nil {
		t.Fatalf("redeploy: %v", err)
	}
	if results[0].Step != "backup" || !strings.HasPrefix(results[0].Detail, "kept ") {
		t.Errorf("backup step = %+v", results[0])
	}
	saved, _, err := ReadDevBackup(opts.BackupDir, "oran-o2ims")
	if err != nil {
		t.Fatal(err)
	}
	if _, marked := saved.GetAnnotations()[DevDeployImageAnnotation]; marked {
		t.Error("the release backup was overwritten with the dev CSV")
	}
}

func TestDevDeployNamespacesBundleManifests(t *testing.T) {
	monitor := mustParse(t, strings.Replace(serviceMonitorYAML, "  namespace: oran-o2ims\n", "", 1))
	if monitor.GetNamespace() != "" {
		t.Fatal("fixture still names a namespace")
	}
	out := inNamespace([]*unstructured.Unstructured{monitor, mustParse(t, `apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: oran-o2ims-dev-1
`)}, "oran-o2ims")
	if out[0].GetNamespace() != "oran-o2ims" {
		t.Errorf("ServiceMonitor namespace = %q", out[0].GetNamespace())
	}
	if out[1].GetNamespace() != "" {
		t.Errorf("ClusterRole namespace = %q", out[1].GetNamespace())
	}
	if monitor.GetNamespace() != "" {
		t.Error("inNamespace changed its input")
	}

	// The dry run applies the bundle's other manifests too.
	bundleDir := writeBundle(t, bundleCSVYAML, serviceMonitorYAML)
	results, err := DevDeploy(context.Background(), devCluster(t), DevDeployOptions{
		Image: "quay.io/me/oran-o2ims:dev", BundleDir: bundleDir, NoWait: true, Force: true, DryRun: true,
	})
	if err != nil {
		t.Fatalf("dry run: %v", err)
	}
	found := false
	for _, r := range results {
		if strings.Contains(r.Detail, "ServiceMonitor oran-o2ims/o2") {
			found = true
		}
	}
	if !found {
		t.Errorf("dry run skipped the bundle's ServiceMonitor: %+v", results)
	}
}

// A backup that cannot be written stops dev-deploy before anything is applied.
func TestDevDeployStopsWhenBackupFails(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c := devCluster(t)
	results, err := DevDeploy(context.Background(), c, DevDeployOptions{
		Image: "quay.io/me/oran-o2ims:dev", BundleDir: writeBundle(t, bundleCSVYAML, crdYAML),
		BackupDir: blocker, NoWait: true, Force: true,
	})
	if err == nil || !strings.Contains(err.Error(), "creating") {
		t.Fatalf("backup failure = %v", err)
	}
	if len(results) != 1 || results[0].Step != "backup" {
		t.Errorf("results = %+v, want only the failed backup step", results)
	}
	for _, action := range c.Dyn.(*dynfake.FakeDynamicClient).Actions() {
		if action.GetVerb() == "patch" {
			t.Errorf("applied %s after the backup failed", action.GetResource().Resource)
		}
	}
}

func TestPatchDevCSVRecordsIdentity(t *testing.T) {
	patched, err := PatchDevCSV(mustParse(t, installedCSVYAML), mustParse(t, bundleCSVYAML),
		DevBuildInfo{Image: "quay.io/me/oran-o2ims:dev", Commit: "a1b2c3d4", Branch: "my-branch"})
	if err != nil {
		t.Fatal(err)
	}
	annotations := patched.GetAnnotations()
	if annotations[DevDeployCommitAnnotation] != "a1b2c3d4" || annotations[DevDeployBranchAnnotation] != "my-branch" {
		t.Errorf("annotations = %v", annotations)
	}

	// Without a commit or branch, the annotations are absent rather than empty.
	bare, err := PatchDevCSV(mustParse(t, installedCSVYAML), mustParse(t, bundleCSVYAML), DevBuildInfo{Image: "img"})
	if err != nil {
		t.Fatal(err)
	}
	if _, found := bare.GetAnnotations()[DevDeployCommitAnnotation]; found {
		t.Error("an empty commit was recorded")
	}
	if _, found := bare.GetAnnotations()[DevDeployBranchAnnotation]; found {
		t.Error("an empty branch was recorded")
	}
}

func TestImageDigest(t *testing.T) {
	cases := map[string]string{
		"docker-pullable://quay.io/me/oran-o2ims@sha256:abc123": "sha256:abc123",
		"quay.io/me/oran-o2ims@sha256:def":                      "sha256:def",
		"quay.io/me/oran-o2ims:dev":                             "",
		"":                                                      "",
	}
	for in, want := range cases {
		if got := imageDigest(in); got != want {
			t.Errorf("imageDigest(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRunningImageDigest(t *testing.T) {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "oran-o2ims", Name: "oran-o2ims-controller-manager-1",
			Labels: map[string]string{"app": "oran-o2ims-controller-manager"}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{
			{Name: "manager", ImageID: "docker-pullable://quay.io/me/oran-o2ims@sha256:deadbeef"},
		}},
	}
	c := kubetest.Clients([]runtime.Object{pod})
	digest := runningImageDigest(context.Background(), c, "oran-o2ims", mustParse(t, bundleCSVYAML))
	if digest != "sha256:deadbeef" {
		t.Errorf("digest = %q", digest)
	}

	// A pod that runs nothing from the CSV is ignored.
	other := kubetest.Clients([]runtime.Object{
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "oran-o2ims", Name: "unrelated-1"},
			Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{ImageID: "x@sha256:no"}}}},
	})
	if got := runningImageDigest(context.Background(), other, "oran-o2ims", mustParse(t, bundleCSVYAML)); got != "" {
		t.Errorf("unrelated pod digest = %q", got)
	}
}

func TestDevDeployRecordsTheDigest(t *testing.T) {
	const image = "quay.io/me/oran-o2ims:dev"
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "oran-o2ims", Name: "oran-o2ims-controller-manager-1",
			Labels: map[string]string{"app": "oran-o2ims-controller-manager"}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{
			{Name: "manager", ImageID: "docker-pullable://quay.io/me/oran-o2ims@sha256:cafe"},
		}},
	}
	c := devClients(t, []runtime.Object{devDeployment(image, 1), pod})
	d := c.Dyn.(*dynfake.FakeDynamicClient)
	if err := d.Tracker().Update(kube.GVRCSV,
		mustParse(t, installedCSVYAML+"status:\n  phase: Succeeded\n"), "oran-o2ims"); err != nil {
		t.Fatal(err)
	}
	if _, err := DevDeploy(context.Background(), c, DevDeployOptions{
		Image: image, BundleDir: writeBundle(t, bundleCSVYAML), BackupDir: t.TempDir(),
		Commit: "a1b2c3d4", Branch: "b", Timeout: time.Second, Interval: 5 * time.Millisecond,
	}); err != nil {
		t.Fatalf("DevDeploy: %v", err)
	}
	csv, err := c.Dyn.Resource(kube.GVRCSV).Namespace("oran-o2ims").Get(context.Background(), "oran-o2ims.v5.0.0", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	annotations := csv.GetAnnotations()
	if annotations[DevDeployDigestAnnotation] != "sha256:cafe" ||
		annotations[DevDeployCommitAnnotation] != "a1b2c3d4" ||
		annotations[DevDeployDeployedAnnotation] == "" {
		t.Errorf("annotations = %v", annotations)
	}
}

func TestDevDeployRollbackOnFail(t *testing.T) {
	c := devCluster(t)
	results, err := DevDeploy(context.Background(), c, DevDeployOptions{
		Image: "quay.io/me/oran-o2ims:dev", BundleDir: writeBundle(t, bundleCSVYAML),
		BackupDir: t.TempDir(), Force: true, RollbackOnFail: true,
		Timeout: 20 * time.Millisecond, Interval: 5 * time.Millisecond,
	})
	if err == nil || !strings.Contains(err.Error(), "did not succeed") {
		t.Fatalf("error = %v", err)
	}
	last := results[len(results)-1]
	if last.Step != "rollback" {
		t.Errorf("last step = %+v", last)
	}
	csv, getErr := c.Dyn.Resource(kube.GVRCSV).Namespace("oran-o2ims").Get(context.Background(), "oran-o2ims.v5.0.0", metav1.GetOptions{})
	if getErr != nil {
		t.Fatal(getErr)
	}
	if version, _, _ := unstructured.NestedString(csv.Object, "spec", "version"); version != "5.0.0" {
		t.Errorf("the release was not restored; version = %s", version)
	}
	if _, marked := csv.GetAnnotations()[DevDeployImageAnnotation]; marked {
		t.Error("the restored release CSV is still annotated as a dev build")
	}
}

// succeedInstalledCSV marks the installed CSV Succeeded so a wait returns.
func succeedInstalledCSV(t *testing.T, c *kube.Clients) {
	t.Helper()
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	if err := d.Tracker().Update(kube.GVRCSV,
		mustParse(t, installedCSVYAML+"status:\n  phase: Succeeded\n"), "oran-o2ims"); err != nil {
		t.Fatal(err)
	}
}

func TestDevDeployVerify(t *testing.T) {
	const image = "quay.io/me/oran-o2ims:dev"
	opts := func(verify func(context.Context) error) DevDeployOptions {
		return DevDeployOptions{
			Image: image, BundleDir: writeBundle(t, bundleCSVYAML), BackupDir: t.TempDir(),
			Force: true, Timeout: time.Second, Interval: 5 * time.Millisecond,
			Verify: verify, RollbackOnFail: true,
		}
	}

	// A passing check is a step, not a rollback.
	c := devClients(t, []runtime.Object{devDeployment(image, 1)})
	succeedInstalledCSV(t, c)
	results, err := DevDeploy(context.Background(), c, opts(func(context.Context) error { return nil }))
	if err != nil {
		t.Fatalf("DevDeploy: %v", err)
	}
	if last := results[len(results)-1]; last.Step != "verify" || !strings.Contains(last.Detail, "passed") {
		t.Errorf("last result = %+v", last)
	}

	// A failing check fails the deploy and restores the release.
	failing := devClients(t, []runtime.Object{devDeployment(image, 1)})
	succeedInstalledCSV(t, failing)
	results, err = DevDeploy(context.Background(), failing,
		opts(func(context.Context) error { return errors.New("boom") }))
	if err == nil || !strings.Contains(err.Error(), "verification failed: boom") {
		t.Fatalf("error = %v", err)
	}
	if last := results[len(results)-1]; last.Step != "rollback" {
		t.Errorf("last result = %+v", last)
	}
}

func TestDevDeployRollbackFailureIsReported(t *testing.T) {
	c := devCluster(t)
	// The release backup read succeeds, but restoring it fails.
	d := c.Dyn.(*dynfake.FakeDynamicClient)
	d.PrependReactor("patch", "clusterserviceversions", func(action k8stesting.Action) (bool, runtime.Object, error) {
		patched, ok := action.(k8stesting.PatchActionImpl)
		if ok && patched.PatchType == types.ApplyPatchType && strings.Contains(string(patched.Patch), "5.1.0") {
			return false, nil, nil
		}
		return true, nil, errors.New("restore denied")
	})
	_, err := DevDeploy(context.Background(), c, DevDeployOptions{
		Image: "quay.io/me/oran-o2ims:dev", BundleDir: writeBundle(t, bundleCSVYAML),
		BackupDir: t.TempDir(), Force: true, RollbackOnFail: true,
		Timeout: 20 * time.Millisecond, Interval: 5 * time.Millisecond,
	})
	if err == nil || !strings.Contains(err.Error(), "rollback also failed") {
		t.Errorf("error = %v", err)
	}
}

func TestHasNamePrefix(t *testing.T) {
	if !hasNamePrefix("oran-o2ims-controller-manager-1", map[string]bool{"oran-o2ims-controller-manager": true}) {
		t.Error("a prefixed pod name was not recognised")
	}
	if hasNamePrefix("other-1", map[string]bool{"oran-o2ims-controller-manager": true}) {
		t.Error("an unrelated pod name was recognised")
	}
}

func TestRecordDevImageDigestFailuresAreLogged(t *testing.T) {
	csv := mustParse(t, bundleCSVYAML)
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "oran-o2ims", Name: "oran-o2ims-controller-manager-1",
			Labels: map[string]string{"app": "oran-o2ims-controller-manager"}},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{
			{ImageID: "docker-pullable://quay.io/me/oran-o2ims@sha256:cafe"},
		}},
	}
	c := kubetest.Clients([]runtime.Object{pod}, mustParse(t, installedCSVYAML))
	d := c.Dyn.(*dynfake.FakeDynamicClient)
	d.PrependReactor("patch", "clusterserviceversions", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("denied")
	})
	var logged []string
	recordDevImageDigest(context.Background(), c, "oran-o2ims", csv,
		DevDeployOptions{Log: func(line string) { logged = append(logged, line) }})
	if len(logged) == 0 || !strings.Contains(logged[0], "recording the image digest") {
		t.Errorf("logged = %v", logged)
	}

	// No digest to record is logged and writes nothing.
	logged = nil
	recordDevImageDigest(context.Background(), kubetest.Clients(nil), "oran-o2ims", csv,
		DevDeployOptions{Log: func(line string) { logged = append(logged, line) }})
	if len(logged) == 0 || !strings.Contains(logged[0], "could not read the running image digest") {
		t.Errorf("logged = %v", logged)
	}
}
