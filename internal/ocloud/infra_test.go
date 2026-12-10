package ocloud

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func validConfig() *LabConfig {
	return &LabConfig{
		Location: LocationConfig{Name: "example-location", Description: "Example lab", Address: "1 Example Way"},
		Site:     SiteConfig{Name: "example-site"},
		Pool:     PoolConfig{Name: "example-pool"},
	}
}

func TestValidate(t *testing.T) {
	if err := validConfig().Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}

	cases := map[string]func(*LabConfig){
		"location name":   func(c *LabConfig) { c.Location.Name = "" },
		"site name":       func(c *LabConfig) { c.Site.Name = "" },
		"pool name":       func(c *LabConfig) { c.Pool.Name = "" },
		"invalid name":    func(c *LabConfig) { c.Pool.Name = "Not_Valid" },
		"missing address": func(c *LabConfig) { c.Location.Address = "" },
		"bad namespace":   func(c *LabConfig) { c.Namespace = "Bad_NS" },
	}
	for name, mutate := range cases {
		cfg := validConfig()
		mutate(cfg)
		if err := cfg.Validate(); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestLoadLab(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lab.yaml")
	content := `location:
  name: example-location
  address: 1 Example Way
site:
  name: example-site
pool:
  name: example-pool
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadLab(path)
	if err != nil {
		t.Fatalf("LoadLab: %v", err)
	}
	if cfg.Location.Name != "example-location" || cfg.Pool.Name != "example-pool" {
		t.Errorf("cfg = %+v", cfg)
	}

	if _, err := LoadLab(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Error("expected an error for a missing file")
	}

	bad := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(bad, []byte("location: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadLab(bad); err == nil || !strings.Contains(err.Error(), "location.name is required") {
		t.Errorf("err = %v", err)
	}
}

func TestNamespaceFor(t *testing.T) {
	cfg := validConfig()
	if got := cfg.NamespaceFor("oran-o2ims"); got != "oran-o2ims" {
		t.Errorf("NamespaceFor = %q", got)
	}
	cfg.Namespace = "custom"
	if got := cfg.NamespaceFor("oran-o2ims"); got != "custom" {
		t.Errorf("NamespaceFor = %q, want the file value", got)
	}
}

func TestObjects(t *testing.T) {
	objs := validConfig().objects()
	if len(objs) != 3 {
		t.Fatalf("objects = %d", len(objs))
	}
	if objs[0].kind != "Location" || objs[1].kind != "OCloudSite" || objs[2].kind != "ResourcePool" {
		t.Errorf("order = %s, %s, %s", objs[0].kind, objs[1].kind, objs[2].kind)
	}
	if objs[1].spec["globalLocationName"] != "example-location" {
		t.Errorf("site spec = %v", objs[1].spec)
	}
	if objs[1].spec["description"] != "example-site site" {
		t.Errorf("site description = %v", objs[1].spec["description"])
	}

	withSiteDesc := validConfig()
	withSiteDesc.Site.Description = "Example site"
	if got := withSiteDesc.objects()[1].spec["description"]; got != "Example site" {
		t.Errorf("site description = %v, want the configured value", got)
	}
	if objs[2].spec["oCloudSiteName"] != "example-site" {
		t.Errorf("pool spec = %v", objs[2].spec)
	}
	if objs[2].spec["description"] != "example-pool servers" {
		t.Errorf("pool description = %v", objs[2].spec["description"])
	}

	withPoolDesc := validConfig()
	withPoolDesc.Pool.Description = "Example pool"
	if got := withPoolDesc.objects()[2].spec["description"]; got != "Example pool" {
		t.Errorf("pool description = %v, want the configured value", got)
	}

	noDesc := validConfig()
	noDesc.Location.Description = ""
	if _, ok := noDesc.objects()[0].spec["description"]; ok {
		t.Error("empty description should be omitted")
	}
}

func TestApplyCreates(t *testing.T) {
	c := kubetest.Clients(nil)
	results, err := Apply(context.Background(), c.Dyn, validConfig(), "oran-o2ims", false)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	for _, r := range results {
		if r.Action != "created" {
			t.Errorf("%s action = %q", r.Kind, r.Action)
		}
	}

	got, err := c.Dyn.Resource(kube.GVRResourcePool).Namespace("oran-o2ims").Get(context.Background(), "example-pool", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("reading the pool: %v", err)
	}
	site, _, _ := unstructured.NestedString(got.Object, "spec", "oCloudSiteName")
	if site != "example-site" {
		t.Errorf("oCloudSiteName = %q", site)
	}
}

func TestApplyUpdatesAndUnchanged(t *testing.T) {
	existing := kubetest.Obj(hierarchyAPIVersion, "Location", "oran-o2ims", "example-location", map[string]any{
		"spec": map[string]any{"address": "old address"},
	})
	c := kubetest.Clients(nil, existing)

	results, err := Apply(context.Background(), c.Dyn, validConfig(), "oran-o2ims", false)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if results[0].Action != "updated" {
		t.Errorf("location action = %q, want updated", results[0].Action)
	}

	got, err := c.Dyn.Resource(kube.GVRLocation).Namespace("oran-o2ims").Get(context.Background(), "example-location", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	address, _, _ := unstructured.NestedString(got.Object, "spec", "address")
	if address != "1 Example Way" {
		t.Errorf("address = %q", address)
	}

	// A second apply changes nothing.
	results, err = Apply(context.Background(), c.Dyn, validConfig(), "oran-o2ims", false)
	if err != nil {
		t.Fatal(err)
	}
	if results[0].Action != "unchanged" {
		t.Errorf("second apply action = %q, want unchanged", results[0].Action)
	}
}

func TestApplyDryRun(t *testing.T) {
	c := kubetest.Clients(nil)
	results, err := Apply(context.Background(), c.Dyn, validConfig(), "oran-o2ims", true)
	if err != nil {
		t.Fatal(err)
	}
	if results[0].Action != "would create" {
		t.Errorf("action = %q", results[0].Action)
	}
	if _, err := c.Dyn.Resource(kube.GVRLocation).Namespace("oran-o2ims").Get(context.Background(), "example-location", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Error("dry run must not create objects")
	}
}

func TestList(t *testing.T) {
	c := kubetest.Clients(nil,
		kubetest.Obj(hierarchyAPIVersion, "ResourcePool", "oran-o2ims", "pool-b", map[string]any{
			"spec": map[string]any{"oCloudSiteName": "site-a"},
		}),
		kubetest.Obj(hierarchyAPIVersion, "Location", "oran-o2ims", "loc-a", map[string]any{
			"spec": map[string]any{"address": "1 Example Way"},
		}),
	)

	results, err := List(context.Background(), c.Dyn, "oran-o2ims")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("results = %+v", results)
	}
	if results[0].Kind != "Location" || results[0].Detail != "1 Example Way" {
		t.Errorf("results[0] = %+v", results[0])
	}
	if results[1].Kind != "ResourcePool" || results[1].Detail != "site=site-a" {
		t.Errorf("results[1] = %+v", results[1])
	}
}

func TestDelete(t *testing.T) {
	cfg := validConfig()
	c := kubetest.Clients(nil)
	if _, err := Apply(context.Background(), c.Dyn, cfg, "oran-o2ims", false); err != nil {
		t.Fatal(err)
	}
	results, err := Delete(context.Background(), c.Dyn, cfg, "oran-o2ims", false)
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	wantOrder := []string{"ResourcePool", "OCloudSite", "Location"}
	for i, want := range wantOrder {
		if results[i].Kind != want || results[i].Action != "deleted" {
			t.Errorf("results[%d] = %+v, want %s deleted", i, results[i], want)
		}
	}

	// Deleting again reports "not found" without failing.
	results, err = Delete(context.Background(), c.Dyn, cfg, "oran-o2ims", false)
	if err != nil {
		t.Fatalf("second Delete: %v", err)
	}
	for _, r := range results {
		if r.Action != "not found" {
			t.Errorf("%s action = %q", r.Kind, r.Action)
		}
	}
}

func TestDeleteDryRun(t *testing.T) {
	cfg := validConfig()
	c := kubetest.Clients(nil)
	if _, err := Apply(context.Background(), c.Dyn, cfg, "oran-o2ims", false); err != nil {
		t.Fatal(err)
	}
	results, err := Delete(context.Background(), c.Dyn, cfg, "oran-o2ims", true)
	if err != nil {
		t.Fatal(err)
	}
	if results[0].Action != "would delete" {
		t.Errorf("action = %q", results[0].Action)
	}
	if _, err := c.Dyn.Resource(kube.GVRLocation).Namespace("oran-o2ims").Get(context.Background(), "example-location", metav1.GetOptions{}); err != nil {
		t.Errorf("dry run must not delete: %v", err)
	}
}
