package ocloud

import (
	"context"
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilversion "k8s.io/apimachinery/pkg/util/version"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

// minACM is the oldest ACM the upstream prerequisites accept.
const minACM = "2.15"

const annoDefaultClass = "storageclass.kubernetes.io/is-default-class"

var (
	gitOpsSpec = componentSpec{Display: "OpenShift GitOps", Namespace: "openshift-gitops-operator",
		Packages: []string{"openshift-gitops-operator"}, ListPrefixes: []string{"openshift-gitops-operator."}}
	talmSpec = componentSpec{Display: "Topology Aware Lifecycle Manager", Namespace: "openshift-operators",
		Packages: []string{"topology-aware-lifecycle-manager"}, ListPrefixes: []string{"topology-aware-lifecycle-manager."}}
)

// checkPrerequisites checks what the upstream user guide requires of a hub
// before O-Cloud Manager can provision. profile decides the release-specific
// ones.
func checkPrerequisites(ctx context.Context, c *kube.Clients, profile version.Profile) []Check {
	checks := []Check{
		checkACM(ctx, c),
		checkOperator(ctx, c, gitOpsSpec),
		checkOperator(ctx, c, talmSpec),
		checkComponent(ctx, c, "siteconfig", kube.GVRMultiClusterHub, "siteconfig", "MultiClusterHub"),
	}
	if profile.ManagedServiceAccount {
		checks = append(checks, checkComponent(ctx, c, "managed service account", kube.GVRMultiClusterEngine,
			"managedserviceaccount", "MultiClusterEngine"))
	}
	return append(checks, checkDefaultStorageClass(ctx, c))
}

func checkACM(ctx context.Context, c *kube.Clients) Check {
	const what = "acm version"
	comp, err := findCSV(ctx, c.Dyn, acmSpec)
	switch {
	case err != nil:
		return warn(what, "reading the ACM version: "+err.Error())
	case !comp.Found:
		return fail(what, "Advanced Cluster Management is not installed; "+minACM+" or newer is required")
	case olderThan(comp.Version, minACM):
		return fail(what, fmt.Sprintf("ACM %s is older than %s", comp.Version, minACM))
	}
	return ok(what, "ACM "+comp.Version)
}

// olderThan compares two versions; an unreadable one is not older.
func olderThan(v, floor string) bool {
	parsed, err := utilversion.ParseGeneric(v)
	return err == nil && parsed.LessThan(utilversion.MustParseGeneric(floor))
}

func checkOperator(ctx context.Context, c *kube.Clients, spec componentSpec) Check {
	what := strings.ToLower(spec.Display)
	comp, err := findCSV(ctx, c.Dyn, spec)
	switch {
	case err != nil:
		return warn(what, "looking for the operator: "+err.Error())
	case !comp.Found:
		return fail(what, "not installed; install the "+spec.Packages[0]+" Subscription")
	}
	return ok(what, spec.Display+" "+comp.Version)
}

// checkComponent checks a component is enabled in the spec.overrides of the
// MultiClusterHub or MultiClusterEngine.
func checkComponent(ctx context.Context, c *kube.Clients, what string, gvr schema.GroupVersionResource, name, owner string) Check {
	list, err := c.Dyn.Resource(gvr).List(ctx, metav1.ListOptions{})
	if err != nil {
		return warn(what, "listing "+owner+": "+err.Error())
	}
	for i := range list.Items {
		components, _, _ := unstructured.NestedSlice(list.Items[i].Object, "spec", "overrides", "components")
		for _, item := range components {
			if m, isMap := item.(map[string]any); isMap && m["name"] == name && m["enabled"] == true {
				return ok(what, "enabled in "+owner+" "+list.Items[i].GetName())
			}
		}
	}
	return fail(what, fmt.Sprintf("enable the %s component in the %s spec.overrides.components", name, owner))
}

func checkDefaultStorageClass(ctx context.Context, c *kube.Clients) Check {
	const what = "default storage class"
	list, err := c.Kube.StorageV1().StorageClasses().List(ctx, metav1.ListOptions{})
	if err != nil {
		return warn(what, "listing StorageClasses: "+err.Error())
	}
	for _, class := range list.Items {
		if class.Annotations[annoDefaultClass] == "true" {
			return ok(what, class.Name)
		}
	}
	return fail(what, "no default StorageClass; O-Cloud Manager's database needs a 20 Gi ReadWriteOnce volume")
}
