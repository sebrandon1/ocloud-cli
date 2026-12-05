package ocloud

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

// UpsertOptions configures Upsert.
type UpsertOptions struct {
	DryRun bool
	// Same reports whether the existing object already matches desired.
	// nil compares spec, which is right for objects with no immutable or
	// server-managed spec fields.
	Same func(existing, desired *unstructured.Unstructured) (bool, error)
}

// Upsert creates or updates one object. It returns "not found", "created",
// "unchanged", "updated" or, with DryRun, "would create"/"would update".
// Validation that refuses a change belongs in Same: return an error from it.
func Upsert(ctx context.Context, dyn dynamic.Interface, gvr schema.GroupVersionResource, desired *unstructured.Unstructured, opts UpsertOptions) (Result, error) {
	res := Result{Kind: desired.GetKind(), Name: desired.GetName(), Namespace: desired.GetNamespace()}
	client := dyn.Resource(gvr).Namespace(desired.GetNamespace())
	existing, err := client.Get(ctx, desired.GetName(), metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		if opts.DryRun {
			res.Action = ActionWouldCreate
			return res, nil
		}
		if _, err := client.Create(ctx, desired, metav1.CreateOptions{}); err != nil {
			return res, fmt.Errorf("creating %s %s: %w", desired.GetKind(), desired.GetName(), err)
		}
		res.Action = ActionCreated
		return res, nil
	case err != nil:
		return res, fmt.Errorf("reading %s %s: %w", desired.GetKind(), desired.GetName(), err)
	}

	same := opts.Same
	if same == nil {
		same = func(existing, desired *unstructured.Unstructured) (bool, error) {
			return sameJSON(existing.Object["spec"], desired.Object["spec"])
		}
	}
	unchanged, err := same(existing, desired)
	if err != nil {
		return res, err
	}
	if unchanged {
		res.Action = ActionUnchanged
		return res, nil
	}
	if opts.DryRun {
		res.Action = ActionWouldUpdate
		return res, nil
	}
	updated := desired.DeepCopy()
	updated.SetResourceVersion(existing.GetResourceVersion())
	if _, err := client.Update(ctx, updated, metav1.UpdateOptions{}); err != nil {
		return res, fmt.Errorf("updating %s %s: %w", desired.GetKind(), desired.GetName(), err)
	}
	res.Action = ActionUpdated
	return res, nil
}
