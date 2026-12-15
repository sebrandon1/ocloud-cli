package ocloud

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func readyPod(ns, name, app, imageID string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: map[string]string{"app": app}},
		Status: corev1.PodStatus{
			Phase:             corev1.PodRunning,
			Conditions:        []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}},
			ContainerStatuses: []corev1.ContainerStatus{{Name: "manager", ImageID: imageID}},
		},
	}
}

func TestDevDeployStatusRelease(t *testing.T) {
	backupDir := t.TempDir()
	c := kubetest.Clients(
		[]runtime.Object{readyPod("oran-o2ims", "oran-o2ims-controller-manager-1", "oran-o2ims-controller-manager", "")},
		mustParse(t, installedCSVYAML),
	)
	info, err := DevDeployStatus(context.Background(), c, "", backupDir)
	if err != nil {
		t.Fatalf("DevDeployStatus: %v", err)
	}
	if info.Dev || info.CSV != "oran-o2ims.v5.0.0" || info.Namespace != "oran-o2ims" {
		t.Errorf("info = %+v", info)
	}
	if info.BackupFound || info.PodsReady != 1 || info.PodsTotal != 1 {
		t.Errorf("info = %+v", info)
	}
	if len(info.Warnings) != 0 {
		t.Errorf("warnings = %v", info.Warnings)
	}
}

func TestDevDeployStatusDevBuild(t *testing.T) {
	backupDir := t.TempDir()
	dev := mustParse(t, installedCSVYAML)
	dev.SetAnnotations(map[string]string{
		DevDeployImageAnnotation:    "quay.io/me/oran-o2ims:dev",
		DevDeployCommitAnnotation:   "a1b2c3d4",
		DevDeployBranchAnnotation:   "my-branch",
		DevDeployDigestAnnotation:   "sha256:old",
		DevDeployDeployedAnnotation: "2026-12-15T18:00:00Z",
	})
	if _, err := WriteDevBackup(backupDir, "oran-o2ims", mustParse(t, installedCSVYAML), nil); err != nil {
		t.Fatal(err)
	}
	c := kubetest.Clients(
		[]runtime.Object{readyPod("oran-o2ims", "oran-o2ims-controller-manager-1", "oran-o2ims-controller-manager",
			"docker-pullable://quay.io/me/oran-o2ims@sha256:new")},
		dev,
	)
	info, err := DevDeployStatus(context.Background(), c, "", backupDir)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Dev || info.Image != "quay.io/me/oran-o2ims:dev" || info.Commit != "a1b2c3d4" ||
		info.Branch != "my-branch" || info.Digest != "sha256:old" || info.RunningDigest != "sha256:new" {
		t.Errorf("info = %+v", info)
	}
	if !info.BackupFound {
		t.Error("the saved release backup was not found")
	}
	if len(info.Warnings) != 1 || !strings.Contains(info.Warnings[0], "differs") {
		t.Errorf("warnings = %v", info.Warnings)
	}

	// Without a commit or digest, the warnings say so.
	bare := mustParse(t, installedCSVYAML)
	bare.SetAnnotations(map[string]string{DevDeployImageAnnotation: "quay.io/me/oran-o2ims:dev"})
	info, err = DevDeployStatus(context.Background(), kubetest.Clients(nil, bare), "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Warnings) != 1 || !strings.Contains(info.Warnings[0], "no commit") {
		t.Errorf("warnings = %v", info.Warnings)
	}
}

func TestDevDeployStatusPrefersTheDevCSV(t *testing.T) {
	release := mustParse(t, installedCSVYAML)
	dev := mustParse(t, strings.Replace(installedCSVYAML, "oran-o2ims.v5.0.0", "o-cloud-manager.v5.0.0", 1))
	dev.SetAnnotations(map[string]string{DevDeployImageAnnotation: "quay.io/me/oran-o2ims:dev"})
	c := kubetest.Clients(nil, release, dev)
	info, err := DevDeployStatus(context.Background(), c, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if info.CSV != "o-cloud-manager.v5.0.0" || !info.Dev {
		t.Errorf("info = %+v", info)
	}

	if _, err := DevDeployStatus(context.Background(), kubetest.Clients(nil), "", t.TempDir()); err == nil ||
		!strings.Contains(err.Error(), "no installed ClusterServiceVersion") {
		t.Errorf("no CSV = %v", err)
	}
}

func TestFindHubCSVSkipsCopies(t *testing.T) {
	copied := mustParse(t, installedCSVYAML)
	copied.SetNamespace("assisted-installer")
	copied.SetLabels(map[string]string{olmCopiedFromLabel: "oran-o2ims"})
	found, err := findHubCSV(context.Background(), kubetest.Clients(nil, copied, mustParse(t, installedCSVYAML)), "")
	if err != nil {
		t.Fatal(err)
	}
	if found.GetNamespace() != "oran-o2ims" {
		t.Errorf("found %s/%s", found.GetNamespace(), found.GetName())
	}
}

func TestFindHubCSVScoring(t *testing.T) {
	other := mustParse(t, `apiVersion: operators.coreos.com/v1alpha1
kind: ClusterServiceVersion
metadata:
  name: openshift-gitops-operator.v1.13.3
  namespace: oran-o2ims
`)
	// The operator's own package wins over an unrelated CSV.
	found, err := findHubCSV(context.Background(), kubetest.Clients(nil, other, mustParse(t, installedCSVYAML)), "")
	if err != nil || found.GetName() != "oran-o2ims.v5.0.0" {
		t.Errorf("found %v, %v", found.GetName(), err)
	}
	// With only unrelated CSVs, the first is reported rather than an error.
	found, err = findHubCSV(context.Background(), kubetest.Clients(nil, other), "")
	if err != nil || found.GetName() != other.GetName() {
		t.Errorf("only unrelated = %v, %v", found.GetName(), err)
	}
	if _, err := findHubCSV(context.Background(), kubetest.Clients(nil), ""); err == nil {
		t.Error("no CSV: expected an error")
	}
}

func TestDevDeployStatusSurvivesAPodListFailure(t *testing.T) {
	c := kubetest.Clients(nil, mustParse(t, installedCSVYAML))
	k := c.Kube.(*kfake.Clientset)
	k.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom")
	})
	info, err := DevDeployStatus(context.Background(), c, "", t.TempDir())
	if err != nil {
		t.Fatalf("DevDeployStatus: %v", err)
	}
	if info.PodsTotal != 0 || info.PodsReady != 0 {
		t.Errorf("pods = %d/%d", info.PodsReady, info.PodsTotal)
	}
	if _, err := findHubCSV(context.Background(), c, ""); err != nil {
		t.Errorf("findHubCSV: %v", err)
	}
}

func TestDevDeployStatusWithoutADigest(t *testing.T) {
	csv := mustParse(t, installedCSVYAML)
	csv.SetAnnotations(map[string]string{
		DevDeployImageAnnotation:  "quay.io/me/oran-o2ims:dev",
		DevDeployCommitAnnotation: "a1b2c3d4",
	})
	info, err := DevDeployStatus(context.Background(), kubetest.Clients(nil, csv), "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Warnings) != 1 || !strings.Contains(info.Warnings[0], "no image digest") {
		t.Errorf("warnings = %v", info.Warnings)
	}
}
