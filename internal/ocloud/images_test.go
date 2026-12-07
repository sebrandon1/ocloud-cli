package ocloud

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func TestImageSetVersionSources(t *testing.T) {
	tests := []struct {
		name    string
		image   string
		want    string
		comment string
	}{
		{"img4.22.24-x86-64-appsub", "quay.io/openshift-release-dev/ocp-release@sha256:abc", "4.22.24", "from the name"},
		{"img4.20.0-multi-appsub", "quay.io/x@sha256:abc", "4.20.0", "from the name"},
		{"cnfdt16-image", "registry.ci.openshift.org/ocp/release:4.22.0-0.nightly-2026-11-03-073516", "4.22.0", "from the tag when the name has none"},
		{"loose-name", "quay.io/x:4.21.3", "4.21.3", "from the tag"},
		{"loose-name", "quay.io/x@sha256:deadbeef", "", "nothing to read"},
	}
	for _, tt := range tests {
		if got := imageSetVersion(tt.name, tt.image); got != tt.want {
			t.Errorf("imageSetVersion(%q, %q) = %q, want %q (%s)", tt.name, tt.image, got, tt.want, tt.comment)
		}
	}
}

func TestImageSetsListsSorted(t *testing.T) {
	c := kubetest.Clients(nil,
		imageSetObj("img4.22.24-x86-64-appsub", "quay.io/r@sha256:aaa"),
		imageSetObj("img4.20.0-x86-64-appsub", "quay.io/r@sha256:bbb"),
		imageSetObj("cnfdt16-image", "registry.ci:4.22.0-0.nightly-x"),
	)
	sets, err := ImageSets(context.Background(), c, ImageSetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"cnfdt16-image", "img4.20.0-x86-64-appsub", "img4.22.24-x86-64-appsub"}
	if len(sets) != len(want) {
		t.Fatalf("got %d sets, want %d", len(sets), len(want))
	}
	for i, name := range want {
		if sets[i].Name != name {
			t.Errorf("set %d = %q, want %q", i, sets[i].Name, name)
		}
	}

	filtered, err := ImageSets(context.Background(), c, ImageSetOptions{Version: "4.22"})
	if err != nil {
		t.Fatal(err)
	}
	if len(filtered) != 2 {
		t.Errorf("version filter kept %d sets, want 2: %+v", len(filtered), filtered)
	}
	for _, s := range filtered {
		if s.Version == "" || s.Version[:4] != "4.22" {
			t.Errorf("filter kept %q version %q", s.Name, s.Version)
		}
	}
}

func TestImageSetsListError(t *testing.T) {
	c := kubetest.Clients(nil)
	fake, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	fake.PrependReactor("list", "clusterimagesets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom")
	})

	if _, err := ImageSets(context.Background(), c, ImageSetOptions{}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("err = %v", err)
	}
}

func TestImageSetsChecksEachImageOnce(t *testing.T) {
	c := kubetest.Clients(nil,
		imageSetObj("good-4.22.1", "quay.io/r@sha256:good"),
		imageSetObj("pruned-4.22.2", "registry.ci:4.22.0-0.nightly-gone"),
		// A second name for the pruned image must not be checked twice.
		imageSetObj("pruned-again-4.22.2", "registry.ci:4.22.0-0.nightly-gone"),
	)

	var mu sync.Mutex
	calls := map[string]int{}
	check := func(_ context.Context, image string, _ []byte) error {
		mu.Lock()
		calls[image]++
		mu.Unlock()
		if image == "registry.ci:4.22.0-0.nightly-gone" {
			return errors.New("manifest unknown")
		}
		return nil
	}

	sets, err := ImageSets(context.Background(), c, ImageSetOptions{Images: check, PullSecret: []byte(`{"auths":{}}`)})
	if err != nil {
		t.Fatal(err)
	}
	if calls["registry.ci:4.22.0-0.nightly-gone"] != 1 {
		t.Errorf("pruned image checked %d times, want 1", calls["registry.ci:4.22.0-0.nightly-gone"])
	}
	for _, s := range sets {
		switch s.Name {
		case "good-4.22.1":
			if s.Pullable == nil || !*s.Pullable {
				t.Errorf("%s = %v, want pullable", s.Name, s.Pullable)
			}
		case "pruned-4.22.2", "pruned-again-4.22.2":
			if s.Pullable == nil || *s.Pullable {
				t.Errorf("%s = %v, want pruned", s.Name, s.Pullable)
			}
		}
	}

	// An image set with no release image has nothing to ask about.
	empty := kubetest.Clients(nil, imageSetObj("no-image-4.22.9", ""))
	emptySets, err := ImageSets(context.Background(), empty, ImageSetOptions{Images: check, PullSecret: []byte(`{"auths":{}}`)})
	if err != nil || len(emptySets) != 1 || emptySets[0].Pullable != nil {
		t.Errorf("empty release image: %+v, %v", emptySets, err)
	}

	// Without a pull secret the registry is never asked.
	unchecked, err := ImageSets(context.Background(), c, ImageSetOptions{Images: check})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range unchecked {
		if s.Pullable != nil {
			t.Errorf("%s has a pullability verdict without a pull secret", s.Name)
		}
	}
}
