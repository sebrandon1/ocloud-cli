package ocloud

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/go-toolbox/yamlx"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

const hierarchyAPIVersion = "ocloud.openshift.io/v1alpha1"

// LabConfig is the single-input hierarchy description read from lab.yaml.
type LabConfig struct {
	// Namespace overrides the --namespace flag when set.
	Namespace string         `json:"namespace,omitempty" yaml:"namespace,omitempty"`
	Location  LocationConfig `json:"location" yaml:"location"`
	Site      SiteConfig     `json:"site" yaml:"site"`
	Pool      PoolConfig     `json:"pool" yaml:"pool"`
	// Servers are the bare-metal hosts managed by `ocloud server`.
	Servers []ServerConfig `json:"servers,omitempty" yaml:"servers,omitempty"`

	// dir is the directory the file was loaded from, for relative paths.
	dir string
}

// LocationConfig describes the Location CR.
type LocationConfig struct {
	Name        string `json:"name" yaml:"name"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	Address     string `json:"address" yaml:"address"`
}

// SiteConfig describes the OCloudSite CR. Description is required by the
// 5.0 CRD; when it is empty the site name plus " site" is used.
type SiteConfig struct {
	Name        string `json:"name" yaml:"name"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
}

// PoolConfig describes the ResourcePool CR.
type PoolConfig struct {
	Name        string `json:"name" yaml:"name"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
}

// Action reports what an apply or delete did to one object.
type Action string

// Actions reported in Result.
const (
	ActionCreated      Action = "created"
	ActionUpdated      Action = "updated"
	ActionUnchanged    Action = "unchanged"
	ActionDeleted      Action = "deleted"
	ActionNotFound     Action = "not found"
	ActionSkipped      Action = "skipped"
	ActionFailed       Action = "failed"
	ActionWouldCreate  Action = "would create"
	ActionWouldUpdate  Action = "would update"
	ActionWouldDelete  Action = "would delete"
	ActionWouldRelease Action = "would be released"
	ActionSyncOff      Action = "sync turned off"
	ActionSyncAlready  Action = "sync already off"
	ActionWouldSyncOff Action = "would turn off sync"
	ActionSyncRestored Action = "sync restored"
	ActionWouldSync    Action = "would restore sync"
	ActionPowerOff     Action = "powered off"
	ActionAlreadyOff   Action = "already off"
	ActionWouldPower   Action = "would power off"
	ActionProvisioned  Action = "provisioned"
	ActionReleased     Action = "released"
)

// Result is one object an operation created, changed or deleted.
type Result struct {
	Kind      string `json:"kind" yaml:"kind"`
	Name      string `json:"name" yaml:"name"`
	Namespace string `json:"namespace" yaml:"namespace"`
	Action    Action `json:"action,omitempty" yaml:"action,omitempty"`
	Detail    string `json:"detail,omitempty" yaml:"detail,omitempty"`
}

// LoadLab reads and validates a lab.yaml.
func LoadLab(path string) (*LabConfig, error) {
	var cfg LabConfig
	if err := yamlx.LoadFile(path, &cfg); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	cfg.dir = filepath.Dir(path)
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &cfg, nil
}

// resolvePath resolves a path from the config file relative to its directory.
func (c *LabConfig) resolvePath(path string) string {
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(c.dir, path)
}

// Validate checks the configuration names and references.
func (c *LabConfig) Validate() error {
	for _, field := range []struct {
		label string
		value string
	}{
		{"location.name", c.Location.Name},
		{"site.name", c.Site.Name},
		{"pool.name", c.Pool.Name},
	} {
		if field.value == "" {
			return fmt.Errorf("%s is required", field.label)
		}
		if errs := validation.IsDNS1123Subdomain(field.value); len(errs) > 0 {
			return fmt.Errorf("%s %q is not a valid name: %s", field.label, field.value, errs[0])
		}
	}
	if c.Location.Address == "" {
		return fmt.Errorf("location.address is required (only address is supported; coordinate and civicAddress are not yet)")
	}
	if c.Namespace != "" {
		if errs := validation.IsDNS1123Label(c.Namespace); len(errs) > 0 {
			return fmt.Errorf("namespace %q is not valid: %s", c.Namespace, errs[0])
		}
	}
	seen := map[string]bool{}
	for i, s := range c.Servers {
		if err := s.Validate(); err != nil {
			return fmt.Errorf("servers[%d]: %w", i, err)
		}
		if seen[s.Name] {
			return fmt.Errorf("servers[%d]: duplicate server name %q", i, s.Name)
		}
		seen[s.Name] = true
	}
	return nil
}

// NamespaceFor resolves the namespace: the file first, then the flag default.
func (c *LabConfig) NamespaceFor(fallback string) string {
	if c.Namespace != "" {
		return c.Namespace
	}
	return fallback
}

type hierarchyObject struct {
	kind string
	gvr  schema.GroupVersionResource
	name string
	spec map[string]any
}

func (c *LabConfig) objects() []hierarchyObject {
	locationSpec := map[string]any{"address": c.Location.Address}
	if c.Location.Description != "" {
		locationSpec["description"] = c.Location.Description
	}
	siteDesc := c.Site.Description
	if siteDesc == "" {
		siteDesc = c.Site.Name + " site"
	}
	siteSpec := map[string]any{"globalLocationName": c.Location.Name, "description": siteDesc}
	poolDesc := c.Pool.Description
	if poolDesc == "" {
		poolDesc = c.Pool.Name + " servers"
	}
	poolSpec := map[string]any{"oCloudSiteName": c.Site.Name, "description": poolDesc}
	return []hierarchyObject{
		{kind: "Location", gvr: kube.GVRLocation, name: c.Location.Name, spec: locationSpec},
		{kind: "OCloudSite", gvr: kube.GVROCloudSite, name: c.Site.Name, spec: siteSpec},
		{kind: "ResourcePool", gvr: kube.GVRResourcePool, name: c.Pool.Name, spec: poolSpec},
	}
}

// Apply creates or updates the hierarchy in order. When dryRun is set it
// reports what it would do without changing the cluster.
func Apply(ctx context.Context, dyn dynamic.Interface, cfg *LabConfig, namespace string, dryRun bool) ([]Result, error) {
	ns := cfg.NamespaceFor(namespace)
	var results []Result
	for _, obj := range cfg.objects() {
		res, err := applyOne(ctx, dyn, obj, ns, dryRun)
		results = append(results, res)
		if err != nil {
			return results, err
		}
	}
	return results, nil
}

func applyOne(ctx context.Context, dyn dynamic.Interface, obj hierarchyObject, namespace string, dryRun bool) (Result, error) {
	res := Result{Kind: obj.kind, Name: obj.name, Namespace: namespace}
	client := dyn.Resource(obj.gvr).Namespace(namespace)

	existing, err := client.Get(ctx, obj.name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		if dryRun {
			res.Action = "would create"
			return res, nil
		}
		created, err := client.Create(ctx, desiredObject(obj, namespace), metav1.CreateOptions{})
		if err != nil {
			return res, fmt.Errorf("creating %s %s: %w", obj.kind, obj.name, err)
		}
		res.Action = "created"
		res.Detail = created.GetName()
		return res, nil
	case err != nil:
		return res, fmt.Errorf("reading %s %s: %w", obj.kind, obj.name, err)
	}

	current, _, _ := unstructured.NestedMap(existing.Object, "spec")
	if reflect.DeepEqual(current, obj.spec) {
		res.Action = "unchanged"
		return res, nil
	}
	if dryRun {
		res.Action = "would update"
		return res, nil
	}
	unstructured.SetNestedMap(existing.Object, obj.spec, "spec") //nolint:errcheck // a map of strings cannot fail
	if _, err := client.Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
		return res, fmt.Errorf("updating %s %s: %w", obj.kind, obj.name, err)
	}
	res.Action = "updated"
	return res, nil
}

func desiredObject(obj hierarchyObject, namespace string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": hierarchyAPIVersion,
		"kind":       obj.kind,
		"metadata":   map[string]any{"name": obj.name, "namespace": namespace},
		"spec":       obj.spec,
	}}
	return u
}

// List returns the hierarchy objects present in the namespace.
func List(ctx context.Context, dyn dynamic.Interface, namespace string) ([]Result, error) {
	var results []Result
	for _, kind := range []struct {
		kind string
		gvr  schema.GroupVersionResource
		// detail extracts a human summary from the object.
		detail func(*unstructured.Unstructured) string
	}{
		{"Location", kube.GVRLocation, func(u *unstructured.Unstructured) string {
			v, _, _ := unstructured.NestedString(u.Object, "spec", "address")
			return v
		}},
		{"OCloudSite", kube.GVROCloudSite, func(u *unstructured.Unstructured) string {
			v, _, _ := unstructured.NestedString(u.Object, "spec", "globalLocationName")
			return "location=" + v
		}},
		{"ResourcePool", kube.GVRResourcePool, func(u *unstructured.Unstructured) string {
			v, _, _ := unstructured.NestedString(u.Object, "spec", "oCloudSiteName")
			return "site=" + v
		}},
	} {
		list, err := dyn.Resource(kind.gvr).Namespace(namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return results, fmt.Errorf("listing %s: %w", kind.kind, err)
		}
		rows := make([]Result, 0, len(list.Items))
		for i := range list.Items {
			item := &list.Items[i]
			rows = append(rows, Result{
				Kind: kind.kind, Name: item.GetName(), Namespace: item.GetNamespace(), Detail: kind.detail(item),
			})
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
		results = append(results, rows...)
	}
	return results, nil
}

// Delete removes the hierarchy in reverse order (pool, site, location).
// Objects that are already gone are reported and skipped.
func Delete(ctx context.Context, dyn dynamic.Interface, cfg *LabConfig, namespace string, dryRun bool) ([]Result, error) {
	ns := cfg.NamespaceFor(namespace)
	objects := cfg.objects()
	var results []Result
	for i := len(objects) - 1; i >= 0; i-- {
		obj := objects[i]
		res := Result{Kind: obj.kind, Name: obj.name, Namespace: ns}
		client := dyn.Resource(obj.gvr).Namespace(ns)

		if _, err := client.Get(ctx, obj.name, metav1.GetOptions{}); err != nil {
			if apierrors.IsNotFound(err) {
				res.Action = "not found"
				results = append(results, res)
				continue
			}
			results = append(results, res)
			return results, fmt.Errorf("reading %s %s: %w", obj.kind, obj.name, err)
		}
		if dryRun {
			res.Action = "would delete"
			results = append(results, res)
			continue
		}
		if err := client.Delete(ctx, obj.name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			results = append(results, res)
			return results, fmt.Errorf("deleting %s %s: %w", obj.kind, obj.name, err)
		}
		res.Action = "deleted"
		results = append(results, res)
	}
	return results, nil
}
