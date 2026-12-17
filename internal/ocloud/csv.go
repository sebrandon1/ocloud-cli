package ocloud

import (
	"context"
	"fmt"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

// componentSpec describes how to find one OLM-managed component.
type componentSpec struct {
	Key          string
	Display      string
	Namespace    string
	Packages     []string // Subscription names, in preference order
	ListPrefixes []string // CSV name prefixes, in preference order
}

// acmSpec is also looked up on its own by hub doctor.
var acmSpec = componentSpec{Key: "acm", Display: "ACM", Namespace: "open-cluster-management",
	Packages: []string{"advanced-cluster-management"}, ListPrefixes: []string{"advanced-cluster-management."}}

// mceSpec is examined alongside ACM by hub acm-health.
var mceSpec = componentSpec{Key: "mce", Display: "MCE", Namespace: "multicluster-engine",
	Packages: []string{"multicluster-engine"}, ListPrefixes: []string{"multicluster-engine."}}

var componentSpecs = []componentSpec{
	// The product ships as o-cloud-manager; upstream builds use oran-o2ims.
	{Key: "ocm", Display: "O-Cloud Manager", Namespace: "oran-o2ims",
		Packages: []string{"o-cloud-manager", "oran-o2ims"}, ListPrefixes: []string{"o-cloud-manager.", "oran-o2ims."}},
	acmSpec,
	mceSpec,
}

// findCSV looks the component up subscription-first, then by CSV name prefix
// in its namespace, then cluster-wide.
func findCSV(ctx context.Context, dyn dynamic.Interface, spec componentSpec) (Component, error) {
	comp := Component{Name: spec.Display, Namespace: spec.Namespace}

	for _, pkg := range spec.Packages {
		sub, err := dyn.Resource(kube.GVRSubscription).Namespace(spec.Namespace).Get(ctx, pkg, metav1.GetOptions{})
		if err == nil {
			installed, _, _ := unstructured.NestedString(sub.Object, "status", "installedCSV")
			if installed != "" {
				csv, err := dyn.Resource(kube.GVRCSV).Namespace(spec.Namespace).Get(ctx, installed, metav1.GetOptions{})
				if err == nil {
					return csvComponent(comp, csv), nil
				}
			}
		} else if !apierrors.IsNotFound(err) && !apierrors.IsForbidden(err) {
			return comp, fmt.Errorf("reading subscription %s/%s: %w", spec.Namespace, pkg, err)
		}
	}

	csv, err := pickCSV(ctx, dyn, spec.Namespace, spec.ListPrefixes)
	if err != nil || csv == nil {
		// The install namespace may differ from the default; fall back to a
		// cluster-wide search.
		all, allErr := dyn.Resource(kube.GVRCSV).List(ctx, metav1.ListOptions{})
		if allErr != nil {
			if err != nil {
				return comp, err
			}
			return comp, fmt.Errorf("listing CSVs cluster-wide: %w", allErr)
		}
		if fromAll := pickFromList(all, spec.ListPrefixes); fromAll != nil {
			csv = fromAll
		}
	}
	if csv == nil {
		return comp, nil
	}
	return csvComponent(comp, csv), nil
}

// pickCSV lists CSVs in one namespace and selects the best prefix match.
func pickCSV(ctx context.Context, dyn dynamic.Interface, namespace string, prefixes []string) (*unstructured.Unstructured, error) {
	list, err := dyn.Resource(kube.GVRCSV).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing CSVs in %s: %w", namespace, err)
	}
	return pickFromList(list, prefixes), nil
}

// pickFromList prefers a Succeeded CSV matching any prefix, then the
// lexically greatest matching name so the choice is deterministic.
func pickFromList(list *unstructured.UnstructuredList, prefixes []string) *unstructured.Unstructured {
	var matches []unstructured.Unstructured
	for _, item := range list.Items {
		for _, prefix := range prefixes {
			if strings.HasPrefix(item.GetName(), prefix) {
				matches = append(matches, item)
				break
			}
		}
	}
	if len(matches) == 0 {
		return nil
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].GetName() < matches[j].GetName() })
	for i := len(matches) - 1; i >= 0; i-- {
		if phase, _, _ := unstructured.NestedString(matches[i].Object, "status", "phase"); phase == "Succeeded" {
			return &matches[i]
		}
	}
	return &matches[len(matches)-1]
}

func csvComponent(comp Component, csv *unstructured.Unstructured) Component {
	comp.Found = true
	comp.Namespace = csv.GetNamespace()
	comp.Version, _, _ = unstructured.NestedString(csv.Object, "spec", "version")
	if comp.Version == "" {
		comp.Version = version.ParseMinor(csv.GetName())
	}
	comp.Phase, _, _ = unstructured.NestedString(csv.Object, "status", "phase")
	return comp
}

// DetectOCM finds the O-Cloud Manager CSV and selects its version profile.
// An unknown release is a warning, not an error.
func DetectOCM(ctx context.Context, dyn dynamic.Interface) (Component, []string) {
	var warnings []string
	comp, err := findCSV(ctx, dyn, componentSpecs[0])
	if err != nil {
		warnings = append(warnings, fmt.Sprintf("O-Cloud Manager: %v", err))
		return comp, warnings
	}
	if !comp.Found {
		warnings = append(warnings, "O-Cloud Manager: no cluster service version found in oran-o2ims")
		return comp, warnings
	}
	if comp.Version == "" {
		return comp, warnings
	}
	profile, ok := version.ProfileFor(comp.Version)
	if !ok {
		warnings = append(warnings, fmt.Sprintf("no version profile for O-Cloud Manager %s; using defaults", comp.Version))
		return comp, warnings
	}
	comp.Profile = profile.Release
	if !profile.Verified {
		warnings = append(warnings, fmt.Sprintf("version profile %s has not been verified against a live hub yet", profile.Release))
	}
	return comp, warnings
}

// OCMNamespace is the namespace O-Cloud Manager is installed in, the default
// for the namespaced resources it ships.
func OCMNamespace(ctx context.Context, dyn dynamic.Interface) string {
	comp, _ := DetectOCM(ctx, dyn)
	return comp.Namespace
}
