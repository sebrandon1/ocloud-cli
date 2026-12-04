package ocloud

import (
	"context"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func csvObj(namespace, name, version, phase string) runtime.Object {
	return kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", namespace, name, map[string]any{
		"spec":   map[string]any{"version": version},
		"status": map[string]any{"phase": phase},
	})
}

func subObj(namespace, name, installed string) runtime.Object {
	return kubetest.Obj("operators.coreos.com/v1alpha1", "Subscription", namespace, name, map[string]any{
		"status": map[string]any{"installedCSV": installed},
	})
}

func TestFindCSVSubscriptionFirst(t *testing.T) {
	c := kubetest.Clients(nil,
		subObj("oran-o2ims", "oran-o2ims", "oran-o2ims.v4.22.3"),
		csvObj("oran-o2ims", "oran-o2ims.v4.22.3", "4.22.3", "Installing"),
		csvObj("oran-o2ims", "oran-o2ims.v4.21.0", "4.21.0", "Succeeded"),
	)

	comp, err := findCSV(context.Background(), c.Dyn, componentSpecs[0])
	if err != nil {
		t.Fatalf("findCSV: %v", err)
	}
	if !comp.Found {
		t.Fatal("component not found")
	}
	if comp.Version != "4.22.3" {
		t.Errorf("Version = %q, want the installed CSV 4.22.3", comp.Version)
	}
	if comp.Phase != "Installing" {
		t.Errorf("Phase = %q", comp.Phase)
	}
}

func TestFindCSVPrefixFallback(t *testing.T) {
	c := kubetest.Clients(nil,
		csvObj("oran-o2ims", "oran-o2ims.v4.22.0", "4.22.0", "Failed"),
		csvObj("oran-o2ims", "oran-o2ims.v4.22.1", "4.22.1", "Succeeded"),
		csvObj("oran-o2ims", "unrelated.v1.0.0", "1.0.0", "Succeeded"),
	)

	comp, err := findCSV(context.Background(), c.Dyn, componentSpecs[0])
	if err != nil {
		t.Fatalf("findCSV: %v", err)
	}
	if comp.Version != "4.22.1" {
		t.Errorf("Version = %q, want the Succeeded CSV", comp.Version)
	}
}

func TestFindCSVClusterWideFallback(t *testing.T) {
	// The CSV lives outside the expected namespace: the namespace list is
	// empty, so findCSV falls back to a cluster-wide search.
	c := kubetest.Clients(nil,
		csvObj("custom-ns", "advanced-cluster-management.v2.17.5", "2.17.5", "Succeeded"))

	comp, err := findCSV(context.Background(), c.Dyn, componentSpecs[1])
	if err != nil {
		t.Fatalf("findCSV: %v", err)
	}
	if !comp.Found || comp.Version != "2.17.5" {
		t.Errorf("component = %+v, want the cluster-wide CSV", comp)
	}
}

func TestFindCSVMissing(t *testing.T) {
	c := kubetest.Clients(nil)
	comp, err := findCSV(context.Background(), c.Dyn, componentSpecs[2])
	if err != nil {
		t.Fatalf("findCSV: %v", err)
	}
	if comp.Found {
		t.Error("Found = true for an empty cluster")
	}
}

func TestFindCSVForbidden(t *testing.T) {
	c := kubetest.Clients(nil)
	fakeDyn, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client type")
	}
	fakeDyn.PrependReactor("list", "clusterserviceversions", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(kube.GVRCSV.GroupResource(), "", nil)
	})

	_, err := findCSV(context.Background(), c.Dyn, componentSpecs[2])
	if err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Errorf("err = %v, want forbidden", err)
	}
}

func TestDetectOCM(t *testing.T) {
	c := kubetest.Clients(nil,
		csvObj("oran-o2ims", "oran-o2ims.v4.22.3", "4.22.3", "Succeeded"))

	comp, warnings := DetectOCM(context.Background(), c.Dyn)
	if !comp.Found || comp.Profile != "4.22" {
		t.Errorf("component = %+v, want profile 4.22", comp)
	}
	if len(warnings) != 0 {
		t.Errorf("warnings = %v", warnings)
	}
}

func TestDetectOCMUnknownProfile(t *testing.T) {
	c := kubetest.Clients(nil,
		csvObj("oran-o2ims", "oran-o2ims.v4.23.0", "4.23.0", "Succeeded"))

	comp, warnings := DetectOCM(context.Background(), c.Dyn)
	if comp.Profile != "" {
		t.Errorf("Profile = %q, want empty", comp.Profile)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "no version profile") {
		t.Errorf("warnings = %v", warnings)
	}
}

func TestDetectOCMUnverifiedProfile(t *testing.T) {
	c := kubetest.Clients(nil,
		csvObj("oran-o2ims", "oran-o2ims.v5.1.0", "5.1.0", "Succeeded"))

	comp, warnings := DetectOCM(context.Background(), c.Dyn)
	if comp.Profile != "5.1" {
		t.Errorf("Profile = %q, want 5.1", comp.Profile)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "not been verified") {
		t.Errorf("warnings = %v", warnings)
	}
}
