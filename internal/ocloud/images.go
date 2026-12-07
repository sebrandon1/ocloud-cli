package ocloud

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

// ImageSet is one ClusterImageSet as `hub images` reports it.
type ImageSet struct {
	Name         string `json:"name" yaml:"name"`
	Version      string `json:"version,omitempty" yaml:"version,omitempty"`
	ReleaseImage string `json:"releaseImage" yaml:"releaseImage"`
	// Pullable is nil when the registry was not asked.
	Pullable *bool `json:"pullable,omitempty" yaml:"pullable,omitempty"`
}

// ImageSetOptions configures ImageSets.
type ImageSetOptions struct {
	// Version keeps the sets whose version starts with it, such as "4.22".
	Version string
	// PullSecret and Images enable the registry check when both are set.
	PullSecret []byte
	Images     ImageChecker
}

// ImageSets lists the ClusterImageSets a template can name, by name.
func ImageSets(ctx context.Context, c *kube.Clients, opts ImageSetOptions) ([]ImageSet, error) {
	list, err := c.Dyn.Resource(kube.GVRClusterImageSet).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing ClusterImageSets: %w", err)
	}

	sets := make([]ImageSet, 0, len(list.Items))
	for i := range list.Items {
		item := &list.Items[i]
		image := str(item, "spec", "releaseImage")
		set := ImageSet{
			Name:         item.GetName(),
			ReleaseImage: image,
			Version:      imageSetVersion(item.GetName(), image),
		}
		if opts.Version != "" && !strings.HasPrefix(set.Version, opts.Version) {
			continue
		}
		sets = append(sets, set)
	}
	sort.Slice(sets, func(i, j int) bool { return sets[i].Name < sets[j].Name })

	if opts.PullSecret != nil && opts.Images != nil {
		images := make([]string, 0, len(sets))
		for _, s := range sets {
			images = append(images, s.ReleaseImage)
		}
		bad := pullableImages(ctx, images, opts.Images, opts.PullSecret)
		for i := range sets {
			if sets[i].ReleaseImage == "" {
				continue
			}
			ok := bad[sets[i].ReleaseImage] == nil
			sets[i].Pullable = &ok
		}
	}
	return sets, nil
}

// versionRE finds an OpenShift version such as 4.22 or 4.22.24, and not the
// "16" in a name like cnfdt16-image.
var versionRE = regexp.MustCompile(`(?:^|[^0-9.])(\d+\.\d+(?:\.\d+)?)`)

// imageSetVersion reads the version from the image set's name, which is the
// convention (img4.22.24-x86-64-appsub), or from the release image's tag
// when the name carries none.
func imageSetVersion(name, releaseImage string) string {
	if m := versionRE.FindStringSubmatch(name); m != nil {
		return m[1]
	}
	if i := strings.LastIndex(releaseImage, ":"); i >= 0 {
		if m := versionRE.FindStringSubmatch(releaseImage[i+1:]); m != nil {
			return m[1]
		}
	}
	return ""
}

// pullableImages checks each distinct image once, in parallel, and returns
// the ones the registry did not answer for.
func pullableImages(ctx context.Context, images []string, check ImageChecker, pullSecret []byte) map[string]error {
	unique := make([]string, 0, len(images))
	seen := map[string]bool{}
	for _, image := range images {
		if image == "" || seen[image] {
			continue
		}
		seen[image] = true
		unique = append(unique, image)
	}

	bad := map[string]error{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for _, image := range unique {
		wg.Add(1)
		go func(image string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if err := check(ctx, image, pullSecret); err != nil {
				mu.Lock()
				bad[image] = err
				mu.Unlock()
			}
		}(image)
	}
	wg.Wait()
	return bad
}
