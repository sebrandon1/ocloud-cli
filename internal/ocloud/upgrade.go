package ocloud

import (
	"context"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilversion "k8s.io/apimachinery/pkg/util/version"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
	"github.com/sebrandon1/ocloud-cli/internal/render"
)

// labelOpenShiftVersion is what ACM reports a managed cluster runs.
const labelOpenShiftVersion = "openshiftVersion"

// checkUpgrade applies O-Cloud Manager's upgrade rules to a move to ct: it
// upgrades only when the template's release is higher than the cluster's
// version, and then needs one kind of upgrade configuration.
func checkUpgrade(ctx context.Context, dyn dynamic.Interface, profile version.Profile, pr, ct *unstructured.Unstructured) ([]string, error) {
	unknown := func(why string) []string {
		return []string{"cannot tell whether this upgrades the cluster: " + why}
	}
	cluster := str(pr, "status", "extensions", "clusterDetails", "name")
	if cluster == "" {
		return unknown("the request names no cluster yet"), nil
	}
	mc, err := dyn.Resource(kube.GVRManagedCluster).Get(ctx, cluster, metav1.GetOptions{})
	if err != nil {
		return unknown(fmt.Sprintf("reading ManagedCluster %s: %v", cluster, err)), nil
	}
	running, err := utilversion.ParseSemantic(mc.GetLabels()[labelOpenShiftVersion])
	if err != nil {
		return unknown(fmt.Sprintf("ManagedCluster %s has no readable %s label", cluster, labelOpenShiftVersion)), nil
	}
	release := str(ct, "spec", "release")
	target, err := utilversion.ParseSemantic(release)
	if err != nil {
		return unknown(fmt.Sprintf("template release %q is not a version", release)), nil
	}
	if !running.LessThan(target) {
		return []string{fmt.Sprintf("no OpenShift upgrade happens: template release %s is not higher than the cluster's %s",
			release, running)}, nil
	}

	defaults, _, _ := unstructured.NestedMap(ct.Object, "spec", "templateDefaults", "upgradeDefaults")
	params, _, _ := unstructured.NestedMap(pr.Object, "spec", "templateParameters", "upgradeParameters")
	has := func(kind string) bool {
		_, inDefaults := defaults[kind]
		_, inParams := params[kind]
		return inDefaults || inParams
	}
	cv, ibu := has(render.UpgradeClusterVersion), has(render.UpgradeImageBased)
	name := ct.GetNamespace() + "/" + ct.GetName()
	switch {
	case cv && ibu:
		return nil, fmt.Errorf("upgrading %s to %s: both %s and %s are configured; O-Cloud Manager allows one",
			cluster, release, render.UpgradeClusterVersion, render.UpgradeImageBased)
	case !cv && !ibu:
		return nil, fmt.Errorf("upgrading %s to %s: ClusterTemplate %s has no upgradeDefaults and the request no upgradeParameters, "+
			"so O-Cloud Manager would fail its precondition check; add upgradeDefaults to the template values file", cluster, release, name)
	case cv && !profile.ClusterVersionUpgrade:
		return nil, fmt.Errorf("upgrading %s to %s: O-Cloud Manager %s does not carry out %s upgrades; use %s",
			cluster, release, profile.Release, render.UpgradeClusterVersion, render.UpgradeImageBased)
	}
	return nil, nil
}
