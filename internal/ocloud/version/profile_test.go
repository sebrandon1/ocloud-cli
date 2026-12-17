package version

import (
	"slices"
	"strings"
	"testing"
)

func TestParseMinor(t *testing.T) {
	cases := map[string]string{
		"4.22.3":                  "4.22",
		"v4.22.0":                 "4.22",
		"oran-o2ims.v4.22.0":      "4.22",
		"oran-o2ims.v5.1.0":       "5.1",
		"4.21.1":                  "4.21",
		"":                        "",
		"garbage":                 "",
		"1.2":                     "",
		"advanced-cluster.v9.9.9": "9.9",
	}
	for in, want := range cases {
		if got := ParseMinor(in); got != want {
			t.Errorf("ParseMinor(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestProfileFor(t *testing.T) {
	p, ok := ProfileFor("4.22.3")
	if !ok {
		t.Fatal("4.22 profile missing")
	}
	if p.ResourcePoolLabel != "resources.clcm.openshift.io/resourcePoolName" ||
		p.BootInterfaceLabel != "interfacelabel.clcm.openshift.io/boot-interface" ||
		p.InventoryGroup != "ocloud.openshift.io" {
		t.Errorf("labels = %+v", p)
	}
	if p.Nodes != NodesTopLevel || p.TokenAudience != AudienceDefault || !p.Verified {
		t.Errorf("4.22 shape = %+v", p)
	}

	p, ok = ProfileFor("oran-o2ims.v5.1.0")
	if !ok {
		t.Fatal("5.1 profile missing")
	}
	if p.Nodes != NodesInGroups || p.TokenAudience != AudiencePerService || p.Verified {
		t.Errorf("5.1 shape = %+v", p)
	}

	p, ok = ProfileFor("o-cloud-manager.v5.0.0")
	if !ok || p.Nodes != NodesInGroups || p.TokenAudience != AudiencePerService ||
		p.AlarmsAPIVersion != "v1" || !p.FirmwareCatalog || !p.ManagedServiceAccount || !p.ClusterVersionUpgrade || !p.Verified {
		t.Errorf("5.0 = %+v, %v", p, ok)
	}

	for _, v := range []string{"4.22", "v5.1"} {
		if _, ok := ProfileFor(v); !ok {
			t.Errorf("bare release %q not accepted", v)
		}
	}
	for _, v := range []string{"4.21.1", ""} {
		if _, ok := ProfileFor(v); ok {
			t.Errorf("%q should have no profile", v)
		}
	}
}

func TestServiceAudiences(t *testing.T) {
	want := append(slices.Clone(O2Services), "performance-server")
	if got := Profiles["5.1"].ServiceAudiences(); !slices.Equal(got, want) {
		t.Errorf("5.1 audiences = %v, want %v", got, want)
	}
	// A release that rejects audienced tokens asks for none, extras included.
	if got := Profiles["4.22"].ServiceAudiences(); len(got) != 0 {
		t.Errorf("4.22 audiences = %v, want none", got)
	}
	// The returned slice must not alias O2Services.
	if got := Profiles["5.0"].ServiceAudiences(); !slices.Equal(got, O2Services) {
		t.Errorf("5.0 audiences = %v, want %v", got, O2Services)
	}
	got := Profiles["5.1"].ServiceAudiences()
	got[0] = "mutated"
	if O2Services[0] == "mutated" {
		t.Error("ServiceAudiences aliases O2Services")
	}
}

func TestEveryProfileComplete(t *testing.T) {
	for key, p := range Profiles {
		if p.Release != key || p.Nodes == "" || p.TemplateDir == "" || p.TokenAudience == "" ||
			p.ResourcePoolLabel == "" || p.PolicyNamespacePrefix == "" || p.ClusterVersionLabel == "" || p.TemplateIDLabel == "" {
			t.Errorf("profile %s incomplete: %+v", key, p)
		}
	}
	if _, ok := Profiles[Default]; !ok {
		t.Errorf("default profile %s missing", Default)
	}
}

func TestRequireProfile(t *testing.T) {
	if _, err := RequireProfile("4.22.3"); err != nil {
		t.Fatal(err)
	}
	_, err := RequireProfile("4.20.0")
	if err == nil || !strings.Contains(err.Error(), "4.22, 5.0, 5.1") {
		t.Errorf("err = %v", err)
	}
}
