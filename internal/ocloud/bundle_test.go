package ocloud

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/render"
)

const testDefaults = `extraLabels:
  ManagedCluster:
    example-policy: v1
extraManifestsRefs:
  - name: example-extra
pullSecretRef:
  name: pull-secret
`

func bundleFixture(t *testing.T) (*kube.Clients, string) {
	t.Helper()
	ctx := context.Background()
	cfg := validConfig()
	ct := kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "oran-o2ims", "example.v1", map[string]any{
		"spec": map[string]any{
			"name":    "example",
			"version": "v1",
			"release": "4.22.1",
			"templateDefaults": map[string]any{
				"clusterInstanceDefaults": "example-ci-v1",
				"policyTemplateDefaults":  "example-pt-v1",
			},
		},
	})
	ci := kubetest.Obj("v1", "ConfigMap", "oran-o2ims", "example-ci-v1", map[string]any{
		"data": map[string]any{clusterInstanceDefaultsKey: testDefaults},
	})
	pt := kubetest.Obj("v1", "ConfigMap", "oran-o2ims", "example-pt-v1", map[string]any{
		"data": map[string]any{"policytemplate-defaults": "install-plan-approval: Automatic\n"},
	})
	extra := kubetest.Obj("v1", "ConfigMap", "oran-o2ims", "example-extra", map[string]any{
		"data": map[string]any{"extra.yaml": "apiVersion: v1\nkind: ConfigMap\n"},
	})
	hw := kubetest.Obj("clcm.openshift.io/v1alpha1", "HardwareProfile", "oran-o2ims", "profile-a", map[string]any{
		"spec": map[string]any{"bios": map[string]any{"attributes": map[string]any{"mode": "uefi"}}},
	})
	fw := kubetest.Obj("clcm.openshift.io/v1alpha1", "FirmwareCatalog", "oran-o2ims", "catalog-a", map[string]any{
		"spec": map[string]any{"images": []any{map[string]any{"name": "bios", "version": "1.0"}}},
	})
	bmh := kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", cfg.Pool.Name, "host-a", map[string]any{
		"metadata": map[string]any{
			"labels": map[string]any{
				labelResourcePool: cfg.Pool.Name, labelServerID: "server-a",
				labelServerType: "R740", labelBootIface: "eno1",
			},
		},
		"spec": map[string]any{
			"bootMACAddress": "02:00:00:00:00:01",
			"bmc":            map[string]any{"address": "redfish://user:pass@192.0.2.1/redfish/v1/Systems/1"},
		},
	})
	c := kubetest.Clients(nil, ct, ci, pt, extra, hw, fw, bmh)
	if _, err := Apply(ctx, c.Dyn, cfg, "oran-o2ims", false); err != nil {
		t.Fatal(err)
	}
	values := filepath.Join(t.TempDir(), "values.yaml")
	content := "name: example\npullSecretFile: /secrets/pull.json\nsshPublicKeyFile: /keys/id.pub\n"
	if err := os.WriteFile(values, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return c, values
}

func exportTestBundle(t *testing.T, mutate func(*BundleOptions)) *Bundle {
	t.Helper()
	c, values := bundleFixture(t)
	opts := BundleOptions{
		Namespace:      "oran-o2ims",
		Include:        []string{"infra", "templates", "hwprofiles", "values"},
		Redact:         true,
		ValuesFiles:    []string{values},
		OCMVersion:     "5.1",
		CLIVersion:     "test",
		PolicyVersion:  "main",
		PolicyRevision: "0123456789abcdef",
	}
	if mutate != nil {
		mutate(&opts)
	}
	bundle, err := ExportBundle(context.Background(), c, opts)
	if err != nil {
		t.Fatalf("ExportBundle: %v", err)
	}
	return bundle
}

func TestExportBundleContentsAndRedaction(t *testing.T) {
	bundle := exportTestBundle(t, nil)
	for _, path := range []string{
		"infra/lab.yaml",
		"templates/clustertemplate-oran-o2ims-example.v1.yaml",
		"templates/configmap-oran-o2ims-example-ci-v1.yaml",
		"templates/configmap-oran-o2ims-example-pt-v1.yaml",
		"templates/configmap-oran-o2ims-example-extra.yaml",
		"hwprofiles/hardwareprofile-oran-o2ims-profile-a.yaml",
		"hwprofiles/firmwarecatalog-oran-o2ims-catalog-a.yaml",
		"values/values.yaml",
	} {
		if _, ok := bundle.Files[path]; !ok {
			t.Errorf("missing %s; have %v", path, keys(bundle.Files))
		}
	}
	values := string(bundle.Files["values/values.yaml"])
	if strings.Contains(values, "/secrets/pull.json") || strings.Contains(values, "/keys/id.pub") {
		t.Errorf("values were not redacted:\n%s", values)
	}
	lab := string(bundle.Files["infra/lab.yaml"])
	if strings.Contains(lab, "user:pass@") {
		t.Errorf("BMC userinfo was not redacted:\n%s", lab)
	}
	if !strings.Contains(lab, "bmc-server-a.yaml") {
		t.Errorf("BMC credential placeholder missing:\n%s", lab)
	}
	for _, entry := range bundle.Manifest.Files {
		if entry.Path == bundleManifestName {
			t.Error("manifest must not hash itself")
		}
		if entry.SHA256 != sha256Hex(bundle.Files[entry.Path]) {
			t.Errorf("%s hash mismatch", entry.Path)
		}
	}
}

func TestBundleWriteReadRoundTrip(t *testing.T) {
	bundle := exportTestBundle(t, nil)
	path := filepath.Join(t.TempDir(), "site.tar.gz")
	if err := WriteBundle(path, bundle); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteBundle(path, bundle); err != nil {
		t.Fatal(err)
	}
	second, _ := os.ReadFile(path)
	if string(first) != string(second) {
		t.Error("bundle archive is not deterministic")
	}
	read, err := ReadBundle(path)
	if err != nil {
		t.Fatalf("ReadBundle: %v", err)
	}
	if read.Manifest.Release != "5.1" || read.Manifest.CLIVersion != "test" {
		t.Errorf("manifest = %+v", read.Manifest)
	}
	if len(read.Files) != len(bundle.Files) {
		t.Errorf("read %d files, want %d", len(read.Files), len(bundle.Files))
	}
}

func TestImportBundleRoundTrip(t *testing.T) {
	bundle := exportTestBundle(t, nil)
	path := filepath.Join(t.TempDir(), "site.tar.gz")
	if err := WriteBundle(path, bundle); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	target := kubetest.Clients(nil)
	result, err := ImportBundle(ctx, target, BundleImportOptions{
		BundlePath: path,
		Namespace:  "site-b",
		Pool:       "pool-b",
		Name:       "renamed",
	})
	if err != nil {
		t.Fatalf("ImportBundle: %v", err)
	}
	if len(result.Results) == 0 {
		t.Fatal("no results")
	}
	pool, err := target.Dyn.Resource(kube.GVRResourcePool).Namespace("site-b").Get(ctx, "pool-b", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("renamed pool: %v", err)
	}
	if pool.GetName() != "pool-b" {
		t.Errorf("pool = %s", pool.GetName())
	}
	ct, err := target.Dyn.Resource(kube.GVRClusterTemplate).Namespace("site-b").Get(ctx, "renamed.v1", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("renamed ClusterTemplate: %v", err)
	}
	if name, _, _ := unstructured.NestedString(ct.Object, "spec", "name"); name != "renamed" {
		t.Errorf("spec.name = %q", name)
	}
	if ref, _, _ := unstructured.NestedString(ct.Object, "spec", "templateDefaults", "clusterInstanceDefaults"); ref != "renamed-ci-v1" {
		t.Errorf("defaults ref = %q", ref)
	}
	typedCM, err := target.Kube.CoreV1().ConfigMaps("site-b").Get(ctx, "renamed-ci-v1", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("renamed ConfigMap: %v", err)
	}
	if !strings.Contains(typedCM.Data[clusterInstanceDefaultsKey], "renamed-policy") {
		t.Errorf("defaults labels not rewritten:\n%s", typedCM.Data[clusterInstanceDefaultsKey])
	}
	if !strings.Contains(typedCM.Data[clusterInstanceDefaultsKey], "renamed-extra") {
		t.Errorf("extra manifests ref not rewritten:\n%s", typedCM.Data[clusterInstanceDefaultsKey])
	}
	if _, err := target.Kube.CoreV1().ConfigMaps("site-b").Get(ctx, "renamed-extra", metav1.GetOptions{}); err != nil {
		t.Errorf("extra ConfigMap: %v", err)
	}
	if _, err := target.Dyn.Resource(kube.GVRHardwareProfile).Namespace("site-b").Get(ctx, "profile-a", metav1.GetOptions{}); err != nil {
		t.Errorf("hardware profile: %v", err)
	}
	if _, err := target.Dyn.Resource(kube.GVRFirmwareCatalog).Namespace("site-b").Get(ctx, "catalog-a", metav1.GetOptions{}); err != nil {
		t.Errorf("firmware catalog: %v", err)
	}

	// Re-importing the same bundle is a no-op.
	again, err := ImportBundle(ctx, target, BundleImportOptions{
		BundlePath: path,
		Namespace:  "site-b",
		Pool:       "pool-b",
		Name:       "renamed",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, res := range again.Results {
		if res.Action != ActionUnchanged && res.Action != ActionSkipped {
			t.Errorf("second import: %s %s = %s", res.Kind, res.Name, res.Action)
		}
	}
}

func TestImportBundleDryRunAndValidation(t *testing.T) {
	bundle := exportTestBundle(t, nil)
	path := filepath.Join(t.TempDir(), "site.tar.gz")
	if err := WriteBundle(path, bundle); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	target := kubetest.Clients(nil)
	result, err := ImportBundle(ctx, target, BundleImportOptions{BundlePath: path, Namespace: "site-b", DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	foundWouldCreate := false
	for _, res := range result.Results {
		if res.Action == ActionWouldCreate {
			foundWouldCreate = true
		}
	}
	if !foundWouldCreate {
		t.Error("dry run reported no would-create actions")
	}
	if _, err := target.Dyn.Resource(kube.GVRResourcePool).Namespace("site-b").Get(ctx, "example-pool", metav1.GetOptions{}); err == nil {
		t.Error("dry run wrote a ResourcePool")
	}
	if _, err := ImportBundle(ctx, target, BundleImportOptions{BundlePath: path, TargetRelease: "4.22"}); err == nil ||
		!strings.Contains(err.Error(), "not 4.22") {
		t.Errorf("release mismatch: %v", err)
	}

	// A changed file no longer matches the manifest.
	tampered := map[string][]byte{}
	for name, data := range bundle.Files {
		tampered[name] = append([]byte(nil), data...)
	}
	tampered["infra/lab.yaml"][0] ^= 0xff
	bad := filepath.Join(t.TempDir(), "bad.tar.gz")
	manifestRaw, err := jsonMarshal(bundle.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	entries := []tarEntry{{name: bundleManifestName, body: manifestRaw, typeflag: tar.TypeReg}}
	for name, data := range tampered {
		entries = append(entries, tarEntry{name: name, body: data, typeflag: tar.TypeReg})
	}
	writeRawTar(t, bad, entries)
	if _, err := ReadBundle(bad); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Errorf("tampered bundle: %v", err)
	}
}

func TestReadBundleRejectsTraversal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "evil.tar.gz")
	writeRawTar(t, path, []tarEntry{
		{name: "../evil.yaml", body: []byte("x"), typeflag: tar.TypeReg},
	})
	if _, err := ReadBundle(path); err == nil || !strings.Contains(err.Error(), "safe path") {
		t.Errorf("traversal: %v", err)
	}
	writeRawTar(t, path, []tarEntry{
		{name: "manifest.json", body: []byte(`{"apiVersion":"ocloud.openshift.io/bundle/v1","kind":"SiteBundle","schema":"v1","release":"4.22"}`), typeflag: tar.TypeReg},
		{name: "link", body: nil, typeflag: tar.TypeSymlink, linkname: "/etc/passwd"},
	})
	if _, err := ReadBundle(path); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Errorf("symlink: %v", err)
	}
}

type tarEntry struct {
	name     string
	body     []byte
	typeflag byte
	linkname string
}

func writeRawTar(t *testing.T, path string, entries []tarEntry) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, entry := range entries {
		hdr := &tar.Header{Name: entry.name, Mode: 0o600, Size: int64(len(entry.body)), Typeflag: entry.typeflag, Linkname: entry.linkname}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if len(entry.body) > 0 {
			if _, err := tw.Write(entry.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func keys(files map[string][]byte) []string {
	out := make([]string, 0, len(files))
	for name := range files {
		out = append(out, name)
	}
	return out
}

func TestExportValuesOnlyNeedsNoHub(t *testing.T) {
	values := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(values, []byte("name: example\npullSecretFile: /secret/path\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bundle, err := ExportBundle(context.Background(), nil, BundleOptions{
		Include:     []string{"values"},
		Redact:      true,
		ValuesFiles: []string{values},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(bundle.Files) != 1 {
		t.Errorf("files = %v", keys(bundle.Files))
	}
}

func TestNormalizeIncludes(t *testing.T) {
	if _, err := normalizeIncludes([]string{"bogus"}); err == nil {
		t.Error("unknown section accepted")
	}
	got, err := normalizeIncludes([]string{"infra", "infra", "values"})
	if err != nil || len(got) != 2 {
		t.Errorf("got %v, %v", got, err)
	}
}
func TestExportBundleReleaseGatesFirmware(t *testing.T) {
	bundle := exportTestBundle(t, func(opts *BundleOptions) { opts.OCMVersion = "4.22" })
	for path := range bundle.Files {
		if strings.Contains(path, "firmwarecatalog") {
			t.Errorf("4.22 bundle contains %s", path)
		}
	}
	bundle = exportTestBundle(t, func(opts *BundleOptions) { opts.OCMVersion = "5.1" })
	if _, ok := bundle.Files["hwprofiles/firmwarecatalog-oran-o2ims-catalog-a.yaml"]; !ok {
		t.Error("5.1 bundle is missing the firmware catalog")
	}
}

func TestExportBundleErrors(t *testing.T) {
	ctx := context.Background()
	if _, err := ExportBundle(ctx, kubetest.Clients(nil), BundleOptions{Namespace: "oran-o2ims", Include: []string{"infra"}}); err == nil {
		t.Error("missing pool accepted")
	}
	ct := kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "ns", "broken.v1", map[string]any{
		"spec": map[string]any{
			"name":    "broken",
			"version": "v1",
			"templateDefaults": map[string]any{
				"clusterInstanceDefaults": "missing-cm",
			},
		},
	})
	_, err := ExportBundle(ctx, kubetest.Clients(nil, ct), BundleOptions{Namespace: "ns", Include: []string{"templates"}})
	if err == nil || !strings.Contains(err.Error(), "missing-cm") {
		t.Errorf("missing ConfigMap: %v", err)
	}
}

func TestImportInfraWithCredentials(t *testing.T) {
	bundle := exportTestBundle(t, func(opts *BundleOptions) { opts.Include = []string{"infra"} })
	path := filepath.Join(t.TempDir(), "site.tar.gz")
	if err := WriteBundle(path, bundle); err != nil {
		t.Fatal(err)
	}
	creds := t.TempDir()
	if err := os.WriteFile(filepath.Join(creds, "bmc-server-a.yaml"), []byte("username: admin\npassword: secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := kubetest.Clients(nil)
	result, err := ImportBundle(context.Background(), target, BundleImportOptions{
		BundlePath: path, Namespace: "site-b", Pool: "pool-b", CredentialsDir: creds,
	})
	if err != nil {
		t.Fatalf("ImportBundle: %v", err)
	}
	found := false
	for _, res := range result.Results {
		if res.Kind == "BareMetalHost" {
			found = true
		}
	}
	if !found {
		t.Errorf("no BareMetalHost imported: %+v", result.Results)
	}
}

func TestImportInfraNoServers(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil)
	if _, err := Apply(ctx, c.Dyn, validConfig(), "oran-o2ims", false); err != nil {
		t.Fatal(err)
	}
	bundle, err := ExportBundle(ctx, c, BundleOptions{Namespace: "oran-o2ims", Include: []string{"infra"}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "infra.tar.gz")
	if err := WriteBundle(path, bundle); err != nil {
		t.Fatal(err)
	}
	result, err := ImportBundle(ctx, kubetest.Clients(nil), BundleImportOptions{BundlePath: path})
	if err != nil {
		t.Fatal(err)
	}
	for _, note := range result.Notes {
		if strings.Contains(note, "servers were not imported") {
			t.Errorf("unexpected server note: %v", result.Notes)
		}
	}
}

func TestImportInfraBadYAML(t *testing.T) {
	if _, _, err := importInfra(context.Background(), kubetest.Clients(nil), []byte("location: {}\n"), BundleImportOptions{}); err == nil {
		t.Error("invalid lab accepted")
	}
}

func TestImportObjectBranches(t *testing.T) {
	ctx := context.Background()
	target := kubetest.Clients(nil)
	secret := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]any{"name": "s", "namespace": "ns"},
	}}
	res, err := importObject(ctx, target, secret, BundleImportOptions{}, nil)
	if err != nil || len(res) != 1 || res[0].Action != ActionSkipped {
		t.Errorf("secret: %v %v", res, err)
	}
	ns := namespaceObject("ns")
	if _, err := importObject(ctx, target, ns, BundleImportOptions{}, nil); err != nil {
		t.Errorf("namespace: %v", err)
	}
	loc := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "ocloud.openshift.io/v1alpha1", "kind": "Location",
		"metadata": map[string]any{"name": "loc", "namespace": "ns"},
		"spec":     map[string]any{"address": "1 Example Way"},
	}}
	if _, err := importObject(ctx, target, loc, BundleImportOptions{}, nil); err != nil {
		t.Errorf("location: %v", err)
	}
	unknown := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Widget", "metadata": map[string]any{"name": "w"},
	}}
	if _, err := importObject(ctx, target, unknown, BundleImportOptions{}, nil); err == nil {
		t.Error("unknown kind accepted")
	}
}

func TestGVRFor(t *testing.T) {
	for _, kind := range []string{"Location", "OCloudSite", "ResourcePool", "ProvisioningRequest"} {
		obj := &unstructured.Unstructured{Object: map[string]any{"kind": kind}}
		if _, err := gvrFor(obj); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
	}
	if _, err := gvrFor(&unstructured.Unstructured{Object: map[string]any{"kind": "Nope"}}); err == nil {
		t.Error("unknown kind accepted")
	}
}

func TestDecodeObjects(t *testing.T) {
	objs, err := decodeObjects([]byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: a\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: b\n"))
	if err != nil || len(objs) != 2 {
		t.Errorf("objs = %d, %v", len(objs), err)
	}
	if _, err := decodeObjects([]byte("not: [valid")); err == nil {
		t.Error("invalid YAML accepted")
	}
}

func TestReadBundleErrors(t *testing.T) {
	manifest := func(body string) []byte { return []byte(body) }
	cases := []struct {
		name  string
		files []tarEntry
		want  string
	}{
		{"no manifest", []tarEntry{{name: "a.yaml", body: []byte("x"), typeflag: tar.TypeReg}}, "no manifest.json"},
		{"bad manifest", []tarEntry{{name: "manifest.json", body: manifest("{"), typeflag: tar.TypeReg}}, "parsing"},
		{"schema", []tarEntry{{name: "manifest.json", body: manifest(`{"apiVersion":"x","kind":"y","schema":"v9"}`), typeflag: tar.TypeReg}}, "unsupported"},
		{"release", []tarEntry{{name: "manifest.json", body: manifest(`{"apiVersion":"ocloud.openshift.io/bundle/v1","kind":"SiteBundle","schema":"v1","release":"9.9"}`), typeflag: tar.TypeReg}}, "no ocloud profile"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "b.tar.gz")
			writeRawTar(t, path, tc.files)
			if _, err := ReadBundle(path); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestResolveRevision(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	if got := resolveRevision("ignored", sha); got != sha {
		t.Errorf("explicit revision = %q", got)
	}
	if got := resolveRevision(filepath.Join(t.TempDir(), "missing"), "main"); got != "" {
		t.Errorf("unreachable repo = %q", got)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	repo := t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command(git, args...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "f")
	run("-c", "user.email=test@example.com", "-c", "user.name=Test", "commit", "-q", "-m", "init")
	want := run("rev-parse", "HEAD")
	if got := resolveRevision(repo, "main"); got != want {
		t.Errorf("resolved = %q, want %s", got, want)
	}
}

func TestKustomizationAndKindName(t *testing.T) {
	if got := string(kustomization([]string{"b", "a"})); !strings.Contains(got, "- a\n- b\n") {
		t.Errorf("kustomization = %q", got)
	}
	if kind, name := kindName([]byte("not: [valid")); kind != "" || name != "" {
		t.Errorf("kindName = %q %q", kind, name)
	}
	if findRendered(nil, "ClusterTemplate") != nil {
		t.Error("findRendered found an object in nil")
	}
	if safeName("A B/C") != "a-b-c.yaml" {
		t.Errorf("safeName = %q", safeName("A B/C"))
	}
}
func TestNormalizeIncludesEmpty(t *testing.T) {
	if _, err := normalizeIncludes([]string{" "}); err == nil {
		t.Error("empty section list accepted")
	}
	got, err := normalizeIncludes(nil)
	if err != nil || len(got) != len(BundleIncludes) {
		t.Errorf("defaults = %v, %v", got, err)
	}
}

func TestExportBundleOptionErrors(t *testing.T) {
	ctx := context.Background()
	if _, err := ExportBundle(ctx, nil, BundleOptions{OCMVersion: "9.9"}); err == nil {
		t.Error("unknown release accepted")
	}
	if _, err := ExportBundle(ctx, nil, BundleOptions{
		Include:     []string{"values"},
		ValuesFiles: []string{filepath.Join(t.TempDir(), "missing")},
	}); err == nil {
		t.Error("missing values file accepted")
	}
	if _, _, err := redactValues([]byte("not: [valid"), "values/x"); err == nil {
		t.Error("invalid values accepted")
	}
}

func TestExportValuesNoRedaction(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "values.yaml")
	if err := os.WriteFile(path, []byte("name: example\npullSecretFile: /secret/path\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bundle, err := ExportBundle(context.Background(), nil, BundleOptions{
		Include: []string{"values"}, Redact: false, ValuesFiles: []string{path},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(bundle.Files["values/values.yaml"]), "/secret/path") {
		t.Error("unredacted export lost the values file content")
	}
}

func TestRenderGitOpsOverridesAndErrors(t *testing.T) {
	pkg, err := RenderGitOps(GitOpsOptions{
		ValuesFile: writeGitOpsValues(t, "sno", 0),
		Name:       "renamed",
		Namespace:  "renamed-ns",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := pkg.Files["clustertemplate/clustertemplate-renamed.v4-22-1.yaml"]; !ok {
		t.Errorf("name override not applied: %v", keys(pkg.Files))
	}
	if _, err := RenderGitOps(GitOpsOptions{
		ValuesFile: writeGitOpsValues(t, "sno", 0),
		Name:       "BAD_NAME",
	}); err == nil {
		t.Error("invalid name accepted")
	}
	if _, err := RenderGitOps(GitOpsOptions{
		ValuesFile:      writeGitOpsValues(t, "sno", 0),
		ProvisionValues: filepath.Join(t.TempDir(), "missing"),
	}); err == nil {
		t.Error("missing pr-values accepted")
	}
	badPR := filepath.Join(t.TempDir(), "pr.yaml")
	if err := os.WriteFile(badPR, []byte("name: c\ntemplateName: t\ntemplateVersion: v\ntemplateParameters:\n  nodeClusterName: c\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := RenderGitOps(GitOpsOptions{
		ValuesFile:      writeGitOpsValues(t, "sno", 0),
		ProvisionValues: badPR,
	}); err == nil {
		t.Error("schema-invalid templateParameters accepted")
	}
}

func TestWriteBundleRejectsUnsafePaths(t *testing.T) {
	bundle := &Bundle{
		Manifest: BundleManifest{APIVersion: BundleAPIVersion, Kind: BundleKind, Schema: BundleSchema, Release: "4.22"},
		Files:    map[string][]byte{"../evil": []byte("x")},
	}
	if err := WriteBundle(filepath.Join(t.TempDir(), "b.tar.gz"), bundle); err == nil ||
		!strings.Contains(err.Error(), "unsafe") {
		t.Errorf("unsafe path: %v", err)
	}
	parent := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(parent, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteBundle(filepath.Join(parent, "child.tar.gz"), &Bundle{Files: map[string][]byte{}}); err == nil {
		t.Error("unwritable destination accepted")
	}
}

func TestReadBundleMoreErrors(t *testing.T) {
	dir := t.TempDir()
	corrupt := filepath.Join(dir, "corrupt.tar.gz")
	if err := os.WriteFile(corrupt, []byte("not gzip"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadBundle(corrupt); err == nil {
		t.Error("corrupt gzip accepted")
	}
	dup := filepath.Join(dir, "dup.tar.gz")
	writeRawTar(t, dup, []tarEntry{
		{name: "a", body: []byte("1"), typeflag: tar.TypeReg},
		{name: "a", body: []byte("2"), typeflag: tar.TypeReg},
	})
	if _, err := ReadBundle(dup); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Errorf("duplicate: %v", err)
	}
	dirEntry := filepath.Join(dir, "dir.tar.gz")
	writeRawTar(t, dirEntry, []tarEntry{{name: "sub", typeflag: tar.TypeDir}})
	if _, err := ReadBundle(dirEntry); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Errorf("directory: %v", err)
	}
	unlisted := filepath.Join(dir, "unlisted.tar.gz")
	writeRawTar(t, unlisted, []tarEntry{
		{name: "manifest.json", body: []byte(`{"apiVersion":"ocloud.openshift.io/bundle/v1","kind":"SiteBundle","schema":"v1","release":"4.22","files":[]}`), typeflag: tar.TypeReg},
		{name: "extra", body: []byte("x"), typeflag: tar.TypeReg},
	})
	if _, err := ReadBundle(unlisted); err == nil || !strings.Contains(err.Error(), "unlisted") {
		t.Errorf("unlisted: %v", err)
	}
	missing := filepath.Join(dir, "missing.tar.gz")
	writeRawTar(t, missing, []tarEntry{
		{name: "manifest.json", body: []byte(`{"apiVersion":"ocloud.openshift.io/bundle/v1","kind":"SiteBundle","schema":"v1","release":"4.22","files":[{"path":"gone","sha256":"x"}]}`), typeflag: tar.TypeReg},
	})
	if _, err := ReadBundle(missing); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Errorf("missing: %v", err)
	}
}

func TestImportBundleBadTemplateAndTarget(t *testing.T) {
	files := map[string][]byte{"templates/bad.yaml": []byte("not: [valid")}
	manifest := BundleManifest{
		APIVersion: BundleAPIVersion,
		Kind:       BundleKind,
		Schema:     BundleSchema,
		Release:    "4.22",
		Files:      fileEntries(files, func(string, []byte) (string, string) { return "", "" }),
	}
	manifestRaw, err := jsonMarshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	_ = manifestRaw
	path := filepath.Join(t.TempDir(), "bad.tar.gz")
	if err := WriteBundle(path, &Bundle{Manifest: manifest, Files: files}); err != nil {
		t.Fatal(err)
	}
	if _, err := ImportBundle(context.Background(), kubetest.Clients(nil), BundleImportOptions{BundlePath: path}); err == nil {
		t.Error("invalid template YAML accepted")
	}
	if _, err := ImportBundle(context.Background(), kubetest.Clients(nil), BundleImportOptions{
		BundlePath: path, TargetRelease: "9.9",
	}); err == nil {
		t.Error("unknown target release accepted")
	}
}

func TestImportInfraBadCredentials(t *testing.T) {
	bundle := exportTestBundle(t, func(opts *BundleOptions) { opts.Include = []string{"infra"} })
	path := filepath.Join(t.TempDir(), "site.tar.gz")
	if err := WriteBundle(path, bundle); err != nil {
		t.Fatal(err)
	}
	creds := t.TempDir()
	if err := os.WriteFile(filepath.Join(creds, "bmc-server-a.yaml"), []byte("username: admin\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ImportBundle(context.Background(), kubetest.Clients(nil), BundleImportOptions{
		BundlePath: path, CredentialsDir: creds,
	}); err == nil || !strings.Contains(err.Error(), "username and password") {
		t.Errorf("bad credentials: %v", err)
	}
}

func TestSafeJoin(t *testing.T) {
	root := t.TempDir()
	if _, err := safeJoin(root, "../escape"); err == nil {
		t.Error("parent traversal accepted")
	}
	if _, err := safeJoin(root, "/absolute"); err == nil {
		t.Error("absolute path accepted")
	}
	if _, err := safeJoin(root, "sub/file.yaml"); err != nil {
		t.Errorf("safe path rejected: %v", err)
	}
}

func jsonMarshal(v any) ([]byte, error) {
	return json.MarshalIndent(v, "", "  ")
}
func TestExportInfraDefaultNamespace(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil)
	if _, err := Apply(ctx, c.Dyn, validConfig(), DefaultOCMNamespace, false); err != nil {
		t.Fatal(err)
	}
	bundle, err := ExportBundle(ctx, c, BundleOptions{Include: []string{"infra"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := bundle.Files["infra/lab.yaml"]; !ok {
		t.Error("infra export missing")
	}
}

func TestExportTemplateEdgeCases(t *testing.T) {
	ctx := context.Background()
	// A template with no defaults references exercises the skip path.
	ct := kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "ns", "empty.v1", map[string]any{
		"spec": map[string]any{"name": "empty", "version": "v1"},
	})
	bundle, err := ExportBundle(ctx, kubetest.Clients(nil, ct), BundleOptions{Namespace: "ns", Include: []string{"templates"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(bundle.Files) != 1 {
		t.Errorf("files = %v", keys(bundle.Files))
	}

	// Malformed defaults YAML and empty refs are tolerated; a missing
	// referenced ConfigMap is an error.
	badDefaults := kubetest.Obj("v1", "ConfigMap", "ns", "bad-defaults", map[string]any{
		"data": map[string]any{clusterInstanceDefaultsKey: "extraManifestsRefs: ["},
	})
	ctBad := kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "ns", "bad.v1", map[string]any{
		"spec": map[string]any{
			"name": "bad", "version": "v1",
			"templateDefaults": map[string]any{"clusterInstanceDefaults": "bad-defaults"},
		},
	})
	if _, err := ExportBundle(ctx, kubetest.Clients(nil, ctBad, badDefaults), BundleOptions{Namespace: "ns", Include: []string{"templates"}}); err != nil {
		t.Errorf("malformed defaults should be tolerated: %v", err)
	}
	missingExtra := kubetest.Obj("v1", "ConfigMap", "ns", "missing-extra", map[string]any{
		"data": map[string]any{clusterInstanceDefaultsKey: "extraManifestsRefs:\n  - name: gone\n"},
	})
	ctExtra := kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "ns", "extra.v1", map[string]any{
		"spec": map[string]any{
			"name": "extra", "version": "v1",
			"templateDefaults": map[string]any{"clusterInstanceDefaults": "missing-extra"},
		},
	})
	if _, err := ExportBundle(ctx, kubetest.Clients(nil, ctExtra, missingExtra), BundleOptions{Namespace: "ns", Include: []string{"templates"}}); err == nil {
		t.Error("missing extra manifests ConfigMap accepted")
	}
	emptyRef := kubetest.Obj("v1", "ConfigMap", "ns", "empty-ref", map[string]any{
		"data": map[string]any{clusterInstanceDefaultsKey: "extraManifestsRefs:\n  - name: \"\"\n"},
	})
	ctEmpty := kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "ns", "emptyref.v1", map[string]any{
		"spec": map[string]any{
			"name": "emptyref", "version": "v1",
			"templateDefaults": map[string]any{"clusterInstanceDefaults": "empty-ref"},
		},
	})
	if _, err := ExportBundle(ctx, kubetest.Clients(nil, ctEmpty, emptyRef), BundleOptions{Namespace: "ns", Include: []string{"templates"}}); err != nil {
		t.Errorf("empty ref: %v", err)
	}

	b := &Bundle{Files: map[string][]byte{}}
	cm := kubetest.Obj("v1", "ConfigMap", "ns", "dup", map[string]any{"data": map[string]any{"a": "b"}})
	if err := addConfigMap(b, cm); err != nil {
		t.Fatal(err)
	}
	if err := addConfigMap(b, cm); err != nil {
		t.Fatal(err)
	}
	if len(b.Files) != 1 {
		t.Errorf("duplicate ConfigMap written twice: %v", keys(b.Files))
	}
}

func TestRedactValuesAllKeys(t *testing.T) {
	raw := []byte("pullSecretFile: a\nsshPublicKeyFile: b\npassword: c\ntoken: d\nkubeconfig: e\n")
	out, redactions, err := redactValues(raw, "values/x")
	if err != nil {
		t.Fatal(err)
	}
	if len(redactions) != 5 {
		t.Errorf("redactions = %v", redactions)
	}
	text := string(out)
	if strings.Contains(text, "password: c") || strings.Contains(text, "token: d") || strings.Contains(text, "kubeconfig: e") {
		t.Errorf("values not redacted:\n%s", text)
	}
}

func TestExportValuesBadYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(path, []byte("not: [valid"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ExportBundle(context.Background(), nil, BundleOptions{
		Include: []string{"values"}, Redact: true, ValuesFiles: []string{path},
	}); err == nil {
		t.Error("invalid values file accepted")
	}
}

func TestReadBundleUnsafeManifestPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "b.tar.gz")
	writeRawTar(t, path, []tarEntry{
		{name: "manifest.json", body: []byte(`{"apiVersion":"ocloud.openshift.io/bundle/v1","kind":"SiteBundle","schema":"v1","release":"4.22","files":[{"path":"../evil","sha256":"x"}]}`), typeflag: tar.TypeReg},
	})
	if _, err := ReadBundle(path); err == nil || !strings.Contains(err.Error(), "unsafe") {
		t.Errorf("unsafe manifest path: %v", err)
	}
	if _, err := ReadBundle(filepath.Join(t.TempDir(), "missing.tar.gz")); err == nil {
		t.Error("missing archive accepted")
	}
}

func TestReadBundleCorruptTar(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.tar.gz")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	_, _ = gz.Write([]byte("this is not a tar stream"))
	_ = gz.Close()
	_ = f.Close()
	if _, err := ReadBundle(path); err == nil {
		t.Error("corrupt tar accepted")
	}
}

func TestImportBundleReadErrorAndBadObject(t *testing.T) {
	if _, err := ImportBundle(context.Background(), kubetest.Clients(nil), BundleImportOptions{BundlePath: filepath.Join(t.TempDir(), "missing")}); err == nil {
		t.Error("missing bundle accepted")
	}
	files := map[string][]byte{
		"templates/widget.yaml": []byte("apiVersion: v1\nkind: Widget\nmetadata:\n  name: w\n  namespace: ns\n"),
	}
	manifest := BundleManifest{
		APIVersion: BundleAPIVersion, Kind: BundleKind, Schema: BundleSchema, Release: "4.22",
		Files: fileEntries(files, func(string, []byte) (string, string) { return "", "" }),
	}
	path := filepath.Join(t.TempDir(), "widget.tar.gz")
	if err := WriteBundle(path, &Bundle{Manifest: manifest, Files: files}); err != nil {
		t.Fatal(err)
	}
	if _, err := ImportBundle(context.Background(), kubetest.Clients(nil), BundleImportOptions{BundlePath: path}); err == nil {
		t.Error("unsupported object accepted")
	}
}

func TestImportInfraInvalidNamespace(t *testing.T) {
	data := []byte("namespace: bad_ns\nlocation:\n  name: loc\n  address: addr\nsite:\n  name: site\npool:\n  name: pool\n")
	if _, _, err := importInfra(context.Background(), kubetest.Clients(nil), data, BundleImportOptions{}); err == nil {
		t.Error("invalid namespace accepted")
	}
}

func TestTemplateRenamesBadYAML(t *testing.T) {
	files := map[string][]byte{"templates/bad.yaml": []byte("not: [valid")}
	if got := templateRenames(files, "new"); len(got) != 0 {
		t.Errorf("renames = %v", got)
	}
}

func TestRewriteObjectEdgeCases(t *testing.T) {
	ct := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "clcm.openshift.io/v1alpha1", "kind": "ClusterTemplate",
		"metadata": map[string]any{"name": "old.v1"},
		"spec":     map[string]any{"name": "old", "version": "v1"},
	}}
	rewriteObject(ct, nil)
	if ct.GetName() != "old.v1" {
		t.Errorf("unexpected rename with no mapping: %s", ct.GetName())
	}
	cm := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "old-cm"},
		"data":     map[string]any{clusterInstanceDefaultsKey: "not: [valid"},
	}}
	rewriteConfigMapName(cm, "old", "new")
}

func TestDecodeObjectsSkipsEmpty(t *testing.T) {
	objs, err := decodeObjects([]byte("---\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: a\n"))
	if err != nil || len(objs) != 1 {
		t.Errorf("objs = %d, %v", len(objs), err)
	}
	if _, err := decodeObjects([]byte("just-a-string")); err == nil {
		t.Error("scalar document accepted")
	}
}

func TestRenderGitOpsMissingValuesAndPolicyRepo(t *testing.T) {
	if _, err := RenderGitOps(GitOpsOptions{ValuesFile: filepath.Join(t.TempDir(), "missing")}); err == nil {
		t.Error("missing values accepted")
	}
	pkg, err := RenderGitOps(GitOpsOptions{
		ValuesFile:       writeGitOpsValues(t, "sno", 0),
		PolicyRepository: filepath.Join(t.TempDir(), "no-repo"),
		PolicyVersion:    "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, note := range pkg.Manifest.Notes {
		if strings.Contains(note, "could not be resolved") {
			found = true
		}
	}
	if !found {
		t.Errorf("notes = %v", pkg.Manifest.Notes)
	}
}

func TestRenderGitOpsBadUUID(t *testing.T) {
	if _, err := RenderGitOps(GitOpsOptions{
		ValuesFile: writeGitOpsValues(t, "sno", 0),
		UUID:       "not-a-uuid",
	}); err == nil {
		t.Error("bad UUID accepted")
	}
}

func TestKustomizationMapInput(t *testing.T) {
	got := string(kustomizationDir(map[string][]byte{"policies/b": nil, "policies/a": nil}, "policies"))
	if !strings.Contains(got, "- a\n- b\n") {
		t.Errorf("kustomization = %q", got)
	}
}

func TestResolveRevisionNoMatch(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	repo := t.TempDir()
	cmd := exec.Command(git, "init", "-q", "-b", "main")
	cmd.Dir = repo
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	if got := resolveRevision(repo, "does-not-exist"); got != "" {
		t.Errorf("unmatched ref = %q", got)
	}
}

func TestWriteGitOpsErrors(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "sub"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	pkg := &GitOpsPackage{Files: map[string][]byte{"sub/file.yaml": []byte("x")}}
	if err := WriteGitOps(root, pkg, false); err == nil {
		t.Error("MkdirAll over a file accepted")
	}
	if err := os.Remove(filepath.Join(root, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "sub", "file.yaml"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteGitOps(root, pkg, false); err == nil {
		t.Error("writing over a directory accepted")
	}
	filePath := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(filePath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteGitOps(filePath, pkg, false); err == nil {
		t.Error("output root that is a file accepted")
	}
}
func TestExportValuesUnredactedRejectsSecrets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(path, []byte("name: example\npullSecret: c2VjcmV0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ExportBundle(context.Background(), nil, BundleOptions{
		Include: []string{"values"}, Redact: false, ValuesFiles: []string{path},
	}); err == nil || !strings.Contains(err.Error(), "--redact") {
		t.Errorf("unredacted secret values: %v", err)
	}
	if err := rejectSecretValues([]byte("pullSecretFile: /path/to/secret\n")); err != nil {
		t.Errorf("secret file reference is not a payload: %v", err)
	}
}

func TestExportAlwaysStripsBMCUserinfo(t *testing.T) {
	bundle := exportTestBundle(t, func(opts *BundleOptions) { opts.Redact = false })
	lab := string(bundle.Files["infra/lab.yaml"])
	if strings.Contains(lab, "user:pass@") {
		t.Errorf("BMC userinfo exported with --redact=false:\n%s", lab)
	}
}
func TestExportBundleRequiresHub(t *testing.T) {
	if _, err := ExportBundle(context.Background(), nil, BundleOptions{Include: []string{"infra"}}); err == nil ||
		!strings.Contains(err.Error(), "requires a hub") {
		t.Errorf("nil client: %v", err)
	}
}

func TestImportRank(t *testing.T) {
	for kind, want := range map[string]int{
		"Namespace": 0, "ConfigMap": 1, "HardwareProfile": 2,
		"FirmwareCatalog": 2, "ClusterTemplate": 3, "Widget": 4,
	} {
		obj := &unstructured.Unstructured{Object: map[string]any{"kind": kind}}
		if got := importRank(obj); got != want {
			t.Errorf("%s rank = %d, want %d", kind, got, want)
		}
	}
}

func TestExportListErrors(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil)
	fake := c.Dyn.(*dynfake.FakeDynamicClient)
	fake.PrependReactor("list", "hardwareprofiles", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("hardware list failed")
	})
	if _, err := ExportBundle(ctx, c, BundleOptions{Namespace: "ns", Include: []string{"hwprofiles"}}); err == nil ||
		!strings.Contains(err.Error(), "hardware list failed") {
		t.Errorf("hardware list: %v", err)
	}

	c = kubetest.Clients(nil)
	fake = c.Dyn.(*dynfake.FakeDynamicClient)
	fake.PrependReactor("list", "firmwarecatalogs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("firmware list failed")
	})
	if _, err := ExportBundle(ctx, c, BundleOptions{Namespace: "ns", OCMVersion: "5.1", Include: []string{"hwprofiles"}}); err == nil ||
		!strings.Contains(err.Error(), "firmware list failed") {
		t.Errorf("firmware list: %v", err)
	}

	c = kubetest.Clients(nil)
	fake = c.Dyn.(*dynfake.FakeDynamicClient)
	fake.PrependReactor("list", "clustertemplates", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("template list failed")
	})
	if _, err := ExportBundle(ctx, c, BundleOptions{Namespace: "ns", Include: []string{"templates"}}); err == nil ||
		!strings.Contains(err.Error(), "template list failed") {
		t.Errorf("template list: %v", err)
	}
}

func TestImportInfraApplyError(t *testing.T) {
	bundle := exportTestBundle(t, func(opts *BundleOptions) { opts.Include = []string{"infra"} })
	path := filepath.Join(t.TempDir(), "infra.tar.gz")
	if err := WriteBundle(path, bundle); err != nil {
		t.Fatal(err)
	}
	target := kubetest.Clients(nil)
	fake := target.Dyn.(*dynfake.FakeDynamicClient)
	fake.PrependReactor("create", "resourcepools", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("create refused")
	})
	if _, err := ImportBundle(context.Background(), target, BundleImportOptions{BundlePath: path}); err == nil ||
		!strings.Contains(err.Error(), "create refused") {
		t.Errorf("apply error: %v", err)
	}
}

func TestReadBundleTooLarge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "big.tar.gz")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "big", Mode: 0o600, Size: 65 << 20, Typeflag: tar.TypeReg})
	_ = tw.Close()
	_ = gz.Close()
	_ = f.Close()
	if _, err := ReadBundle(path); err == nil || !strings.Contains(err.Error(), "larger") {
		t.Errorf("oversized bundle: %v", err)
	}
}

func TestWriteBundleManifestIsSeparate(t *testing.T) {
	bundle := &Bundle{
		Manifest: BundleManifest{APIVersion: BundleAPIVersion, Kind: BundleKind, Schema: BundleSchema, Release: "4.22"},
		Files:    map[string][]byte{"values/v.yaml": []byte("name: example\n")},
	}
	path := filepath.Join(t.TempDir(), "b.tar.gz")
	if err := WriteBundle(path, bundle); err != nil {
		t.Fatal(err)
	}
	if _, ok := bundle.Files[bundleManifestName]; ok {
		t.Error("WriteBundle mutated the caller's files")
	}
	read, err := ReadBundle(path)
	if err != nil {
		t.Fatal(err)
	}
	if read.Manifest.APIVersion != BundleAPIVersion {
		t.Errorf("manifest = %+v", read.Manifest)
	}
	if _, ok := read.Files["values/v.yaml"]; !ok {
		t.Errorf("files = %v", keys(read.Files))
	}
}
func TestNormalizeIncludesSkipsEmpty(t *testing.T) {
	got, err := normalizeIncludes([]string{"infra", "", "values"})
	if err != nil || len(got) != 2 {
		t.Errorf("got %v, %v", got, err)
	}
}

func TestExportTemplateSharedConfigMap(t *testing.T) {
	ctx := context.Background()
	cm := kubetest.Obj("v1", "ConfigMap", "ns", "shared", map[string]any{
		"data": map[string]any{clusterInstanceDefaultsKey: "extraLabels: {}\n"},
	})
	ct := kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "ns", "shared.v1", map[string]any{
		"spec": map[string]any{
			"name": "shared", "version": "v1",
			"templateDefaults": map[string]any{
				"clusterInstanceDefaults": "shared",
				"policyTemplateDefaults":  "shared",
			},
		},
	})
	bundle, err := ExportBundle(ctx, kubetest.Clients(nil, ct, cm), BundleOptions{Namespace: "ns", Include: []string{"templates"}})
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for path := range bundle.Files {
		if strings.Contains(path, "configmap-") {
			count++
		}
	}
	if count != 1 {
		t.Errorf("shared ConfigMap written %d times", count)
	}
}

func TestExportExtraManifestsDuplicateRefs(t *testing.T) {
	ctx := context.Background()
	cm := kubetest.Obj("v1", "ConfigMap", "ns", "defaults", map[string]any{
		"data": map[string]any{clusterInstanceDefaultsKey: "extraManifestsRefs:\n  - name: extra\n  - name: extra\n"},
	})
	extra := kubetest.Obj("v1", "ConfigMap", "ns", "extra", map[string]any{"data": map[string]any{"a": "b"}})
	ct := kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "ns", "dup.v1", map[string]any{
		"spec": map[string]any{
			"name": "dup", "version": "v1",
			"templateDefaults": map[string]any{"clusterInstanceDefaults": "defaults"},
		},
	})
	bundle, err := ExportBundle(ctx, kubetest.Clients(nil, ct, cm, extra), BundleOptions{Namespace: "ns", Include: []string{"templates"}})
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for path := range bundle.Files {
		if strings.Contains(path, "configmap-ns-extra") {
			count++
		}
	}
	if count != 1 {
		t.Errorf("duplicate extra ConfigMap written %d times", count)
	}
}

func TestReadBundleManifestListsItself(t *testing.T) {
	path := filepath.Join(t.TempDir(), "b.tar.gz")
	writeRawTar(t, path, []tarEntry{
		{name: "manifest.json", body: []byte(`{"apiVersion":"ocloud.openshift.io/bundle/v1","kind":"SiteBundle","schema":"v1","release":"4.22","files":[{"path":"manifest.json","sha256":"x"}]}`), typeflag: tar.TypeReg},
	})
	if _, err := ReadBundle(path); err == nil || !strings.Contains(err.Error(), "unsafe") {
		t.Errorf("self-listed manifest: %v", err)
	}
}

func TestTemplateRenamesEdgeCases(t *testing.T) {
	files := map[string][]byte{
		"templates/a.yaml": []byte("apiVersion: clcm.openshift.io/v1alpha1\nkind: ClusterTemplate\nmetadata:\n  name: x\nspec:\n  version: v1\n"),
	}
	if got := templateRenames(files, "new"); len(got) != 0 {
		t.Errorf("nameless template produced %v", got)
	}
	if got := templateRenames(files, ""); len(got) != 0 {
		t.Errorf("empty rename produced %v", got)
	}
}

func TestRewriteObjectNoMatch(t *testing.T) {
	cm := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "other-cm"},
		"data":     map[string]any{clusterInstanceDefaultsKey: "extraLabels: {}\n"},
	}}
	rewriteObject(cm, map[string]string{"old": "new"})
	if cm.GetName() != "other-cm" {
		t.Errorf("unrelated ConfigMap renamed to %s", cm.GetName())
	}
	cm2 := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "old-cm"},
		"data":     map[string]any{clusterInstanceDefaultsKey: "extraLabels: {}\n"},
	}}
	rewriteConfigMapName(cm2, "old", "new")
}

func TestDecodeObjectsSkipsNull(t *testing.T) {
	objs, err := decodeObjects([]byte("null\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: a\n"))
	if err != nil || len(objs) != 1 {
		t.Errorf("objs = %d, %v", len(objs), err)
	}
}

func TestArgoApplicationOverrides(t *testing.T) {
	values := &render.Values{Name: "app", Version: "v1", Namespace: "ns"}
	app := argoApplication(values, GitOpsOptions{
		ArgoRepoURL:  "https://example.com/repo.git",
		ArgoRevision: "v1.2.3",
		ArgoPath:     "apps/app",
	})
	source, _, _ := unstructured.NestedMap(app.Object, "spec", "source")
	if source["repoURL"] != "https://example.com/repo.git" || source["targetRevision"] != "v1.2.3" || source["path"] != "apps/app" {
		t.Errorf("source = %v", source)
	}
}

func TestResolveRevisionNonHex40(t *testing.T) {
	if got := resolveRevision(filepath.Join(t.TempDir(), "missing"), strings.Repeat("g", 40)); got != "" {
		t.Errorf("non-hex 40-char ref = %q", got)
	}
}

func TestRedactSecretStringData(t *testing.T) {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]any{"name": "s", "annotations": map[string]any{"keep": "yes"}},
		"stringData": map[string]any{"token": "secret"},
	}}
	red := redactSecret(obj)
	values, _, _ := unstructured.NestedStringMap(red.Object, "stringData")
	if values["token"] != "" {
		t.Errorf("stringData = %v", values)
	}
	if red.GetAnnotations()["keep"] != "yes" {
		t.Errorf("annotations = %v", red.GetAnnotations())
	}
}
func TestWriteBundleRenameError(t *testing.T) {
	dir := t.TempDir()
	bundle := &Bundle{
		Manifest: BundleManifest{APIVersion: BundleAPIVersion, Kind: BundleKind, Schema: BundleSchema, Release: "4.22"},
		Files:    map[string][]byte{"a.yaml": []byte("x")},
	}
	if err := WriteBundle(dir, bundle); err == nil {
		t.Error("renaming over a directory succeeded")
	}
}

func TestWriteBundleInvalidTarPath(t *testing.T) {
	bundle := &Bundle{
		Manifest: BundleManifest{APIVersion: BundleAPIVersion, Kind: BundleKind, Schema: BundleSchema, Release: "4.22"},
		Files:    map[string][]byte{"bad\x00name": []byte("x")},
	}
	if err := WriteBundle(filepath.Join(t.TempDir(), "bad.tar.gz"), bundle); err == nil {
		t.Error("NUL path accepted")
	}
}

func TestReadBundleTruncatedBody(t *testing.T) {
	path := filepath.Join(t.TempDir(), "truncated.tar.gz")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "big", Mode: 0o600, Size: 100, Typeflag: tar.TypeReg})
	_, _ = tw.Write([]byte("short"))
	_ = tw.Close()
	_ = gz.Close()
	_ = f.Close()
	if _, err := ReadBundle(path); err == nil {
		t.Error("truncated tar body accepted")
	}
}
