package ocloud

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

func TestCheckUpgrade(t *testing.T) {
	cv := map[string]any{"clusterVersion": map[string]any{}}
	ibu := map[string]any{"imageBasedGroupUpgrade": map[string]any{}}
	both := map[string]any{"clusterVersion": map[string]any{}, "imageBasedGroupUpgrade": map[string]any{}}
	cases := map[string]struct {
		running, release, profile string
		defaults, params          map[string]any
		noCluster, noMC           bool
		warning, err              string
	}{
		"image based":         {running: "4.22.1", release: "4.22.2", defaults: ibu},
		"from the request":    {running: "4.22.1", release: "4.22.2", params: ibu},
		"after a nightly":     {running: "4.22.0-0.nightly-1", release: "4.22.0", defaults: ibu},
		"cluster version 5.1": {running: "5.1.0", release: "5.1.1", profile: "5.1", defaults: cv},
		"cluster version 4.22": {running: "4.22.1", release: "4.22.2", defaults: cv,
			err: "does not carry out clusterVersion upgrades"},
		"nothing configured": {running: "4.22.1", release: "4.22.2", err: "no upgradeDefaults"},
		"both configured":    {running: "4.22.1", release: "4.22.2", defaults: both, err: "allows one"},
		"same release":       {running: "4.22.1", release: "4.22.1", warning: "no OpenShift upgrade happens"},
		"older release":      {running: "4.22.2", release: "4.22.1", warning: "no OpenShift upgrade happens"},
		"no version label":   {release: "4.22.2", warning: "no readable openshiftVersion"},
		"bad release":        {running: "4.22.1", release: "next", warning: "is not a version"},
		"no cluster yet":     {noCluster: true, warning: "names no cluster yet"},
		"no managed cluster": {noMC: true, warning: "reading ManagedCluster spoke"},
	}
	for name, tc := range cases {
		pr := provisioningRequest(prUUID, PhaseFulfilled)
		unstructured.RemoveNestedField(pr.Object, "status", "extensions")
		if !tc.noCluster {
			_ = unstructured.SetNestedField(pr.Object, "spoke", "status", "extensions", "clusterDetails", "name")
		}
		if tc.params != nil {
			_ = unstructured.SetNestedMap(pr.Object, tc.params, "spec", "templateParameters", "upgradeParameters")
		}
		ct := clusterTemplate("True", nil)
		_ = unstructured.SetNestedField(ct.Object, tc.release, "spec", "release")
		if tc.defaults != nil {
			_ = unstructured.SetNestedMap(ct.Object, tc.defaults, "spec", "templateDefaults", "upgradeDefaults")
		}
		var objs []runtime.Object
		if !tc.noMC {
			mc := kubetest.Obj("cluster.open-cluster-management.io/v1", "ManagedCluster", "", "spoke", nil)
			if tc.running != "" {
				mc.SetLabels(map[string]string{labelOpenShiftVersion: tc.running})
			}
			objs = append(objs, mc)
		}
		profile := tc.profile
		if profile == "" {
			profile = "4.22"
		}
		warnings, err := checkUpgrade(context.Background(), kubetest.Clients(nil, objs...).Dyn, version.Profiles[profile], pr, ct)
		got := strings.Join(warnings, ";")
		if tc.warning == "" && got != "" || !strings.Contains(got, tc.warning) {
			t.Errorf("%s: warnings = %q", name, got)
		}
		if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

// A refused upgrade writes nothing, with or without --dry-run.
func TestUpgradeProvisionRefuses(t *testing.T) {
	ctx := context.Background()
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	if err := unstructured.SetNestedField(pr.Object, "spoke", "status", "extensions", "clusterDetails", "name"); err != nil {
		t.Fatal(err)
	}
	v2 := clusterTemplate("True", nil)
	v2.SetName("example.v2")
	_ = unstructured.SetNestedField(v2.Object, "v2", "spec", "version")
	_ = unstructured.SetNestedField(v2.Object, "4.22.2", "spec", "release")
	mc := kubetest.Obj("cluster.open-cluster-management.io/v1", "ManagedCluster", "", "spoke", nil)
	mc.SetLabels(map[string]string{labelOpenShiftVersion: "4.22.1"})
	c := kubetest.Clients(nil, pr, v2, mc)

	for _, dryRun := range []bool{true, false} {
		diff, _, action, err := UpgradeProvision(ctx, c.Dyn, version.Profiles["4.22"], prUUID, "v2", dryRun)
		if err == nil || !strings.Contains(err.Error(), "no upgradeDefaults") || action != "" || len(diff) != 1 {
			t.Errorf("dryRun=%v: %v %q %v", dryRun, diff, action, err)
		}
	}
	got, err := c.Dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, prUUID, metav1.GetOptions{})
	if err != nil || str(got, "spec", "templateVersion") != "v1" {
		t.Errorf("a refused upgrade wrote: %v %v", got, err)
	}
}
