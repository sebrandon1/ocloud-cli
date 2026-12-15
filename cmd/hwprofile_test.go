package cmd

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

const hardwareProfileYAML = `apiVersion: clcm.openshift.io/v1alpha1
kind: HardwareProfile
metadata:
  name: example-sno
  namespace: oran-o2ims
spec:
  bios:
    attributes:
      SysProfile: Custom
  biosFirmware:
    version: 2.7.5
    url: https://firmware.example.com/bios.bin
`

func hwProfileHub() *kube.Clients {
	profile := kubetest.Obj("clcm.openshift.io/v1alpha1", "HardwareProfile", "oran-o2ims", "example-sno", map[string]any{
		"spec": map[string]any{
			"bios":         map[string]any{"attributes": map[string]any{"SysProfile": "Custom"}},
			"biosFirmware": map[string]any{"version": "2.7.5", "url": "https://firmware.example.com/bios.bin"},
		},
	})
	rich := kubetest.Obj("clcm.openshift.io/v1alpha1", "HardwareProfile", "oran-o2ims", "rich", map[string]any{
		"spec": map[string]any{
			"bios":           map[string]any{"attributes": map[string]any{"SysProfile": "Custom"}},
			"nicFirmware":    []any{map[string]any{"version": "22.36"}},
			"firmwareImages": []any{"img-a"},
		},
	})
	used := kubetest.Obj("clcm.openshift.io/v1alpha1", "HardwareProfile", "oran-o2ims", "in-use", nil)
	node := kubetest.Obj("clcm.openshift.io/v1alpha1", "AllocatedNode", "oran-o2ims", "node-a", map[string]any{
		"status": map[string]any{"hwProfile": "in-use"},
	})
	return kubetest.Clients(nil, profile, rich, used, node)
}

func writeHardwareProfile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "profile.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestHardwareProfileList(t *testing.T) {
	useClients(t, hwProfileHub())
	out := mustRun(t, "hwprofile", "list")
	if !strings.Contains(out, "example-sno") || !strings.Contains(out, "in-use") {
		t.Errorf("list:\n%s", out)
	}
	var profiles []ocloud.HardwareProfileInfo
	if err := json.Unmarshal([]byte(mustRun(t, "hwprofile", "list", "-o", "json")), &profiles); err != nil || len(profiles) != 3 {
		t.Errorf("json = %v, %v", profiles, err)
	}
	if out := mustRun(t, "hwprofile", "list", "-o", "yaml"); !strings.Contains(out, "name: example-sno") {
		t.Errorf("yaml:\n%s", out)
	}
	useClients(t, kubetest.Clients(nil))
	if out := mustRun(t, "hwprofile", "list"); !strings.Contains(out, "(none)") {
		t.Errorf("empty:\n%s", out)
	}
}

func TestHardwareProfileShow(t *testing.T) {
	useClients(t, hwProfileHub())
	out := mustRun(t, "hwprofile", "show", "in-use")
	if !strings.Contains(out, "HardwareProfile in-use") || !strings.Contains(out, "AllocatedNode node-a") {
		t.Errorf("show:\n%s", out)
	}
	// NAMESPACE/NAME reports the same users as the bare name.
	out = mustRun(t, "hwprofile", "show", "oran-o2ims/in-use")
	if !strings.Contains(out, "AllocatedNode node-a") {
		t.Errorf("qualified show:\n%s", out)
	}
	out = mustRun(t, "hwprofile", "show", "rich")
	if !strings.Contains(out, "nic firmware:  22.36") || !strings.Contains(out, "firmware images: img-a") ||
		!strings.Contains(out, "SysProfile = Custom") {
		t.Errorf("rich show:\n%s", out)
	}
	mustRun(t, "hwprofile", "show", "example-sno")
	out = mustRun(t, "hwprofile", "show", "example-sno", "-o", "json")
	var info ocloud.HardwareProfileInfo
	if err := json.Unmarshal([]byte(out), &info); err != nil || info.Name != "example-sno" {
		t.Errorf("json = %s, %v", out, err)
	}
	if out := mustRun(t, "hwprofile", "show", "example-sno", "-o", "yaml"); !strings.Contains(out, "biosFirmwareVersion: 2.7.5") {
		t.Errorf("yaml:\n%s", out)
	}
	if _, err := run(t, "hwprofile", "show", "absent"); err == nil {
		t.Error("absent: expected an error")
	}

	// --export prints a manifest, as YAML or JSON.
	if out := mustRun(t, "hwprofile", "show", "example-sno", "--export"); !strings.Contains(out, "kind: HardwareProfile") ||
		strings.Contains(out, "usedBy") {
		t.Errorf("export:\n%s", out)
	}
	var manifest map[string]any
	out = mustRun(t, "hwprofile", "show", "example-sno", "--export", "-o", "json")
	if err := json.Unmarshal([]byte(out), &manifest); err != nil || manifest["kind"] != "HardwareProfile" || manifest["status"] != nil {
		t.Errorf("export json = %s, %v", out, err)
	}
}

func TestHardwareProfileApply(t *testing.T) {
	c := hwProfileHub()
	useClients(t, c)
	file := writeHardwareProfile(t, hardwareProfileYAML)

	// The existing example-sno has the same spec, so apply changes nothing.
	out := mustRun(t, "hwprofile", "apply", "-f", file, "--dry-run")
	if strings.Contains(out, "FAIL") || !strings.Contains(out, "unchanged") || !strings.Contains(out, "bios") {
		t.Errorf("dry run:\n%s", out)
	}
	out = mustRun(t, "hwprofile", "apply", "-f", file)
	if !strings.Contains(out, "unchanged") {
		t.Errorf("apply:\n%s", out)
	}

	// A new name is created.
	created := writeHardwareProfile(t, strings.Replace(hardwareProfileYAML, "name: example-sno", "name: another", 1))
	if out := mustRun(t, "hwprofile", "apply", "-f", created); !strings.Contains(out, "created") {
		t.Errorf("create:\n%s", out)
	}
	if out := mustRun(t, "hwprofile", "apply", "-f", created, "--dry-run"); !strings.Contains(out, "unchanged") {
		t.Errorf("create dry run:\n%s", out)
	}

	bad := writeHardwareProfile(t, strings.Replace(hardwareProfileYAML, "url: https://firmware.example.com/bios.bin", "url: bios.bin", 1))
	if _, err := run(t, "hwprofile", "apply", "-f", bad); err == nil || !errors.Is(err, errChecksFailed) {
		t.Errorf("bad profile: %v", err)
	}
	if _, err := run(t, "hwprofile", "apply", "-f", writeHardwareProfile(t, "not: yaml")); err == nil {
		t.Error("bad yaml: expected an error")
	}
}

func TestHardwareProfileDelete(t *testing.T) {
	c := hwProfileHub()
	useClients(t, c)
	if _, err := run(t, "hwprofile", "delete", "example-sno"); err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Errorf("no confirm: %v", err)
	}
	out := mustRun(t, "hwprofile", "delete", "example-sno", "--dry-run")
	if !strings.Contains(out, "would delete") {
		t.Errorf("dry run:\n%s", out)
	}
	if _, err := run(t, "hwprofile", "delete", "in-use", "--confirm"); err == nil || !strings.Contains(err.Error(), "still used by") {
		t.Errorf("in use: %v", err)
	}
	// The refusal must also fire for a NAMESPACE/NAME reference.
	if _, err := run(t, "hwprofile", "delete", "oran-o2ims/in-use", "--confirm"); err == nil || !strings.Contains(err.Error(), "still used by") {
		t.Errorf("in use, qualified: %v", err)
	}
	if out := mustRun(t, "hwprofile", "delete", "example-sno", "--confirm"); !strings.Contains(out, "deleted") {
		t.Errorf("delete:\n%s", out)
	}
	if _, err := run(t, "hwprofile", "delete", "absent", "--confirm"); err == nil {
		t.Error("absent: expected an error")
	}
}

func TestFirmwareCatalogGate(t *testing.T) {
	useClients(t, hwProfileHub())
	if _, err := run(t, "firmware", "catalog", "list"); err == nil || !strings.Contains(err.Error(), "only on 5.x") {
		t.Errorf("list on 4.22: %v", err)
	}
	if _, err := run(t, "firmware", "catalog", "show", "any"); err == nil || !strings.Contains(err.Error(), "only on 5.x") {
		t.Errorf("show on 4.22: %v", err)
	}
}

func TestFirmwareCatalogCommands(t *testing.T) {
	// A 5.1 hub serves FirmwareCatalogs.
	csv := kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "oran-o2ims", "o-cloud-manager.v5.1.0", map[string]any{
		"spec": map[string]any{"version": "5.1.0"}, "status": map[string]any{"phase": "Succeeded"},
	})
	catalog := kubetest.Obj("clcm.openshift.io/v1alpha1", "FirmwareCatalog", "oran-o2ims", "dell", map[string]any{
		"spec": map[string]any{"images": []any{
			map[string]any{"name": "dell-bios-2.7.5", "component": "bios", "version": "2.7.5"},
		}},
		"status": map[string]any{"imageStatuses": []any{map[string]any{"name": "dell-bios-2.7.5", "valid": true}}},
	})
	useClients(t, kubetest.Clients([]runtime.Object{}, csv, catalog))
	out := mustRun(t, "firmware", "catalog", "list")
	if !strings.Contains(out, "dell") || !strings.Contains(out, "NAMESPACE") || !strings.Contains(out, "oran-o2ims") {
		t.Errorf("list:\n%s", out)
	}
	var catalogs []ocloud.FirmwareCatalogInfo
	if err := json.Unmarshal([]byte(mustRun(t, "firmware", "catalog", "list", "-o", "json")), &catalogs); err != nil || len(catalogs) != 1 {
		t.Errorf("json = %v, %v", catalogs, err)
	}
	if out := mustRun(t, "firmware", "catalog", "list", "-o", "yaml"); !strings.Contains(out, "name: dell") {
		t.Errorf("yaml:\n%s", out)
	}
	out = mustRun(t, "firmware", "catalog", "show", "dell")
	if !strings.Contains(out, "dell-bios-2.7.5") || !strings.Contains(out, "valid=true") {
		t.Errorf("show:\n%s", out)
	}
	// The namespace defaults to the one O-Cloud Manager is installed in.
	mustRun(t, "firmware", "catalog", "show", "dell", "-n", "oran-o2ims")
	mustRun(t, "firmware", "catalog", "show", "oran-o2ims/dell")
	mustRun(t, "firmware", "catalog", "show", "oran-o2ims/dell", "-n", "oran-o2ims")
	if _, err := run(t, "firmware", "catalog", "show", "oran-o2ims/dell", "-n", "other-ns"); err == nil ||
		!strings.Contains(err.Error(), "but --namespace is other-ns") {
		t.Errorf("conflicting namespaces: %v", err)
	}
	if _, err := run(t, "firmware", "catalog", "show", "a/b/c"); err == nil || !strings.Contains(err.Error(), "expected namespace/name") {
		t.Errorf("malformed ref: %v", err)
	}
	if _, err := run(t, "firmware", "catalog", "show", "dell", "-n", "other-ns"); err == nil ||
		!strings.Contains(err.Error(), "found in oran-o2ims") {
		t.Errorf("other namespace: %v", err)
	}
	mustRun(t, "firmware", "catalog", "show", "dell", "-o", "json")
	mustRun(t, "firmware", "catalog", "show", "dell", "-o", "yaml")
	if _, err := run(t, "firmware", "catalog", "show", "absent"); err == nil {
		t.Error("absent: expected an error")
	}
}

func TestHardwareProfileClientErrors(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no hub") }
	t.Cleanup(func() { newClients = prev })
	file := writeHardwareProfile(t, hardwareProfileYAML)
	for _, args := range [][]string{
		{"hwprofile", "list"}, {"hwprofile", "show", "x"}, {"hwprofile", "apply", "-f", file},
		{"hwprofile", "delete", "x", "--confirm"}, {"firmware", "catalog", "list"}, {"firmware", "catalog", "show", "x"},
	} {
		if _, err := run(t, args...); err == nil || !strings.Contains(err.Error(), "no hub") {
			t.Errorf("%v: err = %v", args, err)
		}
	}
}

func TestHardwareProfileListErrors(t *testing.T) {
	c := hwProfileHub()
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("list", "hardwareprofiles", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom")
	})
	useClients(t, c)
	for _, args := range [][]string{{"hwprofile", "list"}, {"hwprofile", "show", "x"}, {"hwprofile", "delete", "x", "--confirm"}} {
		if _, err := run(t, args...); err == nil {
			t.Errorf("%v: expected an error", args)
		}
	}
}

func TestFirmwareCatalogErrors(t *testing.T) {
	csv := kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "oran-o2ims", "o-cloud-manager.v5.1.0", map[string]any{
		"spec": map[string]any{"version": "5.1.0"}, "status": map[string]any{"phase": "Succeeded"},
	})
	c := kubetest.Clients([]runtime.Object{}, csv)
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("list", "firmwarecatalogs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom")
	})
	d.PrependReactor("get", "firmwarecatalogs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom")
	})
	useClients(t, c)
	for _, args := range [][]string{{"firmware", "catalog", "list"}, {"firmware", "catalog", "show", "x"}} {
		if _, err := run(t, args...); err == nil {
			t.Errorf("%v: expected an error", args)
		}
	}

	// No catalogs at all.
	useClients(t, kubetest.Clients([]runtime.Object{}, csv))
	if out := mustRun(t, "firmware", "catalog", "list"); !strings.Contains(out, "(none)") {
		t.Errorf("empty:\n%s", out)
	}
}
