package ocloud

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kfake "k8s.io/client-go/kubernetes/fake"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/o2"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

func TestMustGatherNamespaceAndProfile(t *testing.T) {
	ctx := context.Background()
	clients := mustGatherHub(t)
	if got := mustGatherOCMNamespace(ctx, clients); got != DefaultOCMNamespace {
		t.Errorf("namespace = %q", got)
	}
	csv := kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "custom-ns", "o-cloud-manager.v5.1.0", map[string]any{
		"spec": map[string]any{"version": "5.1.0"}, "status": map[string]any{"phase": "Succeeded"},
	})
	custom := kubetest.Clients(nil, csv)
	if got := mustGatherOCMNamespace(ctx, custom); got != "custom-ns" {
		t.Errorf("custom namespace = %q", got)
	}
}

func TestMustGatherObjectErrors(t *testing.T) {
	ctx := context.Background()
	clients := mustGatherHub(t)
	ct, err := clients.Dyn.Resource(kube.GVRClusterTemplate).Namespace(ctNS).Get(ctx, "example.v1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ct.Object["spec"].(map[string]any)["templateDefaults"].(map[string]any)["clusterInstanceDefaults"] = "missing"
	if _, err := clients.Dyn.Resource(kube.GVRClusterTemplate).Namespace(ctNS).Update(ctx, ct, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := collectMustGatherObjects(ctx, clients, "", func(string, []byte) error { return nil }); err == nil {
		t.Error("missing referenced ConfigMap accepted")
	}
	clients = mustGatherHub(t)
	if _, err := collectMustGatherObjects(ctx, clients, "", func(string, []byte) error { return errors.New("write failed") }); err == nil {
		t.Error("object write failure not reported")
	}
}

func TestMustGatherLogAndO2Errors(t *testing.T) {
	ctx := context.Background()
	clients := mustGatherHub(t)
	clients.Kube = kfake.NewClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "oran-o2ims-controller-manager-abc", Namespace: "oran-o2ims"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "manager"}}},
	})
	status := collectMustGatherLogs(ctx, clients, MustGatherOptions{NoLogs: false}, "missing-target", func(string, []byte) error {
		return errors.New("write failed")
	})
	if status.Status != CollectorFailed {
		t.Errorf("logs = %+v", status)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"globalLocations":[]}`)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client, err := o2.New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	o2status := collectO2(ctx, client, "v1", func(string, any) error { return errors.New("write failed") })
	if o2status.Status != CollectorFailed {
		t.Errorf("o2 = %+v", o2status)
	}
}

func TestMustGatherDefaultsAndDiagnoseError(t *testing.T) {
	ctx := context.Background()
	clients := mustGatherHub(t)
	result, err := CollectMustGather(ctx, clients, MustGatherOptions{
		Dest: t.TempDir(), NoLogs: true, Profile: version.Profiles["4.22"],
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Manifest.Since != "24h0m0s" || result.Manifest.Created.IsZero() {
		t.Errorf("defaults = %+v", result.Manifest)
	}

	result, err = CollectMustGather(ctx, clients, MustGatherOptions{
		Dest: t.TempDir(), Cluster: "missing", NoLogs: true, Profile: version.Profiles["4.22"],
	})
	if err != nil {
		t.Fatal(err)
	}
	var diagnose CollectorStatus
	for _, c := range result.Manifest.Collectors {
		if c.Name == "diagnose" {
			diagnose = c
		}
	}
	if diagnose.Status != CollectorFailed {
		t.Errorf("diagnose = %+v", diagnose)
	}
}

func TestMustGatherFileErrors(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "sub"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeMustGatherFile(root, "sub/file", []byte("x"), map[string]string{}); err == nil {
		t.Error("parent file accepted")
	}
	if err := os.MkdirAll(filepath.Join(root, "fifo"), 0o700); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(root, "fifo", "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeMustGatherArchive(root, filepath.Join(t.TempDir(), "x.tar.gz")); err == nil {
		t.Error("non-regular file archived")
	}
}
