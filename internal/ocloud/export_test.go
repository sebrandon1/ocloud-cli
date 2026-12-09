package ocloud

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func TestExportLabRoundTrip(t *testing.T) {
	ctx := context.Background()
	cfg := validConfig()
	cfg.Site.Description = "site words"
	cfg.Pool.Description = "pool words"
	bmh := kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", cfg.Pool.Name, "host-a", map[string]any{
		"metadata": map[string]any{
			"labels": map[string]any{
				labelResourcePool: cfg.Pool.Name, labelServerID: "server-a",
				labelServerType: "R740", labelBootIface: "eno1",
			},
			"annotations": map[string]any{annoDescription: "rack 3"},
		},
		"spec": map[string]any{
			"bootMACAddress": "aa:bb:cc:dd:ee:ff",
			"bmc": map[string]any{"address": "redfish://192.0.2.1/redfish/v1/Systems/1",
				"disableCertificateVerification": true},
			"preprovisioningNetworkDataName": "network-data-server-a",
		},
	})
	c := kubetest.Clients(nil, bmh)
	if _, err := Apply(ctx, c.Dyn, cfg, "oran-o2ims", false); err != nil {
		t.Fatal(err)
	}

	got, notes, err := ExportLab(ctx, c.Dyn, "oran-o2ims", "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Location != cfg.Location || got.Site != cfg.Site || got.Pool != cfg.Pool {
		t.Errorf("hierarchy = %+v %+v %+v", got.Location, got.Site, got.Pool)
	}
	if len(got.Servers) != 1 {
		t.Fatalf("servers = %+v", got.Servers)
	}
	s := got.Servers[0]
	if s.Name != "server-a" || s.Description != "rack 3" || s.ServerType != "R740" || s.BootInterface != "eno1" ||
		s.BootMACAddress != "aa:bb:cc:dd:ee:ff" || !s.BMC.InsecureTLS || s.BMC.CredentialsFile != "bmc-server-a.yaml" {
		t.Errorf("server = %+v", s)
	}
	joined := strings.Join(notes, "\n")
	if !strings.Contains(joined, "network-data-server-a") || !strings.Contains(joined, "never exports BMC passwords") {
		t.Errorf("notes = %v", notes)
	}

	// Applying the export to the same hub changes nothing.
	results, err := Apply(ctx, c.Dyn, got, "oran-o2ims", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if r.Action != ActionUnchanged {
			t.Errorf("%s %s: %s", r.Kind, r.Name, r.Action)
		}
	}
}

func TestExportLabPoolChoice(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil)
	if _, _, err := ExportLab(ctx, c.Dyn, "oran-o2ims", ""); err == nil || !strings.Contains(err.Error(), "no ResourcePool") {
		t.Errorf("empty: %v", err)
	}
	one, two := validConfig(), validConfig()
	two.Pool.Name = "second-pool"
	for _, cfg := range []*LabConfig{one, two} {
		if _, err := Apply(ctx, c.Dyn, cfg, "oran-o2ims", false); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := ExportLab(ctx, c.Dyn, "oran-o2ims", ""); err == nil || !strings.Contains(err.Error(), "pass --pool") {
		t.Errorf("several: %v", err)
	}
	if _, _, err := ExportLab(ctx, c.Dyn, "oran-o2ims", "nope"); err == nil || !strings.Contains(err.Error(), "found: example-pool, second-pool") {
		t.Errorf("unknown: %v", err)
	}
	got, _, err := ExportLab(ctx, c.Dyn, "oran-o2ims", "second-pool")
	if err != nil || got.Pool.Name != "second-pool" {
		t.Errorf("chosen: %+v %v", got, err)
	}
}

func TestExportHardwareProfile(t *testing.T) {
	p := hwProfileObj("p1")
	p.SetLabels(map[string]string{"team": "lab"})
	p.SetAnnotations(map[string]string{"kubectl.kubernetes.io/last-applied-configuration": "{}", "note": "keep"})
	p.SetUID("u")
	p.SetResourceVersion("9")
	_ = unstructured.SetNestedField(p.Object, "x", "status", "phase")

	got := ExportHardwareProfile(p)
	if got.GetKind() != hardwareProfileKind || got.GetNamespace() != p.GetNamespace() || got.GetName() != "p1" {
		t.Errorf("identity: %v", got.Object)
	}
	if got.GetUID() != "" || got.GetResourceVersion() != "" || got.Object["status"] != nil {
		t.Errorf("server-set fields kept: %v", got.Object)
	}
	if got.GetLabels()["team"] != "lab" || got.GetAnnotations()["note"] != "keep" ||
		got.GetAnnotations()["kubectl.kubernetes.io/last-applied-configuration"] != "" {
		t.Errorf("metadata: %v", got.Object["metadata"])
	}
	if got.Object["spec"] == nil {
		t.Error("spec dropped")
	}
}

func TestExportLabErrors(t *testing.T) {
	ctx := context.Background()
	cfg := validConfig()

	// A pool whose site is gone, then a site whose location is gone.
	c := kubetest.Clients(nil)
	if _, err := Apply(ctx, c.Dyn, cfg, "oran-o2ims", false); err != nil {
		t.Fatal(err)
	}
	if err := c.Dyn.Resource(kube.GVROCloudSite).Namespace("oran-o2ims").Delete(ctx, cfg.Site.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ExportLab(ctx, c.Dyn, "oran-o2ims", ""); err == nil || !strings.Contains(err.Error(), "reading OCloudSite") {
		t.Errorf("missing site: %v", err)
	}
	c = kubetest.Clients(nil)
	if _, err := Apply(ctx, c.Dyn, cfg, "oran-o2ims", false); err != nil {
		t.Fatal(err)
	}
	if err := c.Dyn.Resource(kube.GVRLocation).Namespace("oran-o2ims").Delete(ctx, cfg.Location.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ExportLab(ctx, c.Dyn, "oran-o2ims", ""); err == nil || !strings.Contains(err.Error(), "reading Location") {
		t.Errorf("missing location: %v", err)
	}

	for resource, want := range map[string]string{
		"resourcepools":  "listing ResourcePools",
		"baremetalhosts": "listing BareMetalHosts",
	} {
		c = kubetest.Clients(nil)
		if _, err := Apply(ctx, c.Dyn, cfg, "oran-o2ims", false); err != nil {
			t.Fatal(err)
		}
		breakList(t, c, resource)
		if _, _, err := ExportLab(ctx, c.Dyn, "oran-o2ims", ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", resource, err)
		}
	}
}

func TestExportServerWithoutServerID(t *testing.T) {
	bmh := kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "pool", "host-b", nil)
	if s, note := exportServer(bmh); s.Name != "host-b" || s.BMC.CredentialsFile != "bmc-host-b.yaml" || note != "" {
		t.Errorf("server = %+v, note %q", s, note)
	}
}
