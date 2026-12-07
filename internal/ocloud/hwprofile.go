package ocloud

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/go-toolbox/yamlx"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

// hardwareProfileKind is the CRD's kind.
const hardwareProfileKind = "HardwareProfile"

// HardwareProfileInfo is the readable view of a HardwareProfile.
type HardwareProfileInfo struct {
	Name           string            `json:"name" yaml:"name"`
	Namespace      string            `json:"namespace" yaml:"namespace"`
	BIOSAttributes map[string]string `json:"biosAttributes,omitempty" yaml:"biosAttributes,omitempty"`
	BIOSFirmware   string            `json:"biosFirmwareVersion,omitempty" yaml:"biosFirmwareVersion,omitempty"`
	BMCFirmware    string            `json:"bmcFirmwareVersion,omitempty" yaml:"bmcFirmwareVersion,omitempty"`
	NICFirmware    []string          `json:"nicFirmware,omitempty" yaml:"nicFirmware,omitempty"`
	FirmwareImages []string          `json:"firmwareImages,omitempty" yaml:"firmwareImages,omitempty"`
	UsedBy         []string          `json:"usedBy,omitempty" yaml:"usedBy,omitempty"`
	Spec           any               `json:"spec,omitempty" yaml:"spec,omitempty"`
}

// ListHardwareProfiles lists HardwareProfiles in a namespace, or everywhere.
func ListHardwareProfiles(ctx context.Context, dyn dynamic.Interface, namespace string) ([]HardwareProfileInfo, error) {
	list, err := dyn.Resource(kube.GVRHardwareProfile).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing HardwareProfiles: %w", err)
	}
	out := make([]HardwareProfileInfo, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, hardwareProfileInfo(&list.Items[i]))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// GetHardwareProfile reads one HardwareProfile, in any namespace.
func GetHardwareProfile(ctx context.Context, dyn dynamic.Interface, name string) (*unstructured.Unstructured, error) {
	list, err := dyn.Resource(kube.GVRHardwareProfile).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing HardwareProfiles: %w", err)
	}
	for i := range list.Items {
		if list.Items[i].GetName() == name {
			return &list.Items[i], nil
		}
	}
	return nil, fmt.Errorf("no HardwareProfile %s on the hub", name)
}

// ReportHardwareProfile is the readable view of a profile.
func ReportHardwareProfile(u *unstructured.Unstructured) HardwareProfileInfo {
	return hardwareProfileInfo(u)
}

func hardwareProfileInfo(u *unstructured.Unstructured) HardwareProfileInfo {
	info := HardwareProfileInfo{
		Name:      u.GetName(),
		Namespace: u.GetNamespace(),
		Spec:      u.Object["spec"],
	}
	if attrs, _, _ := unstructured.NestedStringMap(u.Object, "spec", "bios", "attributes"); len(attrs) > 0 {
		info.BIOSAttributes = attrs
	}
	info.BIOSFirmware = str(u, "spec", "biosFirmware", "version")
	info.BMCFirmware = str(u, "spec", "bmcFirmware", "version")
	if nics, _, _ := unstructured.NestedSlice(u.Object, "spec", "nicFirmware"); len(nics) > 0 {
		for _, n := range nics {
			m, ok := n.(map[string]any)
			if !ok {
				continue
			}
			version, _ := m["version"].(string)
			info.NICFirmware = append(info.NICFirmware, version)
		}
	}
	if images, _, _ := unstructured.NestedStringSlice(u.Object, "spec", "firmwareImages"); len(images) > 0 {
		info.FirmwareImages = images
	}
	return info
}

// HardwareProfileUsage lists the ClusterTemplates and AllocatedNodes that
// reference a profile.
func HardwareProfileUsage(ctx context.Context, c *kube.Clients, name string) ([]string, error) {
	var users []string
	templates, err := c.Dyn.Resource(kube.GVRClusterTemplate).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing ClusterTemplates: %w", err)
	}
	for i := range templates.Items {
		ct := &templates.Items[i]
		cmName := str(ct, "spec", "templateDefaults", "clusterInstanceDefaults")
		if cmName == "" {
			continue
		}
		cm, err := c.Kube.CoreV1().ConfigMaps(ct.GetNamespace()).Get(ctx, cmName, metav1.GetOptions{})
		if err != nil {
			continue
		}
		defaults := map[string]any{}
		if err := yamlx.Unmarshal([]byte(cm.Data[clusterInstanceDefaultsKey]), &defaults); err != nil {
			continue
		}
		if referencesProfile(defaults, name) {
			users = append(users, "ClusterTemplate "+ct.GetName())
		}
	}
	nodes, err := c.Dyn.Resource(kube.GVRAllocatedNode).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing AllocatedNodes: %w", err)
	}
	for i := range nodes.Items {
		if str(&nodes.Items[i], "status", "hwProfile") == name || str(&nodes.Items[i], "spec", "hwProfile") == name {
			users = append(users, "AllocatedNode "+nodes.Items[i].GetName())
		}
	}
	sort.Strings(users)
	return users, nil
}

// referencesProfile walks defaults for any "hwProfile" that names profile.
func referencesProfile(v any, profile string) bool {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if k == "hwProfile" {
				if s, ok := child.(string); ok && s == profile {
					return true
				}
			}
			if referencesProfile(child, profile) {
				return true
			}
		}
	case []any:
		for _, child := range t {
			if referencesProfile(child, profile) {
				return true
			}
		}
	}
	return false
}

// ValidateHardwareProfile checks a profile before it is applied: the BIOS
// attributes exist, firmware URLs are absolute, and no firmware component is
// listed twice.
func ValidateHardwareProfile(u *unstructured.Unstructured) []Check {
	var checks []Check
	if _, found, _ := unstructured.NestedMap(u.Object, "spec", "bios"); !found {
		checks = append(checks, fail("bios", "spec.bios is required, with the BIOS attributes to set"))
	} else {
		checks = append(checks, ok("bios", "attributes present"))
	}

	var urls []urlRef
	for _, field := range []string{"biosFirmware", "bmcFirmware"} {
		if u := str(u, "spec", field, "url"); u != "" {
			urls = append(urls, urlRef{field + ".url", u})
		}
	}
	if nics, _, _ := unstructured.NestedSlice(u.Object, "spec", "nicFirmware"); len(nics) > 0 {
		for i, n := range nics {
			m, ok := n.(map[string]any)
			if !ok {
				continue
			}
			if s, _ := m["url"].(string); s != "" {
				urls = append(urls, urlRef{fmt.Sprintf("nicFirmware[%d].url", i), s})
			}
		}
	}
	bad := false
	for _, u := range urls {
		if !validURL(u.value) {
			bad = true
			checks = append(checks, fail("firmware urls", u.field+" is not an absolute http(s) URL: "+u.value))
		}
	}
	if !bad {
		checks = append(checks, ok("firmware urls", fmt.Sprintf("%d firmware URL(s) absolute", len(urls))))
	}

	dupes := duplicateComponents(u)
	if len(dupes) > 0 {
		checks = append(checks, fail("firmware components", "listed more than once: "+strings.Join(dupes, ", ")))
	} else {
		checks = append(checks, ok("firmware components", "no duplicates"))
	}
	if inline := inlineFirmwareFields(u); len(inline) > 0 {
		if images, _, _ := unstructured.NestedStringSlice(u.Object, "spec", "firmwareImages"); len(images) > 0 {
			checks = append(checks, fail("firmware source", "spec.firmwareImages cannot be combined with "+strings.Join(inline, ", ")))
		}
	}
	return checks
}

type urlRef struct{ field, value string }

func validURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// duplicateComponents returns component keys listed more than once: a
// repeated catalog image name, or two NIC entries for the same version.
func duplicateComponents(u *unstructured.Unstructured) []string {
	counts := map[string]int{}
	add := func(key string) {
		if key != "" {
			counts[key]++
		}
	}
	images, _, _ := unstructured.NestedStringSlice(u.Object, "spec", "firmwareImages")
	for _, name := range images {
		add("firmwareImages:" + name)
	}
	if nics, _, _ := unstructured.NestedSlice(u.Object, "spec", "nicFirmware"); len(nics) > 0 {
		for _, n := range nics {
			if m, ok := n.(map[string]any); ok {
				version, _ := m["version"].(string)
				url, _ := m["url"].(string)
				add("nicFirmware:" + version + url)
			}
		}
	}
	var dupes []string
	for k, n := range counts {
		if n > 1 {
			dupes = append(dupes, strings.Replace(k, ":", " ", 1))
		}
	}
	sort.Strings(dupes)
	return dupes
}

func inlineFirmwareFields(u *unstructured.Unstructured) []string {
	var out []string
	for _, k := range []string{"biosFirmware", "bmcFirmware", "nicFirmware"} {
		if _, set, _ := unstructured.NestedFieldNoCopy(u.Object, "spec", k); set {
			out = append(out, "spec."+k)
		}
	}
	return out
}

// ApplyHardwareProfile creates or updates a profile. Profiles are not
// immutable, unlike validated template defaults; a changed profile on a
// running cluster is a day-2 operation on the ProvisioningRequest.
func ApplyHardwareProfile(ctx context.Context, dyn dynamic.Interface, obj *unstructured.Unstructured, dryRun bool) (Result, error) {
	return Upsert(ctx, dyn, kube.GVRHardwareProfile, obj, UpsertOptions{DryRun: dryRun})
}

// DeleteHardwareProfile deletes a profile unless something still uses it.
func DeleteHardwareProfile(ctx context.Context, c *kube.Clients, name string, dryRun bool) ([]Result, error) {
	profile, err := GetHardwareProfile(ctx, c.Dyn, name)
	if err != nil {
		return nil, err
	}
	res := Result{Kind: hardwareProfileKind, Name: name, Namespace: profile.GetNamespace()}
	users, err := HardwareProfileUsage(ctx, c, name)
	if err != nil {
		return nil, err
	}
	if len(users) > 0 {
		return nil, fmt.Errorf("HardwareProfile %s is still used by %s", name, strings.Join(users, ", "))
	}
	if dryRun {
		res.Action = "would delete"
		return []Result{res}, nil
	}
	if err := c.Dyn.Resource(kube.GVRHardwareProfile).Namespace(profile.GetNamespace()).Delete(ctx, name, metav1.DeleteOptions{}); err != nil &&
		!apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("deleting HardwareProfile %s: %w", name, err)
	}
	res.Action = "deleted"
	return []Result{res}, nil
}

// LoadHardwareProfile reads a profile YAML file.
func LoadHardwareProfile(path string) (*unstructured.Unstructured, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	j, err := utilyaml.ToJSON(raw)
	if err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	u := &unstructured.Unstructured{}
	if err := u.UnmarshalJSON(j); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	if u.GetKind() != hardwareProfileKind {
		return nil, fmt.Errorf("%s is a %s, not a HardwareProfile", path, u.GetKind())
	}
	if u.GetNamespace() == "" {
		return nil, fmt.Errorf("%s has no metadata.namespace", path)
	}
	return u, nil
}

// FirmwareCatalogInfo is the readable view of a FirmwareCatalog.
type FirmwareCatalogInfo struct {
	Name       string            `json:"name" yaml:"name"`
	Namespace  string            `json:"namespace" yaml:"namespace"`
	Images     []FirmwareImage   `json:"images,omitempty" yaml:"images,omitempty"`
	Status     map[string]string `json:"imageStatus,omitempty" yaml:"imageStatus,omitempty"`
	Spec       any               `json:"spec,omitempty" yaml:"spec,omitempty"`
	Conditions []Condition       `json:"conditions,omitempty" yaml:"conditions,omitempty"`
}

// FirmwareImage is one catalog entry.
type FirmwareImage struct {
	Name      string `json:"name" yaml:"name"`
	Component string `json:"component,omitempty" yaml:"component,omitempty"`
	Version   string `json:"version,omitempty" yaml:"version,omitempty"`
}

// ListFirmwareCatalogs lists FirmwareCatalogs; the CRD exists only on 5.x.
func ListFirmwareCatalogs(ctx context.Context, dyn dynamic.Interface) ([]FirmwareCatalogInfo, error) {
	list, err := dyn.Resource(kube.GVRFirmwareCatalog).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing FirmwareCatalogs: %w", err)
	}
	out := make([]FirmwareCatalogInfo, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, firmwareCatalogInfo(&list.Items[i]))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// GetFirmwareCatalog reads one catalog by name. The CRD is namespaced: each
// namespace holds the catalog its HardwareProfiles reference.
func GetFirmwareCatalog(ctx context.Context, dyn dynamic.Interface, namespace, name string) (*FirmwareCatalogInfo, error) {
	u, err := dyn.Resource(kube.GVRFirmwareCatalog).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, firmwareCatalogMissing(ctx, dyn, namespace, name)
	}
	if err != nil {
		return nil, fmt.Errorf("reading FirmwareCatalog %s in namespace %s: %w", name, namespace, err)
	}
	info := firmwareCatalogInfo(u)
	return &info, nil
}

// firmwareCatalogMissing explains a 404: the catalog of that name may exist in
// another namespace, which a namespaced Get reports as missing.
func firmwareCatalogMissing(ctx context.Context, dyn dynamic.Interface, namespace, name string) error {
	var elsewhere []string
	if list, err := dyn.Resource(kube.GVRFirmwareCatalog).List(ctx, metav1.ListOptions{}); err == nil {
		for i := range list.Items {
			if item := &list.Items[i]; item.GetName() == name && item.GetNamespace() != namespace {
				elsewhere = append(elsewhere, item.GetNamespace())
			}
		}
	}
	if len(elsewhere) == 0 {
		return fmt.Errorf("no FirmwareCatalog %s in namespace %s", name, namespace)
	}
	sort.Strings(elsewhere)
	return fmt.Errorf("no FirmwareCatalog %s in namespace %s; found in %s", name, namespace, strings.Join(elsewhere, ", "))
}

func firmwareCatalogInfo(u *unstructured.Unstructured) FirmwareCatalogInfo {
	info := FirmwareCatalogInfo{Name: u.GetName(), Namespace: u.GetNamespace(), Spec: u.Object["spec"], Conditions: conditionsOf(u)}
	if images, _, _ := unstructured.NestedSlice(u.Object, "spec", "images"); len(images) > 0 {
		for _, i := range images {
			m, ok := i.(map[string]any)
			if !ok {
				continue
			}
			img := FirmwareImage{}
			img.Name, _ = m["name"].(string)
			img.Component, _ = m["component"].(string)
			img.Version, _ = m["version"].(string)
			info.Images = append(info.Images, img)
		}
	}
	if statuses, _, _ := unstructured.NestedSlice(u.Object, "status", "imageStatuses"); len(statuses) > 0 {
		info.Status = map[string]string{}
		for _, s := range statuses {
			m, ok := s.(map[string]any)
			if !ok {
				continue
			}
			name, _ := m["name"].(string)
			valid, _ := m["valid"].(bool)
			info.Status[name] = fmt.Sprintf("valid=%v", valid)
		}
	}
	return info
}
