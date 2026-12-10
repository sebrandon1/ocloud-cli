package ocloud

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

const serverLab = `location:
  name: example-location
  address: 1 Example Way
site:
  name: example-site
pool:
  name: example-pool
servers:
  - name: example-server-1
    description: Example host
    serverType: example-type
    bootMACAddress: 02:00:00:00:00:01
    bootInterface: ens3f0
    bmc:
      address: redfish-virtualmedia+https://192.0.2.10/redfish/v1/Systems/1
      credentialsFile: creds.yaml
      insecureTLS: true
    network:
      nodeIP: 192.0.2.10
      prefixLength: 24
      gateway: 192.0.2.1
      dns:
        - 192.0.2.2
`

// writeServerLab writes a lab.yaml and its credentials file.
func writeServerLab(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "lab.yaml")
	if err := os.WriteFile(path, []byte(serverLab), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "creds.yaml"), []byte("username: admin\npassword: hunter2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestServerValidate(t *testing.T) {
	valid := ServerConfig{
		Name:           "srv-1",
		BootMACAddress: "02:00:00:00:00:01",
		BMC:            BMCConfig{Address: "redfish-virtualmedia+https://192.0.2.10/redfish/v1/Systems/1", CredentialsFile: "c.yaml"},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid server rejected: %v", err)
	}

	cases := map[string]func(*ServerConfig){
		"name":          func(s *ServerConfig) { s.Name = "" },
		"bad name":      func(s *ServerConfig) { s.Name = "Bad_Name" },
		"address":       func(s *ServerConfig) { s.BMC.Address = "" },
		"credentials":   func(s *ServerConfig) { s.BMC.CredentialsFile = "" },
		"boot identity": func(s *ServerConfig) { s.BootMACAddress = ""; s.BootInterface = "" },
		"network iface": func(s *ServerConfig) {
			s.Network = &NetworkConfig{NodeIP: "192.0.2.1", PrefixLength: 24, Gateway: "192.0.2.254"}
		},
		"network fields": func(s *ServerConfig) {
			s.BootInterface = "ens3f0"
			s.Network = &NetworkConfig{}
		},
	}
	for name, mutate := range cases {
		s := valid
		mutate(&s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestNMPState(t *testing.T) {
	n := &NetworkConfig{NodeIP: "192.0.2.10", PrefixLength: 24, Gateway: "192.0.2.1", DNS: []string{"192.0.2.2"}}
	out, err := n.nmstate("ens3f0")
	if err != nil {
		t.Fatalf("nmstate: %v", err)
	}
	for _, want := range []string{"name: ens3f0", "ip: 192.0.2.10", "prefix-length: 24", "next-hop-address: 192.0.2.1", "192.0.2.2"} {
		if !strings.Contains(out, want) {
			t.Errorf("nmstate missing %q:\n%s", want, out)
		}
	}
}

func TestDesiredBMH(t *testing.T) {
	s := &ServerConfig{
		Name:           "srv-1",
		Description:    "Example host",
		ServerType:     "example-type",
		BootMACAddress: "02:00:00:00:00:01",
		BootInterface:  "ens3f0",
		BMC:            BMCConfig{Address: "redfish-virtualmedia+https://192.0.2.10/redfish/v1/Systems/1", InsecureTLS: true},
	}
	u := desiredBMH(s, "example-pool", "nmstate")
	if u.GetNamespace() != "example-pool" || u.GetName() != "srv-1" {
		t.Errorf("metadata = %s/%s", u.GetNamespace(), u.GetName())
	}
	labels := u.GetLabels()
	if labels[labelResourcePool] != "example-pool" || labels[labelServerType] != "example-type" || labels[labelBootIface] != "ens3f0" {
		t.Errorf("labels = %v", labels)
	}
	if u.GetAnnotations()[annoDescription] != "Example host" {
		t.Errorf("annotations = %v", u.GetAnnotations())
	}
}

func TestAddServers(t *testing.T) {
	cfg, err := LoadLab(writeServerLab(t))
	if err != nil {
		t.Fatalf("LoadLab: %v", err)
	}
	c := kubetest.Clients(nil)

	results, err := AddServers(context.Background(), c, cfg, nil, false)
	if err != nil {
		t.Fatalf("AddServers: %v", err)
	}
	for _, r := range results {
		if r.Action != "created" {
			t.Errorf("%s/%s action = %q, want created", r.Kind, r.Name, r.Action)
		}
	}

	bmh, server, err := GetServer(context.Background(), c.Dyn, "example-pool", "example-server-1")
	if err != nil {
		t.Fatalf("GetServer: %v", err)
	}
	if server.Pool != "example-pool" || server.Type != "example-type" {
		t.Errorf("server = %+v", server)
	}
	spec, _, _ := unstructured.NestedMap(bmh.Object, "spec")
	if spec["preprovisioningNetworkDataName"] != "network-data-example-server-1" {
		t.Errorf("spec = %v", spec)
	}

	// Secrets exist with the credentials read from the file.
	secret, err := c.Kube.CoreV1().Secrets("example-pool").Get(context.Background(), "bmc-secret-example-server-1", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("BMC secret: %v", err)
	}
	if string(secret.Data["username"]) != "admin" || string(secret.Data["password"]) != "hunter2" {
		t.Errorf("secret data = %v", secret.Data)
	}

	// A second add changes nothing.
	results, err = AddServers(context.Background(), c, cfg, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if r.Action != "unchanged" {
			t.Errorf("%s/%s action = %q, want unchanged", r.Kind, r.Name, r.Action)
		}
	}
}

func TestAddServersDryRun(t *testing.T) {
	cfg, err := LoadLab(writeServerLab(t))
	if err != nil {
		t.Fatal(err)
	}
	c := kubetest.Clients(nil)
	results, err := AddServers(context.Background(), c, cfg, []string{"example-server-1"}, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if r.Action != "would create" {
			t.Errorf("%s action = %q", r.Kind, r.Action)
		}
	}
	if _, _, err := GetServer(context.Background(), c.Dyn, "example-pool", "example-server-1"); err == nil {
		t.Error("dry run must not create the BMH")
	}
}

func TestAddServersUnknownName(t *testing.T) {
	cfg, _ := LoadLab(writeServerLab(t))
	if _, err := AddServers(context.Background(), kubetest.Clients(nil), cfg, []string{"absent"}, false); err == nil {
		t.Error("expected an error for an unknown server name")
	}
}

func TestAddServersKeepsPower(t *testing.T) {
	cfg, err := LoadLab(writeServerLab(t))
	if err != nil {
		t.Fatalf("LoadLab: %v", err)
	}
	ctx := context.Background()
	c := kubetest.Clients(nil)
	if _, err := AddServers(ctx, c, cfg, nil, false); err != nil {
		t.Fatalf("AddServers: %v", err)
	}
	hosts := c.Dyn.Resource(kube.GVRBareMetalHost).Namespace("example-pool")
	bmh, err := hosts.Get(ctx, "example-server-1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedField(bmh.Object, true, "spec", "online"); err != nil {
		t.Fatal(err)
	}
	if _, err := hosts.Update(ctx, bmh, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	for _, dryRun := range []bool{true, false} {
		results, err := AddServers(ctx, c, cfg, nil, dryRun)
		if err != nil {
			t.Fatalf("AddServers: %v", err)
		}
		for _, r := range results {
			if r.Action != "unchanged" {
				t.Errorf("dryRun=%v: %s/%s action = %q, want unchanged", dryRun, r.Kind, r.Name, r.Action)
			}
		}
	}
	_, server, err := GetServer(ctx, c.Dyn, "example-pool", "example-server-1")
	if err != nil {
		t.Fatal(err)
	}
	if !server.Online {
		t.Error("a second add powered the host off")
	}
}

func bmhObj(namespace, name, state string) runtime.Object {
	return kubetest.Obj(bmhAPIVersion, "BareMetalHost", namespace, name, map[string]any{
		"metadata": map[string]any{
			"labels": map[string]any{labelResourcePool: namespace, labelServerType: "example-type"},
		},
		"spec":   map[string]any{"online": false},
		"status": map[string]any{"provisioning": map[string]any{"state": state}, "poweredOn": true},
	})
}

func TestListServers(t *testing.T) {
	c := kubetest.Clients(nil,
		bmhObj("pool-a", "srv-a", "available"),
		bmhObj("pool-b", "srv-b", "provisioned"),
	)
	servers, err := ListServers(context.Background(), c.Dyn, "")
	if err != nil {
		t.Fatalf("ListServers: %v", err)
	}
	if len(servers) != 2 || servers[0].Name != "srv-a" {
		t.Errorf("servers = %+v", servers)
	}
	if !servers[0].PoweredOn {
		t.Error("poweredOn not read")
	}

	servers, err = ListServers(context.Background(), c.Dyn, "pool-b")
	if err != nil {
		t.Fatal(err)
	}
	if len(servers) != 1 || servers[0].State != "provisioned" {
		t.Errorf("filtered = %+v", servers)
	}
}

func TestGetServerAmbiguous(t *testing.T) {
	c := kubetest.Clients(nil,
		bmhObj("pool-a", "srv", "available"),
		bmhObj("pool-b", "srv", "available"),
	)
	if _, _, err := GetServer(context.Background(), c.Dyn, "", "srv"); err == nil {
		t.Error("expected an ambiguity error")
	}
	if _, _, err := GetServer(context.Background(), c.Dyn, "", "absent"); err == nil {
		t.Error("expected a not-found error")
	}
	if _, s, err := GetServer(context.Background(), c.Dyn, "pool-b", "srv"); err != nil || s.Namespace != "pool-b" {
		t.Errorf("scoped Get = %+v, %v", s, err)
	}
}

func TestRemoveServers(t *testing.T) {
	cfg, _ := LoadLab(writeServerLab(t))
	c := kubetest.Clients(nil)
	if _, err := AddServers(context.Background(), c, cfg, nil, false); err != nil {
		t.Fatal(err)
	}

	results, err := RemoveServers(context.Background(), c, cfg, nil, false)
	if err != nil {
		t.Fatalf("RemoveServers: %v", err)
	}
	if results[0].Kind != "BareMetalHost" || results[0].Action != "deleted" {
		t.Errorf("results = %+v", results)
	}
	if _, _, err := GetServer(context.Background(), c.Dyn, "example-pool", "example-server-1"); err == nil {
		t.Error("BMH was not deleted")
	}
}

func TestRemoveServersRefusesProvisioned(t *testing.T) {
	cfg, _ := LoadLab(writeServerLab(t))
	for _, state := range []string{"provisioned", "externally provisioned"} {
		c := kubetest.Clients(nil, bmhObj("example-pool", "example-server-1", state))
		if _, err := RemoveServers(context.Background(), c, cfg, nil, false); err == nil || !strings.Contains(err.Error(), "deprovision") {
			t.Errorf("%s: err = %v", state, err)
		}
	}
}

func TestRemoveServersDryRun(t *testing.T) {
	cfg, _ := LoadLab(writeServerLab(t))
	c := kubetest.Clients(nil, bmhObj("example-pool", "example-server-1", "available"))
	results, err := RemoveServers(context.Background(), c, cfg, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if results[0].Action != "would delete" {
		t.Errorf("results = %+v", results)
	}
}

func TestWaitForAvailable(t *testing.T) {
	c := kubetest.Clients(nil, bmhObj("pool-a", "srv", "available"))
	var states []string
	server, err := WaitForAvailable(context.Background(), c.Dyn, "pool-a", "srv", time.Second,
		func(s Server) { states = append(states, s.State) })
	if err != nil {
		t.Fatalf("WaitForAvailable: %v", err)
	}
	if server.State != "available" || len(states) != 1 {
		t.Errorf("server = %+v, states = %v", server, states)
	}
}

func TestWaitForAvailableTimeout(t *testing.T) {
	c := kubetest.Clients(nil, bmhObj("pool-a", "srv", "registering"))
	_, err := WaitForAvailable(context.Background(), c.Dyn, "pool-a", "srv", 20*time.Millisecond, nil)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("err = %v", err)
	}
}

func TestImportFromClusterInstance(t *testing.T) {
	ci := kubetest.Obj("siteconfig.open-cluster-management.io/v1alpha1", "ClusterInstance", "cluster-a", "ci",
		map[string]any{"spec": map[string]any{"nodes": []any{
			map[string]any{
				"hostName":           "node-1",
				"bmcAddress":         "redfish-virtualmedia+https://192.0.2.20/redfish/v1/Systems/1",
				"bmcCredentialsName": map[string]any{"name": "node-1-bmc"},
				"bootMACAddress":     "02:00:00:00:00:02",
				"nodeNetwork": map[string]any{
					"config": "interfaces:\n- name: ens3f0\n",
					"interfaces": []any{
						map[string]any{"name": "ens3f0", "macAddress": "02:00:00:00:00:02"},
					},
				},
			},
		}}})
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "node-1-bmc", Namespace: "cluster-a"},
		Data:       map[string][]byte{"username": []byte("admin"), "password": []byte("hunter2")},
	}
	c := kubetest.Clients([]runtime.Object{secret}, ci)

	results, err := ImportFromClusterInstance(context.Background(), c, ImportOptions{
		ClusterInstanceNamespace: "cluster-a",
		ClusterInstanceName:      "ci",
		Pool:                     "pool-a",
		ServerType:               "example-type",
	})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if len(results) == 0 {
		t.Fatal("no results")
	}
	_, server, err := GetServer(context.Background(), c.Dyn, "pool-a", "node-1")
	if err != nil {
		t.Fatalf("imported BMH: %v", err)
	}
	if server.Pool != "pool-a" || server.Type != "example-type" {
		t.Errorf("server = %+v", server)
	}
}

func TestImportErrors(t *testing.T) {
	opts := ImportOptions{ClusterInstanceNamespace: "ns", ClusterInstanceName: "absent", Pool: "p"}
	if _, err := ImportFromClusterInstance(context.Background(), kubetest.Clients(nil), opts); err == nil {
		t.Error("expected an error for a missing ClusterInstance")
	}
}

func TestAddServersRefusesSharedBMC(t *testing.T) {
	cfg, err := LoadLab(writeServerLab(t))
	if err != nil {
		t.Fatal(err)
	}
	ztp := kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "example-ztp", "old-node", map[string]any{
		"spec": map[string]any{"bmc": map[string]any{"address": "idrac-virtualmedia+https://192.0.2.10/redfish/v1/Systems/1"}},
	})
	c := kubetest.Clients(nil, ztp)
	_, err = AddServers(context.Background(), c, cfg, nil, false)
	if err == nil || !strings.Contains(err.Error(), "example-ztp/old-node") {
		t.Fatalf("err = %v", err)
	}
	// Nothing was created before the refusal.
	if _, err := c.Kube.CoreV1().Secrets("example-pool").Get(context.Background(), "bmc-secret-example-server-1", metav1.GetOptions{}); err == nil {
		t.Error("secret created despite the conflict")
	}
}

func TestAddServersOtherSystemOnSharedEmulator(t *testing.T) {
	cfg, err := LoadLab(writeServerLab(t))
	if err != nil {
		t.Fatal(err)
	}
	other := kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "example-other", "vm", map[string]any{
		"spec": map[string]any{"bmc": map[string]any{"address": "redfish-virtualmedia+https://192.0.2.10/redfish/v1/Systems/2"}},
	})
	if _, err := AddServers(context.Background(), kubetest.Clients(nil, other), cfg, nil, false); err != nil {
		t.Fatalf("AddServers: %v", err)
	}
}

func TestNetworkDataSecretNotNamedAfterBMH(t *testing.T) {
	cfg, err := LoadLab(writeServerLab(t))
	if err != nil {
		t.Fatal(err)
	}
	u := desiredBMH(&cfg.Servers[0], "example-pool", "nmstate")
	name, _, _ := unstructured.NestedString(u.Object, "spec", "preprovisioningNetworkDataName")
	// A Secret named after the BMH collides with the IBI DataImage Secret.
	if name == u.GetName() || name == "" {
		t.Errorf("preprovisioningNetworkDataName = %q", name)
	}
}

func TestCheckBMCConflictErrors(t *testing.T) {
	ctx := context.Background()
	bad := &ServerConfig{Name: "example-server-1", BMC: BMCConfig{Address: "not a url"}}
	if err := checkBMCConflict(ctx, kubetest.Clients(nil).Dyn, bad, "example-pool"); err == nil || !strings.Contains(err.Error(), "invalid BMC address") {
		t.Errorf("invalid address err = %v", err)
	}

	// Hosts with unparsable addresses are skipped, not treated as conflicts.
	junk := kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "other", "junk", map[string]any{
		"spec": map[string]any{"bmc": map[string]any{"address": "::"}},
	})
	good := &ServerConfig{Name: "example-server-1", BMC: BMCConfig{Address: "redfish+https://192.0.2.10/redfish/v1/Systems/1"}}
	if err := checkBMCConflict(ctx, kubetest.Clients(nil, junk).Dyn, good, "example-pool"); err != nil {
		t.Errorf("junk address err = %v", err)
	}
}

func TestAddServersNetworkDataFormatting(t *testing.T) {
	cfg, err := LoadLab(writeServerLab(t))
	if err != nil {
		t.Fatalf("LoadLab: %v", err)
	}
	want, err := cfg.Servers[0].Network.nmstate("ens3f0")
	if err != nil {
		t.Fatal(err)
	}
	// The same document with other key order, indentation and a comment.
	const reformatted = `# written by hand
routes:
    config:
        - {table-id: 254, next-hop-interface: ens3f0, next-hop-address: 192.0.2.1, destination: 0.0.0.0/0}
dns-resolver: {config: {server: ["192.0.2.2"]}}
interfaces:
    - state: up
      type: ethernet
      name: ens3f0
      ipv6: {enabled: false}
      ipv4: {dhcp: false, enabled: true, address: [{prefix-length: 24, ip: 192.0.2.10}]}
`
	cases := map[string]struct {
		stored string
		same   bool
		legacy bool
		other  bool
	}{
		"formatting only":    {reformatted, true, false, false},
		"other address":      {strings.Replace(reformatted, "ip: 192.0.2.10", "ip: 192.0.2.11", 1), false, false, false},
		"not YAML":           {"interfaces: [", false, false, false},
		"legacy nmstate key": {reformatted, false, true, false},
		"no nmstate key":     {reformatted, false, false, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			c := kubetest.Clients(nil)
			if _, err := AddServers(ctx, c, cfg, nil, false); err != nil {
				t.Fatalf("AddServers: %v", err)
			}
			secrets := c.Kube.CoreV1().Secrets("example-pool")
			secret, err := secrets.Get(ctx, "network-data-example-server-1", metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			secret.Data = map[string][]byte{
				"nmstate":     []byte(tc.stored),
				"networkData": []byte(tc.stored),
			}
			if tc.legacy {
				secret.Data = map[string][]byte{"nmstate": []byte(tc.stored)}
			}
			if tc.other {
				secret.Data = map[string][]byte{"unrelated": []byte(tc.stored)}
			}
			if _, err := secrets.Update(ctx, secret, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}

			for _, dryRun := range []bool{true, false} {
				wantAction, wantData := "unchanged", tc.stored
				if !tc.same {
					wantAction = "would update"
					if !dryRun {
						wantAction, wantData = "updated", want
					}
				}
				results, err := AddServers(ctx, c, cfg, nil, dryRun)
				if err != nil {
					t.Fatalf("AddServers: %v", err)
				}
				for _, r := range results {
					if r.Name == secret.Name && string(r.Action) != wantAction {
						t.Errorf("dryRun=%v: action = %q, want %q", dryRun, r.Action, wantAction)
					}
				}
				got, err := secrets.Get(ctx, secret.Name, metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if !tc.other && string(got.Data["nmstate"]) != wantData {
					t.Errorf("dryRun=%v: stored nmstate =\n%s", dryRun, got.Data["nmstate"])
				}
				if !tc.same && !dryRun && string(got.Data["networkData"]) != wantData {
					t.Errorf("dryRun=%v: stored networkData =\n%s", dryRun, got.Data["networkData"])
				}
			}
		})
	}
}
