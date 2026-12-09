package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/go-toolbox/yamlx"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

const ztpSpoke = "spoke"

// spokeHub is a GitOps ZTP spoke with one host and one managing Argo app.
func spokeHub() *kube.Clients {
	ci := kubetest.Obj("siteconfig.open-cluster-management.io/v1alpha1", "ClusterInstance", ztpSpoke, ztpSpoke, map[string]any{
		"spec": map[string]any{
			"pullSecretRef": map[string]any{"name": "pull-secret"},
			"nodes": []any{map[string]any{
				"hostName": "host-a", "bmcAddress": "idrac-virtualmedia://bmc.example.com/redfish/v1/Systems/1",
				"bmcCredentialsName": map[string]any{"name": "bmc-a"},
			}},
		},
	})
	app := kubetest.Obj("argoproj.io/v1alpha1", "Application", "openshift-gitops", "clusters", map[string]any{
		"spec": map[string]any{"syncPolicy": map[string]any{"automated": map[string]any{"prune": true, "selfHeal": true}}},
		"status": map[string]any{"resources": []any{
			map[string]any{"kind": "ClusterInstance", "name": ztpSpoke, "namespace": ztpSpoke},
		}},
	})
	typed := []runtime.Object{
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ztpSpoke, Name: "pull-secret"}, Data: map[string][]byte{"x": []byte("y")}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ztpSpoke, Name: "bmc-a"},
			Data: map[string][]byte{"username": []byte("admin"), "password": []byte("secret")}},
	}
	dynamic := []runtime.Object{
		ci, app,
		kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", ztpSpoke, "host-a", nil),
		kubetest.Obj("cluster.open-cluster-management.io/v1", "ManagedCluster", "", ztpSpoke, nil),
	}
	return kubetest.Clients(typed, dynamic...)
}

func TestZTPBackup(t *testing.T) {
	useClients(t, spokeHub())
	dir := filepath.Join(t.TempDir(), "backup")
	mustRun(t, "ztp", "backup", ztpSpoke, "--out", dir)

	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 6 {
		t.Fatalf("entries = %d, %v", len(entries), err)
	}
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %v, %v", info.Mode().Perm(), err)
	}
	for _, e := range entries {
		fi, err := e.Info()
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %v, %v", e.Name(), fi.Mode().Perm(), err)
		}
	}

	b, err := ocloud.LoadBackup(dir)
	if err != nil {
		t.Fatal(err)
	}
	if targets, err := b.BMCTargets(ztpSpoke); err != nil || len(targets) != 1 || targets[0].Password != "secret" {
		t.Errorf("targets = %+v, %v", targets, err)
	}

	if _, err := run(t, "ztp", "backup", ztpSpoke); err == nil || !strings.Contains(err.Error(), "--out is required") {
		t.Errorf("no --out: %v", err)
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "ztp", "backup", ztpSpoke, "--out", file); err == nil {
		t.Error("--out is a file: expected an error")
	}
	if _, err := run(t, "ztp", "backup", "absent", "--out", filepath.Join(t.TempDir(), "b")); err == nil {
		t.Error("absent cluster: expected an error")
	}
}

func TestZTPBackupUsedDirectory(t *testing.T) {
	useClients(t, spokeHub())
	dir := t.TempDir()
	mustRun(t, "ztp", "backup", ztpSpoke, "--out", dir)
	before := mustGlob(t, filepath.Join(dir, "*"))

	_, err := run(t, "ztp", "backup", ztpSpoke, "--out", dir)
	if err == nil || !strings.Contains(err.Error(), "already holds") {
		t.Errorf("second backup: %v", err)
	}
	if after := mustGlob(t, filepath.Join(dir, "*")); len(after) != len(before) {
		t.Errorf("files changed: %v -> %v", before, after)
	}
	if _, err := run(t, "ztp", "backup", ztpSpoke, "--out", "["); err == nil {
		t.Error("malformed --out: expected an error")
	}
}

func TestZTPBackupIncomplete(t *testing.T) {
	ctx := context.Background()
	for name, breakIt := range map[string]func(*kube.Clients) error{
		"missing Secret": func(c *kube.Clients) error {
			return c.Kube.CoreV1().Secrets(ztpSpoke).Delete(ctx, "bmc-a", metav1.DeleteOptions{})
		},
		"no password": func(c *kube.Clients) error {
			_, err := c.Kube.CoreV1().Secrets(ztpSpoke).Update(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Namespace: ztpSpoke, Name: "bmc-a"},
				Data:       map[string][]byte{"username": []byte("admin")},
			}, metav1.UpdateOptions{})
			return err
		},
	} {
		c := spokeHub()
		if err := breakIt(c); err != nil {
			t.Fatal(err)
		}
		useClients(t, c)
		dir := t.TempDir()
		_, err := run(t, "ztp", "backup", ztpSpoke, "--out", dir)
		if err == nil || !strings.Contains(err.Error(), "do not tear down") || !strings.Contains(err.Error(), "bmc-a") {
			t.Errorf("%s: err = %v", name, err)
		}
		if len(mustGlob(t, filepath.Join(dir, "*-clusterinstance-*.yaml"))) != 1 {
			t.Errorf("%s: the files read should still be written", name)
		}
	}
}

func TestZTPBackupClosesExistingDirectory(t *testing.T) {
	useClients(t, spokeHub())
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // the loose mode is the case under test
		t.Fatal(err)
	}
	mustRun(t, "ztp", "backup", ztpSpoke, "--out", dir)
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("mode = %v, %v", info.Mode().Perm(), err)
	}
}

func TestZTPBackupNoApp(t *testing.T) {
	c := spokeHub()
	_ = c.Dyn.Resource(kube.GVRApplication).Namespace("openshift-gitops").Delete(context.Background(), "clusters", metav1.DeleteOptions{})
	useClients(t, c)
	dir := t.TempDir()
	if _, err := run(t, "ztp", "backup", ztpSpoke, "--out", dir); err != nil {
		t.Fatalf("backup: %v", err)
	}
	b, err := ocloud.LoadBackup(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range b.Objects {
		if o.GetKind() == "Application" {
			t.Errorf("backed up an Application: %s", o.GetName())
		}
	}
}

func TestZTPTeardown(t *testing.T) {
	c := spokeHub()
	useClients(t, c)
	ctx := context.Background()

	if _, err := run(t, "ztp", "teardown", ztpSpoke); err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Errorf("no confirm: %v", err)
	}
	out := mustRun(t, "ztp", "teardown", ztpSpoke, "--dry-run")
	if !strings.Contains(out, "would turn off sync") || !strings.Contains(out, "would delete") {
		t.Errorf("dry run:\n%s", out)
	}
	if _, err := c.Dyn.Resource(kube.GVRClusterInstance).Namespace(ztpSpoke).Get(ctx, ztpSpoke, metav1.GetOptions{}); err != nil {
		t.Fatalf("dry run deleted the ClusterInstance: %v", err)
	}

	out = mustRun(t, "ztp", "teardown", ztpSpoke, "--confirm", "--argo-app", "clusters")
	if !strings.Contains(out, "sync turned off") || !strings.Contains(out, "ClusterInstance") {
		t.Errorf("teardown:\n%s", out)
	}
	if _, err := c.Dyn.Resource(kube.GVRClusterInstance).Namespace(ztpSpoke).Get(ctx, ztpSpoke, metav1.GetOptions{}); err == nil {
		t.Error("ClusterInstance still there")
	}

	// --wait reports each step once the hosts are gone.
	c2 := spokeHub()
	_ = c2.Dyn.Resource(kube.GVRBareMetalHost).Namespace(ztpSpoke).Delete(ctx, "host-a", metav1.DeleteOptions{})
	_, _ = c2.Kube.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ztpSpoke}}, metav1.CreateOptions{})
	useClients(t, c2)
	if err := c2.Kube.CoreV1().Namespaces().Delete(ctx, ztpSpoke, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "ztp", "teardown", ztpSpoke, "--confirm", "--wait", "--interval", "1ms", "--timeout", "5s"); err != nil {
		t.Errorf("wait: %v", err)
	}
}

func TestZTPPowerOff(t *testing.T) {
	useClients(t, spokeHub())
	dir := filepath.Join(t.TempDir(), "backup")
	mustRun(t, "ztp", "backup", ztpSpoke, "--out", dir)

	if _, err := run(t, "ztp", "power-off", ztpSpoke, "--backup", dir); err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Errorf("no confirm: %v", err)
	}
	if _, err := run(t, "ztp", "power-off", ztpSpoke, "--backup", t.TempDir(), "--dry-run"); err == nil ||
		!strings.Contains(err.Error(), "no ClusterInstance") {
		t.Errorf("empty backup: %v", err)
	}
	if _, err := run(t, "ztp", "restore", ztpSpoke, "--backup", filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Error("absent backup: expected an error")
	}
	// --dry-run reaches the BMC, and fails cleanly when it is unreachable.
	if _, err := run(t, "ztp", "power-off", ztpSpoke, "--backup", dir, "--dry-run", "--bmc-insecure-tls"); err == nil {
		t.Error("unreachable BMC: expected an error")
	}
	if _, err := run(t, "ztp", "power-off", ztpSpoke, "--backup", filepath.Join(t.TempDir(), "absent"), "--confirm"); err == nil {
		t.Error("absent backup: expected an error")
	}
}

func TestZTPPowerOffRefusesProvisionedSpoke(t *testing.T) {
	// A backup of a ClusterInstance O-Cloud Manager created keeps the
	// ProvisioningRequest label, though not its ownerReferences.
	dir := t.TempDir()
	ci := "apiVersion: siteconfig.open-cluster-management.io/v1alpha1\nkind: ClusterInstance\nmetadata:\n" +
		"  name: " + ztpSpoke + "\n  namespace: " + ztpSpoke + "\n" +
		"  labels:\n    provisioningrequest.clcm.openshift.io/name: pr-1\nspec: {}\n"
	if err := os.WriteFile(filepath.Join(dir, "clusterinstance.yaml"), []byte(ci), 0o600); err != nil {
		t.Fatal(err)
	}
	useClients(t, spokeHub())
	_, err := run(t, "ztp", "power-off", ztpSpoke, "--backup", dir, "--dry-run")
	if err == nil || !strings.Contains(err.Error(), "provision delete pr-1") {
		t.Errorf("power-off of a provisioned spoke: %v", err)
	}
}

func TestZTPRestore(t *testing.T) {
	c := spokeHub()
	useClients(t, c)
	dir := filepath.Join(t.TempDir(), "backup")
	mustRun(t, "ztp", "backup", ztpSpoke, "--out", dir)
	// --automated restores a policy into a backup taken with sync already off.
	offDir := filepath.Join(t.TempDir(), "off")
	mustRun(t, "ztp", "backup", ztpSpoke, "--out", offDir)
	for _, f := range mustGlob(t, filepath.Join(offDir, "*-application-*.yaml")) {
		mustRewriteWithoutSyncPolicy(t, f)
	}
	mustRun(t, "ztp", "teardown", ztpSpoke, "--confirm", "--argo-app", "clusters")

	out := mustRun(t, "ztp", "restore", ztpSpoke, "--backup", dir, "--dry-run")
	if !strings.Contains(out, "would restore sync") {
		t.Errorf("dry run:\n%s", out)
	}
	out = mustRun(t, "ztp", "restore", ztpSpoke, "--backup", dir)
	if !strings.Contains(out, "sync restored") {
		t.Errorf("restore:\n%s", out)
	}
	app, err := c.Dyn.Resource(kube.GVRApplication).Namespace("openshift-gitops").Get(context.Background(), "clusters", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if policy, _, _ := unstructured.NestedMap(app.Object, "spec", "syncPolicy"); policy["automated"] == nil {
		t.Errorf("sync not restored: %v", policy)
	}

	if _, err := run(t, "ztp", "restore", "absent", "--backup", dir); err == nil || !strings.Contains(err.Error(), "no ClusterInstance") {
		t.Errorf("wrong cluster: %v", err)
	}
	if _, err := run(t, "ztp", "restore", ztpSpoke, "--backup", dir, "--argo-app", "absent"); err == nil {
		t.Error("unknown app: expected an error")
	}

	if out := mustRun(t, "ztp", "restore", ztpSpoke, "--backup", offDir, "--automated", "--dry-run"); !strings.Contains(out, "would restore sync") {
		t.Errorf("automated dry run:\n%s", out)
	}
}

func TestZTPClientErrors(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no hub") }
	t.Cleanup(func() { newClients = prev })
	if _, err := run(t, "ztp", "backup", "x", "--out", t.TempDir()); err == nil || !strings.Contains(err.Error(), "no hub") {
		t.Errorf("err = %v", err)
	}
}

func mustGlob(t *testing.T, pattern string) []string {
	t.Helper()
	files, err := filepath.Glob(pattern)
	if err != nil || len(files) == 0 {
		t.Fatalf("glob %s: %v", pattern, err)
	}
	return files
}

// mustRewriteWithoutSyncPolicy rewrites an Application backup file as one
// taken after sync was turned off.
func mustRewriteWithoutSyncPolicy(t *testing.T, file string) {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := yamlx.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	if spec, ok := obj["spec"].(map[string]any); ok {
		delete(spec, "syncPolicy")
	}
	out, err := yamlx.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// The replacement path for a spoke's hosts: back up, tear down, import.
func TestServerImportFromBackup(t *testing.T) {
	ctx := context.Background()
	c := spokeHub()
	useClients(t, c)
	cis := c.Dyn.Resource(kube.GVRClusterInstance).Namespace(ztpSpoke)
	ci, err := cis.Get(ctx, ztpSpoke, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	nodes, _, _ := unstructured.NestedSlice(ci.Object, "spec", "nodes")
	node, ok := nodes[0].(map[string]any)
	if !ok {
		t.Fatal("node is not an object")
	}
	node["nodeNetwork"] = map[string]any{"config": map[string]any{
		"interfaces": []any{map[string]any{"name": "ens1", "type": "ethernet", "mtu": int64(1500)}},
	}}
	if err := unstructured.SetNestedSlice(ci.Object, nodes, "spec", "nodes"); err != nil {
		t.Fatal(err)
	}
	if _, err := cis.Update(ctx, ci, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	hosts := c.Dyn.Resource(kube.GVRBareMetalHost).Namespace(ztpSpoke)
	bmh, err := hosts.Get(ctx, "host-a", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	address, _ := node["bmcAddress"].(string)
	if err := unstructured.SetNestedField(bmh.Object, address, "spec", "bmc", "address"); err != nil {
		t.Fatal(err)
	}
	if _, err := hosts.Update(ctx, bmh, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(t.TempDir(), "backup")
	mustRun(t, "ztp", "backup", ztpSpoke, "--out", dir)
	args := []string{"server", "import", "--from-backup", dir, "--pool", "pool-a"}
	if _, err := run(t, args...); err == nil || !strings.Contains(err.Error(), "already uses BMC") {
		t.Errorf("before teardown: %v", err)
	}

	mustRun(t, "ztp", "teardown", ztpSpoke, "--confirm")
	// The fake has no operators to remove the host.
	if err := hosts.Delete(ctx, "host-a", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "server", "import", "--from-clusterinstance", ztpSpoke+"/"+ztpSpoke, "--pool", "pool-a"); err == nil {
		t.Error("the ClusterInstance is gone: expected an error")
	}
	mustRun(t, args...)

	secrets := c.Kube.CoreV1().Secrets("pool-a")
	network, err := secrets.Get(ctx, "network-data-host-a", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got := string(network.Data["nmstate"]) + network.StringData["nmstate"]
	if !strings.Contains(got, "name: ens1") || !strings.Contains(got, "mtu: 1500") {
		t.Errorf("nmstate = %q", got)
	}
	login, err := secrets.Get(ctx, "bmc-secret-host-a", metav1.GetOptions{})
	if err != nil || string(login.Data["password"])+login.StringData["password"] != "secret" {
		t.Errorf("BMC secret = %+v, %v", login, err)
	}
}

func TestServerImportSources(t *testing.T) {
	for _, args := range [][]string{
		{"server", "import", "--pool", "p"},
		{"server", "import", "--pool", "p", "--from-backup", "d", "--from-clusterinstance", "a/b"},
	} {
		if _, err := run(t, args...); err == nil || !strings.Contains(err.Error(), "from-backup") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestZTPTeardownRefusesProvisionedSpoke(t *testing.T) {
	c := spokeHub()
	ctx := context.Background()
	ci, err := c.Dyn.Resource(kube.GVRClusterInstance).Namespace(ztpSpoke).Get(ctx, ztpSpoke, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ci.SetLabels(map[string]string{"provisioningrequest.clcm.openshift.io/name": "pr-1"})
	if _, err := c.Dyn.Resource(kube.GVRClusterInstance).Namespace(ztpSpoke).Update(ctx, ci, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	useClients(t, c)
	out, err := run(t, "ztp", "teardown", ztpSpoke, "--dry-run")
	if err == nil || !strings.Contains(err.Error(), "provision delete pr-1") {
		t.Errorf("teardown of a provisioned spoke: %v", err)
	}
	if strings.Contains(out, "ACTION") {
		t.Errorf("printed an empty result table:\n%s", out)
	}
}
