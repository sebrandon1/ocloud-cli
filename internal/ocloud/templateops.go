package ocloud

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/sebrandon1/go-toolbox/yamlx"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
	"github.com/sebrandon1/ocloud-cli/internal/registry"
)

// Keys and annotations O-Cloud Manager reads from a ClusterTemplate.
const (
	clusterInstanceDefaultsKey = "clusterinstance-defaults"
	skipImageSetAnnotation     = "clcm.openshift.io/skip-clusterimageset-validation"
	releaseTagLabel            = "releaseTag"
	reasonFailed               = "Failed"
)

// TemplateInfo is a row of `template list`.
type TemplateInfo struct {
	Namespace    string `json:"namespace" yaml:"namespace"`
	Name         string `json:"name" yaml:"name"`
	TemplateName string `json:"templateName" yaml:"templateName"`
	Version      string `json:"version" yaml:"version"`
	Release      string `json:"release" yaml:"release"`
	Validated    string `json:"validated" yaml:"validated"`
	Reason       string `json:"reason,omitempty" yaml:"reason,omitempty"`
	Message      string `json:"message,omitempty" yaml:"message,omitempty"`
}

// ParseRef splits "namespace/name".
func ParseRef(ref string) (string, string, error) {
	ns, name, ok := strings.Cut(ref, "/")
	if !ok || ns == "" || name == "" || strings.Contains(name, "/") {
		return "", "", fmt.Errorf("expected namespace/name, got %q", ref)
	}
	return ns, name, nil
}

// ListTemplates lists ClusterTemplates, in one namespace or all.
func ListTemplates(ctx context.Context, dyn dynamic.Interface, namespace string) ([]TemplateInfo, error) {
	list, err := dyn.Resource(kube.GVRClusterTemplate).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing ClusterTemplates: %w", err)
	}
	out := make([]TemplateInfo, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, templateInfo(&list.Items[i]))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// GetTemplate reads one ClusterTemplate.
func GetTemplate(ctx context.Context, dyn dynamic.Interface, namespace, name string) (*unstructured.Unstructured, error) {
	u, err := dyn.Resource(kube.GVRClusterTemplate).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("reading ClusterTemplate %s/%s: %w", namespace, name, err)
	}
	return u, nil
}

func templateInfo(u *unstructured.Unstructured) TemplateInfo {
	info := TemplateInfo{Namespace: u.GetNamespace(), Name: u.GetName(), Validated: string(metav1.ConditionUnknown)}
	info.TemplateName, _, _ = unstructured.NestedString(u.Object, "spec", "name")
	info.Version, _, _ = unstructured.NestedString(u.Object, "spec", "version")
	info.Release, _, _ = unstructured.NestedString(u.Object, "spec", "release")
	if c := findCondition(u, conditionClusterTemplateValidated); c != nil {
		info.Validated, _ = c["status"].(string)
		info.Reason, _ = c["reason"].(string)
		info.Message, _ = c["message"].(string)
	}
	return info
}

// findCondition returns the status condition of the given type, or nil.
func findCondition(u *unstructured.Unstructured, condType string) map[string]any {
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, raw := range conds {
		if c, ok := raw.(map[string]any); ok && c["type"] == condType {
			return c
		}
	}
	return nil
}

// ImageChecker reports whether an image exists, given the pull secret
// (dockerconfigjson) that will be used to pull it.
type ImageChecker func(ctx context.Context, image string, pullSecret []byte) error

// RegistryImageChecker checks images with internal/registry.
func RegistryImageChecker(ctx context.Context, image string, pullSecret []byte) error {
	creds, err := registry.ParseDockerConfig(pullSecret)
	if err != nil {
		return err
	}
	_, err = registry.New(creds).Head(ctx, image)
	return err
}

// PrecheckTemplate runs the checks that O-Cloud Manager's validation and
// provisioning depend on, so failures show up before a ProvisioningRequest
// does. images may be nil to skip the release image check.
func PrecheckTemplate(ctx context.Context, c *kube.Clients, ct *unstructured.Unstructured, p version.Profile, images ImageChecker) []Check {
	ns := ct.GetNamespace()
	var checks []Check

	defaults, check := readDefaults(ctx, c, ct)
	checks = append(checks, check)
	if defaults != nil {
		checks = append(checks, checkClusterVersionLabel(defaults, p))
		cisCheck, releaseImage := checkImageSet(ctx, c.Dyn, ct, defaults)
		checks = append(checks, cisCheck)
		if images != nil && releaseImage != "" {
			checks = append(checks, checkReleaseImage(ctx, c, ns, defaults, releaseImage, images))
		}
	}

	policyCM, _, _ := unstructured.NestedString(ct.Object, "spec", "templateDefaults", "policyTemplateDefaults")
	checks = append(checks, checkConfigMapExists(ctx, c, ns, policyCM, "policy template defaults"))

	policyNS := p.PolicyNamespacePrefix + ns
	if _, err := c.Kube.CoreV1().Namespaces().Get(ctx, policyNS, metav1.GetOptions{}); err != nil {
		checks = append(checks, fail("policy namespace",
			fmt.Sprintf("namespace %s is missing; O-Cloud Manager writes each cluster's policy ConfigMap there even without policies", policyNS)))
	} else {
		checks = append(checks, ok("policy namespace", policyNS))
	}
	return checks
}

func readDefaults(ctx context.Context, c *kube.Clients, ct *unstructured.Unstructured) (map[string]any, Check) {
	const name = "cluster instance defaults"
	cmName, _, _ := unstructured.NestedString(ct.Object, "spec", "templateDefaults", "clusterInstanceDefaults")
	if cmName == "" {
		return nil, fail(name, "spec.templateDefaults.clusterInstanceDefaults is not set")
	}
	cm, err := c.Kube.CoreV1().ConfigMaps(ct.GetNamespace()).Get(ctx, cmName, metav1.GetOptions{})
	if err != nil {
		return nil, fail(name, fmt.Sprintf("ConfigMap %s: %v", cmName, err))
	}
	defaults := map[string]any{}
	if err := yamlx.Unmarshal([]byte(cm.Data[clusterInstanceDefaultsKey]), &defaults); err != nil || len(defaults) == 0 {
		return nil, fail(name, fmt.Sprintf("ConfigMap %s has no valid %s key", cmName, clusterInstanceDefaultsKey))
	}
	return defaults, ok(name, cmName)
}

func checkClusterVersionLabel(defaults map[string]any, p version.Profile) Check {
	const name = "cluster-version label"
	labels, _, _ := unstructured.NestedStringMap(defaults, "extraLabels", "ManagedCluster")
	if v := labels[p.ClusterVersionLabel]; v != "" {
		return ok(name, p.ClusterVersionLabel+"="+v)
	}
	return fail(name, "extraLabels.ManagedCluster."+p.ClusterVersionLabel+" is not set; provisioning fails with "+
		`"No cluster labels configured by the ClusterInstance"`)
}

// checkImageSet mirrors the operator's check that the ClusterImageSet
// version equals spec.release. It returns the release image for the
// pullability check.
func checkImageSet(ctx context.Context, dyn dynamic.Interface, ct *unstructured.Unstructured, defaults map[string]any) (Check, string) {
	const name = "image set version"
	cisName, _, _ := unstructured.NestedString(defaults, "clusterImageSetNameRef")
	if cisName == "" {
		return fail(name, "clusterImageSetNameRef is not set in the cluster instance defaults"), ""
	}
	cis, err := dyn.Resource(kube.GVRClusterImageSet).Get(ctx, cisName, metav1.GetOptions{})
	if err != nil {
		return fail(name, fmt.Sprintf("ClusterImageSet %s: %v", cisName, err)), ""
	}
	releaseImage, _, _ := unstructured.NestedString(cis.Object, "spec", "releaseImage")
	if strings.EqualFold(ct.GetAnnotations()[skipImageSetAnnotation], "true") {
		return warn(name, "skipped by the "+skipImageSetAnnotation+" annotation"), releaseImage
	}
	release, _, _ := unstructured.NestedString(ct.Object, "spec", "release")
	got := ImageSetVersion(cis)
	switch {
	case got == "":
		return fail(name, fmt.Sprintf("ClusterImageSet %s has no releaseTag label and its image %s has no version tag", cisName, releaseImage)), releaseImage
	case strings.TrimPrefix(got, "v") != strings.TrimPrefix(release, "v"):
		return fail(name, fmt.Sprintf("ClusterImageSet %s is %s but spec.release is %q; they must match exactly", cisName, got, release)), releaseImage
	}
	return ok(name, fmt.Sprintf("%s is %s", cisName, got)), releaseImage
}

var versionRe = regexp.MustCompile(`(\d+\.\d+\.\d+(?:-(?:rc|alpha|beta)[0-9.]*)*)`)

// ImageSetVersion extracts the OpenShift version of a ClusterImageSet the
// way O-Cloud Manager does: the releaseTag label (ACM 2.17+, used with
// digest references) first, then the release image tag.
func ImageSetVersion(cis *unstructured.Unstructured) string {
	if m := versionRe.FindStringSubmatch(cis.GetLabels()[releaseTagLabel]); m != nil {
		return m[1]
	}
	image, _, _ := unstructured.NestedString(cis.Object, "spec", "releaseImage")
	if i := strings.LastIndex(image, ":"); i >= 0 {
		if m := versionRe.FindStringSubmatch(image[i+1:]); m != nil {
			return m[1]
		}
	}
	return ""
}

func checkReleaseImage(ctx context.Context, c *kube.Clients, ns string, defaults map[string]any, image string, images ImageChecker) Check {
	const name = "release image"
	secretName, _, _ := unstructured.NestedString(defaults, "pullSecretRef", "name")
	if secretName == "" {
		secretName = "pull-secret"
	}
	secret, err := c.Kube.CoreV1().Secrets(ns).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		return fail(name, fmt.Sprintf("pull secret %s/%s: %v", ns, secretName, err))
	}
	err = images(ctx, image, secret.Data[corev1.DockerConfigJsonKey])
	switch {
	case err == nil:
		return ok(name, image)
	case errors.Is(err, registry.ErrNotFound):
		return fail(name, image+" no longer exists (pruned?); choose an image set that is still published, such as img4.Y.Z-x86-64-appsub")
	}
	// The registry may simply be unreachable from here; the hub may still
	// be able to pull.
	return warn(name, "could not check: "+err.Error())
}

func checkConfigMapExists(ctx context.Context, c *kube.Clients, ns, name, what string) Check {
	if name == "" {
		return fail(what, "not referenced by the ClusterTemplate")
	}
	if _, err := c.Kube.CoreV1().ConfigMaps(ns).Get(ctx, name, metav1.GetOptions{}); err != nil {
		return fail(what, fmt.Sprintf("ConfigMap %s: %v", name, err))
	}
	return ok(what, name)
}

// validatePoll is the polling interval of WaitValidated; tests shorten it.
var validatePoll = 5 * time.Second

// WaitValidated waits for O-Cloud Manager to validate a ClusterTemplate. It
// returns an error if validation fails or the timeout expires.
func WaitValidated(ctx context.Context, dyn dynamic.Interface, namespace, name string, timeout time.Duration) (TemplateInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		ct, err := GetTemplate(ctx, dyn, namespace, name)
		if err != nil {
			return TemplateInfo{}, err
		}
		info := templateInfo(ct)
		switch {
		case info.Validated == string(metav1.ConditionTrue):
			return info, nil
		case info.Validated == string(metav1.ConditionFalse) && info.Reason == reasonFailed:
			return info, fmt.Errorf("validation failed: %s", info.Message)
		}
		select {
		case <-ctx.Done():
			return info, fmt.Errorf("timed out waiting for %s/%s to be validated (last: %s %s)", namespace, name, info.Validated, info.Reason)
		case <-time.After(validatePoll):
		}
	}
}

// BumpOptions configures BumpTemplate.
type BumpOptions struct {
	Version        string
	Release        string
	ImageSet       string
	ClusterVersion string
	// TargetNamespace receives the copy; the source's namespace when empty.
	// A copy to another namespace also takes the ConfigMaps the
	// clusterInstance defaults name in extraManifestsRefs.
	TargetNamespace string
	DryRun          bool
}

// BumpTemplate copies a ClusterTemplate and its defaults ConfigMaps to a new
// version. Validated ConfigMaps are immutable, so changing defaults or the
// OCP release always goes through a new version.
func BumpTemplate(ctx context.Context, c *kube.Clients, namespace, name string, opts BumpOptions, p version.Profile) ([]Result, error) {
	if errs := validation.IsDNS1123Label(opts.Version); len(errs) > 0 {
		return nil, fmt.Errorf("version %q is not valid: %s", opts.Version, errs[0])
	}
	ct, err := GetTemplate(ctx, c.Dyn, namespace, name)
	if err != nil {
		return nil, err
	}
	oldVersion, _, _ := unstructured.NestedString(ct.Object, "spec", "version")
	if oldVersion == opts.Version {
		return nil, fmt.Errorf("%s/%s is already version %s", namespace, name, opts.Version)
	}
	rename := func(cm string) string {
		if oldVersion != "" && strings.Contains(cm, oldVersion) {
			return strings.Replace(cm, oldVersion, opts.Version, 1)
		}
		return cm + "-" + opts.Version
	}

	target := opts.TargetNamespace
	if target == "" {
		target = namespace
	}
	spec, _, _ := unstructured.NestedMap(ct.Object, "spec")
	var objs []*unstructured.Unstructured
	for _, key := range []string{"clusterInstanceDefaults", "policyTemplateDefaults"} {
		old, _, _ := unstructured.NestedString(spec, "templateDefaults", key)
		if old == "" {
			continue
		}
		cm, err := c.Kube.CoreV1().ConfigMaps(namespace).Get(ctx, old, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("reading ConfigMap %s/%s: %w", namespace, old, err)
		}
		data := cm.Data
		if key == "clusterInstanceDefaults" {
			if data, err = bumpDefaults(cm.Data, opts, p); err != nil {
				return nil, fmt.Errorf("ConfigMap %s/%s: %w", namespace, old, err)
			}
		}
		u := configMapObject(target, rename(old), data)
		objs = append(objs, u)
		_ = unstructured.SetNestedField(spec, u.GetName(), "templateDefaults", key)
		if key == "clusterInstanceDefaults" && target != namespace {
			extra, err := extraManifestConfigMaps(ctx, c, namespace, target, cm.Data)
			if err != nil {
				return nil, err
			}
			objs = append(objs, extra...)
		}
	}

	spec["version"] = opts.Version
	// O-Cloud Manager allocates templateId per template; a copy that kept the
	// original's would give two templates one O2 artifact ID.
	delete(spec, "templateId")
	if opts.Release != "" {
		spec["release"] = opts.Release
	}
	templateName, _, _ := unstructured.NestedString(spec, "name")
	next := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": ct.GetAPIVersion(),
		"kind":       ct.GetKind(),
		"metadata":   map[string]any{"name": templateName + "." + opts.Version, "namespace": target},
		"spec":       spec,
	}}
	if anns := ct.GetAnnotations(); anns[skipImageSetAnnotation] != "" {
		next.SetAnnotations(map[string]string{skipImageSetAnnotation: anns[skipImageSetAnnotation]})
	}
	return ApplyTemplateObjects(ctx, c, append(objs, next), opts.DryRun)
}

// extraManifestConfigMaps copies the ConfigMaps that the clusterInstance
// defaults name in extraManifestsRefs from namespace to target, keeping their
// names, since the references are by name in the template's namespace.
func extraManifestConfigMaps(ctx context.Context, c *kube.Clients, namespace, target string, data map[string]string) ([]*unstructured.Unstructured, error) {
	var defaults struct {
		ExtraManifestsRefs []struct {
			Name string `yaml:"name"`
		} `yaml:"extraManifestsRefs"`
	}
	if err := yamlx.Unmarshal([]byte(data[clusterInstanceDefaultsKey]), &defaults); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", clusterInstanceDefaultsKey, err)
	}
	var objs []*unstructured.Unstructured
	for _, ref := range defaults.ExtraManifestsRefs {
		cm, err := c.Kube.CoreV1().ConfigMaps(namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("reading extra manifests ConfigMap %s/%s: %w", namespace, ref.Name, err)
		}
		objs = append(objs, configMapObject(target, ref.Name, cm.Data))
	}
	return objs, nil
}

// bumpDefaults returns the ConfigMap data with the image set and
// cluster-version label replaced when requested.
func bumpDefaults(data map[string]string, opts BumpOptions, p version.Profile) (map[string]string, error) {
	if opts.ImageSet == "" && opts.ClusterVersion == "" {
		return data, nil
	}
	defaults := map[string]any{}
	if err := yamlx.Unmarshal([]byte(data[clusterInstanceDefaultsKey]), &defaults); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", clusterInstanceDefaultsKey, err)
	}
	if opts.ImageSet != "" {
		defaults["clusterImageSetNameRef"] = opts.ImageSet
	}
	if opts.ClusterVersion != "" {
		if err := unstructured.SetNestedField(defaults, opts.ClusterVersion, "extraLabels", "ManagedCluster", p.ClusterVersionLabel); err != nil {
			return nil, fmt.Errorf("setting %s: %w", p.ClusterVersionLabel, err)
		}
	}
	b, err := yamlx.Marshal(defaults)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(data))
	for k, v := range data {
		out[k] = v
	}
	out[clusterInstanceDefaultsKey] = string(b)
	return out, nil
}

func configMapObject(namespace, name string, data map[string]string) *unstructured.Unstructured {
	d := make(map[string]any, len(data))
	for k, v := range data {
		d[k] = v
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata":   map[string]any{"name": name, "namespace": namespace},
		"data":       d,
	}}
}
