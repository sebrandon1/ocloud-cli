package ocloud

import (
	"context"
	"fmt"
	"reflect"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

// ApplyTemplateObjects creates or updates rendered ClusterTemplate objects
// in order: namespaces, the pull secret, the defaults ConfigMaps, then the
// ClusterTemplate. It stops at the first error.
func ApplyTemplateObjects(ctx context.Context, c *kube.Clients, objs []*unstructured.Unstructured, dryRun bool) ([]Result, error) {
	var results []Result
	for _, o := range objs {
		res, err := applyTemplateObject(ctx, c, o, dryRun)
		results = append(results, res)
		if err != nil {
			return results, err
		}
	}
	return results, nil
}

func applyTemplateObject(ctx context.Context, c *kube.Clients, o *unstructured.Unstructured, dryRun bool) (Result, error) {
	switch o.GetKind() {
	case "Namespace":
		return ensureNamespace(ctx, c, o.GetName(), dryRun)
	case "Secret":
		secret := &corev1.Secret{}
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(o.Object, secret); err != nil {
			return Result{Kind: "Secret", Name: o.GetName()}, fmt.Errorf("converting secret %s: %w", o.GetName(), err)
		}
		return upsertSecret(ctx, c, secret, dryRun)
	case "ConfigMap":
		cm := &corev1.ConfigMap{}
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(o.Object, cm); err != nil {
			return Result{Kind: "ConfigMap", Name: o.GetName()}, fmt.Errorf("converting ConfigMap %s: %w", o.GetName(), err)
		}
		return upsertConfigMap(ctx, c, cm, dryRun)
	case "ClusterTemplate":
		return upsertClusterTemplate(ctx, c, o, dryRun)
	}
	return Result{Kind: o.GetKind(), Name: o.GetName()}, fmt.Errorf("unexpected kind %s in rendered template", o.GetKind())
}

// upsertConfigMap creates or updates a defaults ConfigMap. O-Cloud Manager
// marks ConfigMaps referenced by a validated ClusterTemplate immutable, so a
// change to one of those needs a new template version instead.
func upsertConfigMap(ctx context.Context, c *kube.Clients, desired *corev1.ConfigMap, dryRun bool) (Result, error) {
	res := Result{Kind: "ConfigMap", Name: desired.Name, Namespace: desired.Namespace}
	client := c.Kube.CoreV1().ConfigMaps(desired.Namespace)
	existing, err := client.Get(ctx, desired.Name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		if dryRun {
			res.Action = "would create"
			return res, nil
		}
		if _, err := client.Create(ctx, desired, metav1.CreateOptions{}); err != nil {
			return res, fmt.Errorf("creating ConfigMap %s/%s: %w", desired.Namespace, desired.Name, err)
		}
		res.Action = "created"
		return res, nil
	case err != nil:
		return res, fmt.Errorf("reading ConfigMap %s/%s: %w", desired.Namespace, desired.Name, err)
	}
	if reflect.DeepEqual(existing.Data, desired.Data) {
		res.Action = "unchanged"
		return res, nil
	}
	if existing.Immutable != nil && *existing.Immutable {
		return res, fmt.Errorf("ConfigMap %s/%s is immutable because its ClusterTemplate was validated; "+
			"bump the template version (template bump) instead of editing it", desired.Namespace, desired.Name)
	}
	if dryRun {
		res.Action = "would update"
		return res, nil
	}
	existing.Data = desired.Data
	if _, err := client.Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
		return res, fmt.Errorf("updating ConfigMap %s/%s: %w", desired.Namespace, desired.Name, err)
	}
	res.Action = "updated"
	return res, nil
}

func upsertClusterTemplate(ctx context.Context, c *kube.Clients, desired *unstructured.Unstructured, dryRun bool) (Result, error) {
	namespace, name := desired.GetNamespace(), desired.GetName()
	res := Result{Kind: "ClusterTemplate", Name: name, Namespace: namespace}
	client := c.Dyn.Resource(kube.GVRClusterTemplate).Namespace(namespace)
	existing, err := client.Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		if dryRun {
			res.Action = "would create"
			return res, nil
		}
		if _, err := client.Create(ctx, desired, metav1.CreateOptions{}); err != nil {
			return res, fmt.Errorf("creating ClusterTemplate %s/%s: %w", namespace, name, err)
		}
		res.Action = "created"
		return res, nil
	case err != nil:
		return res, fmt.Errorf("reading ClusterTemplate %s/%s: %w", namespace, name, err)
	}
	if reflect.DeepEqual(existing.Object["spec"], desired.Object["spec"]) {
		res.Action = "unchanged"
		return res, nil
	}
	if templateValidated(existing) {
		return res, fmt.Errorf("ClusterTemplate %s/%s is already validated and differs from the rendered one; "+
			"bump the template version (template bump) instead of editing it", namespace, name)
	}
	if dryRun {
		res.Action = "would update"
		return res, nil
	}
	existing.Object["spec"] = desired.Object["spec"]
	if _, err := client.Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
		return res, fmt.Errorf("updating ClusterTemplate %s/%s: %w", namespace, name, err)
	}
	res.Action = "updated"
	return res, nil
}

// conditionClusterTemplateValidated is set by O-Cloud Manager once a
// ClusterTemplate and its ConfigMaps pass validation.
const conditionClusterTemplateValidated = "ClusterTemplateValidated"

// templateValidated reports whether O-Cloud Manager has validated the
// ClusterTemplate. Its defaults are then immutable and ProvisioningRequests
// may reference it, so it must not be edited in place.
func templateValidated(u *unstructured.Unstructured) bool {
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, raw := range conds {
		c, ok := raw.(map[string]any)
		if ok && c["type"] == conditionClusterTemplateValidated {
			return c["status"] == string(metav1.ConditionTrue)
		}
	}
	return false
}
