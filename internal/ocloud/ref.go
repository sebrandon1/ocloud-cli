package ocloud

import (
	"context"
	"fmt"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

// FindByRef reads one object named either NAMESPACE/NAME or NAME. A bare
// NAME is looked up in every namespace; when it exists in more than one,
// the error lists them so the caller can pass NAMESPACE/NAME.
func FindByRef(ctx context.Context, dyn dynamic.Interface, gvr schema.GroupVersionResource, kind, ref string) (*unstructured.Unstructured, error) {
	if strings.Contains(ref, "/") {
		ns, name, err := ParseRef(ref)
		if err != nil {
			return nil, err
		}
		u, err := dyn.Resource(gvr).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("no %s %s on the hub", kind, ref)
		}
		if err != nil {
			return nil, fmt.Errorf("reading %s %s: %w", kind, ref, err)
		}
		return u, nil
	}
	list, err := dyn.Resource(gvr).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing %ss: %w", kind, err)
	}
	var matches []*unstructured.Unstructured
	for i := range list.Items {
		if list.Items[i].GetName() == ref {
			matches = append(matches, &list.Items[i])
		}
	}
	switch len(matches) {
	case 0:
		return nil, fmt.Errorf("no %s %s on the hub", kind, ref)
	case 1:
		return matches[0], nil
	}
	refs := make([]string, 0, len(matches))
	for _, m := range matches {
		refs = append(refs, m.GetNamespace()+"/"+m.GetName())
	}
	sort.Strings(refs)
	return nil, fmt.Errorf("%s %s exists in several namespaces (%s): pass NAMESPACE/NAME", kind, ref, strings.Join(refs, ", "))
}
