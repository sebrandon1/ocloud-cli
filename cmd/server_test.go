package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

const serverLabYAML = `location:
  name: example-location
  address: 1 Example Way
site:
  name: example-site
pool:
  name: example-pool
servers:
  - name: example-server-1
    serverType: example-type
    bootMACAddress: 02:00:00:00:00:01
    bmc:
      address: redfish-virtualmedia+https://192.0.2.10/redfish/v1/Systems/1
      credentialsFile: creds.yaml
`

func writeServerLabFile(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "lab.yaml")
	if err := os.WriteFile(path, []byte(serverLabYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "creds.yaml"), []byte("username: admin\npassword: hunter2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func fakeServer() runtime.Object {
	return kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "example-pool", "example-server-1", map[string]any{
		"metadata": map[string]any{"labels": map[string]any{
			"resources.clcm.openshift.io/resourcePoolName":   "example-pool",
			"resourceselector.clcm.openshift.io/server-type": "example-type",
		}},
		"spec":   map[string]any{"online": false},
		"status": map[string]any{"provisioning": map[string]any{"state": "available"}},
	})
}

func TestServerAdd(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	out := mustRun(t, "server", "add", "-f", writeServerLabFile(t))
	for _, want := range []string{"created", "BareMetalHost", "example-server-1", "bmc-secret-example-server-1"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestServerAddDryRun(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	out := mustRun(t, "server", "add", "--dry-run", "-f", writeServerLabFile(t))
	if !strings.Contains(out, "would create") {
		t.Errorf("output = %s", out)
	}
}

func TestServerList(t *testing.T) {
	useClients(t, kubetest.Clients(nil, fakeServer()))
	out := mustRun(t, "server", "list")
	for _, want := range []string{"NAMESPACE", "example-server-1", "available", "example-pool"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestServerListEmpty(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	if out := mustRun(t, "server", "list"); !strings.Contains(out, "(none)") {
		t.Errorf("output = %s", out)
	}
}

func TestServerShow(t *testing.T) {
	useClients(t, kubetest.Clients(nil, fakeServer()))

	out := mustRun(t, "server", "show", "example-server-1")
	if !strings.Contains(out, "example-server-1") || !strings.Contains(out, "available") {
		t.Errorf("table = %s", out)
	}

	raw := mustRun(t, "server", "show", "example-server-1", "-o", "json")
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		t.Fatalf("decoding json: %v", err)
	}
	if obj["kind"] != "BareMetalHost" {
		t.Errorf("kind = %v", obj["kind"])
	}
}

func TestServerShowNotFound(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	if _, err := run(t, "server", "show", "absent"); err == nil {
		t.Error("expected an error")
	}
}

func TestServerInspectWait(t *testing.T) {
	// Without HardwareData the command still succeeds and only warns.
	useClients(t, kubetest.Clients(nil, fakeServer()))
	out := mustRun(t, "server", "inspect-wait", "example-server-1")
	if !strings.Contains(out, "available") || strings.Contains(out, "CPU:") {
		t.Errorf("output = %s", out)
	}
}

func fakeHardware() runtime.Object {
	return kubetest.Obj("metal3.io/v1alpha1", "HardwareData", "example-pool", "example-server-1", map[string]any{
		"spec": map[string]any{"hardware": map[string]any{
			"cpu":          map[string]any{"model": "Example CPU", "count": int64(8)},
			"ramMebibytes": int64(16384),
			"storage":      []any{map[string]any{"name": "/dev/sda", "sizeBytes": int64(100 << 30), "alternateNames": []any{"/dev/disk/by-path/pci-0"}}},
			"nics":         []any{map[string]any{"name": "eno1", "mac": "02:00:00:00:00:01", "ip": "192.0.2.10"}},
		}},
	})
}

func TestServerInspectWaitHardware(t *testing.T) {
	useClients(t, kubetest.Clients(nil, fakeServer(), fakeHardware()))
	out := mustRun(t, "server", "inspect-wait", "example-server-1")
	for _, want := range []string{"available", "Example CPU, 8 threads", "16 GiB", "/dev/disk/by-path/pci-0", "eno1"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	out = mustRun(t, "server", "inspect-wait", "example-server-1", "-o", "json")
	if !strings.Contains(out, `"cpuThreads": 8`) {
		t.Errorf("json = %s", out)
	}
	out = mustRun(t, "server", "inspect-wait", "example-server-1", "-o", "yaml")
	if !strings.Contains(out, "ramGiB: 16") {
		t.Errorf("yaml = %s", out)
	}
}

func TestServerRemoveNeedsConfirm(t *testing.T) {
	useClients(t, kubetest.Clients(nil, fakeServer()))
	_, err := run(t, "server", "remove", "-f", writeServerLabFile(t))
	if err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Errorf("err = %v", err)
	}
}

func TestServerRemove(t *testing.T) {
	useClients(t, kubetest.Clients(nil, fakeServer()))
	out := mustRun(t, "server", "remove", "-f", writeServerLabFile(t), "--confirm")
	if !strings.Contains(out, "deleted") || !strings.Contains(out, "BareMetalHost") {
		t.Errorf("output = %s", out)
	}
}

func TestServerRemoveProvisioned(t *testing.T) {
	obj := kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "example-pool", "example-server-1", map[string]any{
		"status": map[string]any{"provisioning": map[string]any{"state": "provisioned"}},
	})
	useClients(t, kubetest.Clients(nil, obj))
	_, err := run(t, "server", "remove", "-f", writeServerLabFile(t), "--confirm")
	if err == nil || !strings.Contains(err.Error(), "deprovision") {
		t.Errorf("err = %v", err)
	}
}

func TestServerImportBadFormat(t *testing.T) {
	_, err := run(t, "server", "import", "--from-clusterinstance", "noname", "--pool", "p")
	if err == nil || !strings.Contains(err.Error(), "namespace/name") {
		t.Errorf("err = %v", err)
	}
}

func TestServerImport(t *testing.T) {
	ci := kubetest.Obj("siteconfig.open-cluster-management.io/v1alpha1", "ClusterInstance", "cluster-a", "ci",
		map[string]any{"spec": map[string]any{"nodes": []any{
			map[string]any{
				"hostName":           "node-1",
				"bmcAddress":         "redfish-virtualmedia+https://192.0.2.20/redfish/v1/Systems/1",
				"bmcCredentialsName": map[string]any{"name": "node-bmc"},
				"bootMACAddress":     "02:00:00:00:00:02",
			},
		}}})
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "node-bmc", Namespace: "cluster-a"},
		Data:       map[string][]byte{"username": []byte("admin"), "password": []byte("hunter2")},
	}
	useClients(t, kubetest.Clients([]runtime.Object{secret}, ci))

	out := mustRun(t, "server", "import", "--from-clusterinstance", "cluster-a/ci", "--pool", "pool-a")
	if !strings.Contains(out, "BareMetalHost") || !strings.Contains(out, "node-1") {
		t.Errorf("output = %s", out)
	}
}

func TestServerJSON(t *testing.T) {
	useClients(t, kubetest.Clients(nil, fakeServer()))
	out := mustRun(t, "server", "list", "-o", "json")
	var servers []ocloud.Server
	if err := json.Unmarshal([]byte(out), &servers); err != nil {
		t.Fatalf("decoding json: %v", err)
	}
	if len(servers) != 1 || servers[0].Name != "example-server-1" {
		t.Errorf("servers = %+v", servers)
	}
}
