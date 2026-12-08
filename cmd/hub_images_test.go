package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func cisObj(name, image string) runtime.Object {
	return kubetest.Obj("hive.openshift.io/v1", "ClusterImageSet", "", name, map[string]any{
		"spec": map[string]any{"releaseImage": image},
	})
}

// imagesHub is a fake hub with three image sets and the pull secret that
// --check reads.
func imagesHub() *kube.Clients {
	typed := []runtime.Object{
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "openshift-config", Name: "pull-secret"},
			Data: map[string][]byte{corev1.DockerConfigJsonKey: []byte(`{"auths":{}}`)}},
	}
	return kubetest.Clients(typed,
		cisObj("img4.22.24-x86-64-appsub", "quay.io/r@sha256:good22"),
		cisObj("img4.20.0-x86-64-appsub", "quay.io/r@sha256:good20"),
		cisObj("cnfdt16-image", "registry.ci:4.22.0-0.nightly-gone"),
	)
}

func TestHubImages(t *testing.T) {
	useClients(t, imagesHub())

	out := mustRun(t, "hub", "images")
	for _, want := range []string{"NAME", "VERSION", "RELEASE", "img4.22.24-x86-64-appsub", "4.22.24", "cnfdt16-image", "4.22.0"} {
		if !strings.Contains(out, want) {
			t.Errorf("images output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "4.20.0") == false {
		t.Errorf("images output missing the 4.20 set:\n%s", out)
	}
	// The STATE column only exists when the registry was asked.
	if strings.Contains(out, "STATE") {
		t.Errorf("unchecked listing has a STATE column:\n%s", out)
	}
}

func TestHubImagesVersionFilter(t *testing.T) {
	useClients(t, imagesHub())

	out := mustRun(t, "hub", "images", "--version", "4.22")
	if !strings.Contains(out, "img4.22.24-x86-64-appsub") || !strings.Contains(out, "cnfdt16-image") {
		t.Errorf("filter dropped a 4.22 set:\n%s", out)
	}
	if strings.Contains(out, "img4.20.0-x86-64-appsub") {
		t.Errorf("filter kept a 4.20 set:\n%s", out)
	}
}

func TestHubImagesJSON(t *testing.T) {
	useClients(t, imagesHub())

	var sets []ocloud.ImageSet
	if err := json.Unmarshal([]byte(mustRun(t, "hub", "images", "-o", "json", "--version", "4.22")), &sets); err != nil {
		t.Fatalf("decoding json: %v", err)
	}
	if len(sets) != 2 || sets[0].Name != "cnfdt16-image" || sets[0].Version != "4.22.0" {
		t.Errorf("sets = %+v", sets)
	}
	if sets[0].Pullable != nil {
		t.Errorf("Pullable set without --check: %v", *sets[0].Pullable)
	}
}

func TestHubImagesCheck(t *testing.T) {
	useClients(t, imagesHub())
	// The images are checked concurrently.
	var checked atomic.Int32
	useImageChecker(t, func(_ context.Context, image string, _ []byte) error {
		checked.Add(1)
		if image == "registry.ci:4.22.0-0.nightly-gone" {
			return errors.New("manifest unknown")
		}
		return nil
	})

	out := mustRun(t, "hub", "images", "--check", "--version", "4.22")
	if !strings.Contains(out, "STATE") {
		t.Errorf("--check did not add a STATE column:\n%s", out)
	}
	if !strings.Contains(out, "pruned") || !strings.Contains(out, "pullable") {
		t.Errorf("--check states:\n%s", out)
	}
	if n := checked.Load(); n != 2 {
		t.Errorf("checked %d images, want 2", n)
	}
}

func TestHubImagesCheckNeedsPullSecret(t *testing.T) {
	// A hub whose pull secret is missing must say so rather than silently
	// skipping the check.
	useClients(t, kubetest.Clients(nil, cisObj("img4.22.1", "quay.io/r@sha256:a")))

	if _, err := run(t, "hub", "images", "--check"); err == nil || !strings.Contains(err.Error(), "pull-secret") {
		t.Errorf("err = %v", err)
	}
}

func TestHubImagesEmpty(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	out := mustRun(t, "hub", "images")
	if !strings.Contains(out, "(none)") {
		t.Errorf("empty listing =\n%s", out)
	}
}

func TestHubImagesYAML(t *testing.T) {
	useClients(t, imagesHub())
	out := mustRun(t, "hub", "images", "-o", "yaml", "--version", "4.22")
	if !strings.Contains(out, "name: img4.22.24-x86-64-appsub") {
		t.Errorf("yaml output =\n%s", out)
	}
}

func TestImageSetState(t *testing.T) {
	yes, no := true, false
	for _, tt := range []struct {
		in   *bool
		want string
	}{
		{nil, "-"},
		{&yes, "pullable"},
		{&no, "pruned"},
	} {
		if got := imageSetState(tt.in); got != tt.want {
			t.Errorf("imageSetState(%v) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// printImageSets with --check and nothing to list still renders a valid row.
func TestPrintImageSetsCheckedEmpty(t *testing.T) {
	var buf bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&buf)
	if err := printImageSets(cmd, nil, true); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "STATE") || !strings.Contains(out, "(none)") {
		t.Errorf("checked empty table =\n%s", out)
	}
}

func TestHubImagesListError(t *testing.T) {
	c := imagesHub()
	fake, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	fake.PrependReactor("list", "clusterimagesets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom")
	})
	useClients(t, c)

	if _, err := run(t, "hub", "images"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("err = %v", err)
	}
}

func TestHubImagesClientError(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no kubeconfig") }
	t.Cleanup(func() { newClients = prev })

	if _, err := run(t, "hub", "images"); err == nil || !strings.Contains(err.Error(), "no kubeconfig") {
		t.Errorf("err = %v", err)
	}
}
