package ocloud

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/render"
)

func goodValues() *render.Values {
	key := base64.StdEncoding.EncodeToString(
		append([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20"), make([]byte, 32)...))
	return &render.Values{
		Name: "spoke", Version: "v1", Namespace: "spoke", Topology: "sno",
		Release: "4.22.1", ImageSet: "img4.22.1", BaseDomain: "example.com",
		MachineNetwork: "192.0.2.0/24", ServerType: "t", BootInterface: "ens3f0",
		PullSecret:   `{"auths":{"registry.example.com":{}}}`,
		SSHPublicKey: "ssh-ed25519 " + key,
	}
}

func checkStatusMap(checks []Check) map[string]CheckStatus {
	m := map[string]CheckStatus{}
	for _, c := range checks {
		m[c.Name] = c.Status
	}
	return m
}

func hubWith(ocm string, objs ...runtime.Object) *kube.Clients {
	if ocm != "" {
		objs = append(objs, kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "oran-o2ims",
			"o-cloud-manager.v"+ocm, map[string]any{"spec": map[string]any{"version": ocm}, "status": map[string]any{"phase": "Succeeded"}}))
	}
	return kubetest.Clients(nil, objs...)
}

func testImageSet(name string) runtime.Object {
	return kubetest.Obj("hive.openshift.io/v1", "ClusterImageSet", "", name, map[string]any{
		"spec": map[string]any{"releaseImage": "q@sha256:a"},
	})
}

func TestCheckTemplateOffline(t *testing.T) {
	got := checkStatusMap(CheckTemplate(context.Background(), goodValues(), TemplateCheckOptions{NodeIP: "192.0.2.10"}))
	for name, status := range got {
		if status != CheckOK {
			t.Errorf("%s = %s", name, status)
		}
	}
	if len(got) != 5 {
		t.Errorf("checks = %v", got)
	}

	bad := goodValues()
	bad.ExtraIPs = []string{"198.51.100.1"}
	bad.PullSecret = "{"
	bad.SSHPublicKey = "ssh-ed25519 !!!"
	got = checkStatusMap(CheckTemplate(context.Background(), bad, TemplateCheckOptions{NodeIP: "198.51.100.2"}))
	for name, want := range map[string]CheckStatus{
		"extra IPs": CheckWarn, "pull secret": CheckFail, "ssh public key": CheckFail, "node address": CheckFail,
	} {
		if got[name] != want {
			t.Errorf("%s = %s, want %s", name, got[name], want)
		}
	}
}

func TestCheckTemplateNames(t *testing.T) {
	prev := LookupHost
	t.Cleanup(func() { LookupHost = prev })
	LookupHost = func(host string) ([]string, error) {
		switch {
		case strings.HasPrefix(host, "api."):
			return []string{"192.0.2.32"}, nil
		case strings.HasPrefix(host, "api-int."):
			return []string{"192.0.2.10"}, nil
		}
		return nil, errors.New("no such host")
	}
	v := goodValues()
	v.ExtraIPs = []string{"192.0.2.32"}
	got := checkStatusMap(CheckTemplate(context.Background(), v, TemplateCheckOptions{FromDNS: true, NodeIP: "192.0.2.10"}))
	if got["dns api.spoke.example.com"] != CheckOK || got["dns api-int.spoke.example.com"] != CheckOK ||
		got["dns console-openshift-console.apps.spoke.example.com"] != CheckFail {
		t.Errorf("sno = %v", got)
	}
	v.ExtraIPs = nil
	got = checkStatusMap(CheckTemplate(context.Background(), v, TemplateCheckOptions{FromDNS: true, NodeIP: "192.0.2.10"}))
	if got["dns api.spoke.example.com"] != CheckFail {
		t.Errorf("stray = %v", got)
	}
	// Multi-node names point at VIPs, so they only have to resolve.
	v.Topology = "compact"
	got = checkStatusMap(CheckTemplate(context.Background(), v, TemplateCheckOptions{FromDNS: true, Cluster: "spoke"}))
	if got["dns api.spoke.example.com"] != CheckOK {
		t.Errorf("compact = %v", got)
	}
	v.Topology = "sno"
	got = checkStatusMap(CheckTemplate(context.Background(), v, TemplateCheckOptions{FromDNS: true}))
	if got["dns"] != CheckFail {
		t.Errorf("no node ip = %v", got)
	}
}

func TestCheckTemplateOnHub(t *testing.T) {
	okImage := func(context.Context, string, []byte) error { return nil }
	for _, tc := range []struct {
		name   string
		hub    *kube.Clients
		stated string
		want   map[string]CheckStatus
	}{
		{"good", hubWith("4.22.3", testImageSet("img4.22.1")), "4.22",
			map[string]CheckStatus{"image set": CheckOK, "release": CheckOK, "release image": CheckOK, "O-Cloud Manager": CheckOK}},
		{"two-part version", hubWith("4.22.3", testImageSet("img4.22.1")), "",
			map[string]CheckStatus{"release": CheckOK}},
		{"no operator", hubWith("", testImageSet("other")), "",
			map[string]CheckStatus{"image set": CheckFail, "O-Cloud Manager": CheckWarn}},
		{"unknown release", hubWith("3.1.0"), "",
			map[string]CheckStatus{"O-Cloud Manager": CheckFail}},
		{"other layout", hubWith("5.1.0"), "9.9",
			map[string]CheckStatus{"O-Cloud Manager": CheckFail}},
	} {
		got := checkStatusMap(CheckTemplate(context.Background(), goodValues(),
			TemplateCheckOptions{Clients: tc.hub, Images: okImage, OCMVersion: tc.stated}))
		for name, want := range tc.want {
			if got[name] != want {
				t.Errorf("%s: %s = %q, want %q", tc.name, name, got[name], want)
			}
		}
	}

	// A set that names no version cannot be compared with the release.
	v := goodValues()
	v.ImageSet = "nightly"
	got := checkStatusMap(CheckTemplate(context.Background(), v, TemplateCheckOptions{
		Clients: hubWith("4.22.3", testImageSet("nightly")),
		Images:  func(context.Context, string, []byte) error { return errors.New("manifest unknown") },
	}))
	if got["release"] != CheckWarn || got["release image"] != CheckFail {
		t.Errorf("nightly = %v", got)
	}

	failing := hubWith("4.22.3")
	failing.Dyn = failingList(t, "clusterimagesets")
	got = checkStatusMap(CheckTemplate(context.Background(), goodValues(), TemplateCheckOptions{Clients: failing}))
	if got["image set"] != CheckFail {
		t.Errorf("list error = %v", got)
	}
}

func TestCheckTemplateRejects(t *testing.T) {
	for name, tc := range map[string]struct {
		check  string
		status CheckStatus
		edit   func(*render.Values)
		nodeIP string
	}{
		"incomplete":       {check: "values", status: CheckFail, edit: func(v *render.Values) { v.ServerType = "" }},
		"bad domain":       {check: "base domain", status: CheckFail, edit: func(v *render.Values) { v.BaseDomain = "Not_A_Domain" }},
		"bad extra IP":     {check: "extra IPs", status: CheckFail, edit: func(v *render.Values) { v.ExtraIPs = []string{"nope"} }},
		"bad node IP":      {check: "node address", status: CheckFail, nodeIP: "nope"},
		"no auths":         {check: "pull secret", status: CheckFail, edit: func(v *render.Values) { v.PullSecret = `{"auths":{}}` }},
		"no key":           {check: "ssh public key", status: CheckWarn, edit: func(v *render.Values) { v.SSHPublicKey = "" }},
		"private key":      {check: "ssh public key", status: CheckFail, edit: func(v *render.Values) { v.SSHPublicKey = "-----BEGIN" }},
		"release mismatch": {check: "release", status: CheckFail, edit: func(v *render.Values) { v.Release = "4.21.0" }},
	} {
		v := goodValues()
		if tc.edit != nil {
			tc.edit(v)
		}
		got := checkStatusMap(CheckTemplate(context.Background(), v, TemplateCheckOptions{
			NodeIP: tc.nodeIP, Clients: hubWith("4.22.3", testImageSet("img4.22.1")),
		}))
		if got[tc.check] != tc.status {
			t.Errorf("%s: %s = %q, want %q", name, tc.check, got[tc.check], tc.status)
		}
	}
}
