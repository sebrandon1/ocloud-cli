package version

import "testing"

func TestParseMinor(t *testing.T) {
	cases := map[string]string{
		"4.22.3":                  "4.22",
		"v4.22.0":                 "4.22",
		"oran-o2ims.v4.22.0":      "4.22",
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
	if p.ResourcePoolLabel != "resources.clcm.openshift.io/resourcePoolName" {
		t.Errorf("ResourcePoolLabel = %q", p.ResourcePoolLabel)
	}
	if p.BootInterfaceLabel != "interfacelabel.clcm.openshift.io/boot-interface" {
		t.Errorf("BootInterfaceLabel = %q", p.BootInterfaceLabel)
	}
	if p.InventoryGroup != "ocloud.openshift.io" {
		t.Errorf("InventoryGroup = %q", p.InventoryGroup)
	}

	if _, ok := ProfileFor("4.21.1"); ok {
		t.Error("4.21 should have no profile yet")
	}
	if _, ok := ProfileFor(""); ok {
		t.Error("empty version should have no profile")
	}
}
