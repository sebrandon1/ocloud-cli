package ocloud

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/sebrandon1/go-toolbox/yamlx"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

// BundleIncludes are the sections a site bundle can carry.
var BundleIncludes = []string{"infra", "templates", "hwprofiles", "values"}

// BundleOptions configures ExportBundle.
type BundleOptions struct {
	Namespace        string
	Pool             string
	Include          []string
	Redact           bool
	ValuesFiles      []string
	OCMVersion       string
	CLIVersion       string
	PolicyVersion    string
	PolicyRepository string
	PolicyRevision   string
}

// ExportBundle gathers a portable, redacted site package. Secret payloads,
// kubeconfigs and hub URLs are never included.
func ExportBundle(ctx context.Context, c *kube.Clients, opts BundleOptions) (*Bundle, error) {
	includes, err := normalizeIncludes(opts.Include)
	if err != nil {
		return nil, err
	}
	release := opts.OCMVersion
	if release == "" {
		release = version.Default
	}
	profile, err := version.RequireProfile(release)
	if err != nil {
		return nil, err
	}
	bundle := &Bundle{
		Manifest: BundleManifest{
			APIVersion: BundleAPIVersion,
			Kind:       BundleKind,
			Schema:     BundleSchema,
			CLIVersion: opts.CLIVersion,
			Release:    profile.Release,
			Profile:    profile.Release,
			Policy: SourceRef{
				Repository: opts.PolicyRepository,
				Version:    opts.PolicyVersion,
				Revision:   opts.PolicyRevision,
			},
			Includes: includes,
		},
		Files: map[string][]byte{},
	}
	for _, section := range includes {
		if c == nil && section != "values" {
			return nil, fmt.Errorf("exporting %s requires a hub", section)
		}
		switch section {
		case "infra":
			err = exportInfra(ctx, c, opts, bundle)
		case "templates":
			err = exportTemplates(ctx, c, opts, bundle)
		case "hwprofiles":
			err = exportHardware(ctx, c, opts, profile, bundle)
		case "values":
			err = exportValues(opts, bundle)
		}
		if err != nil {
			return nil, fmt.Errorf("exporting %s: %w", section, err)
		}
	}
	bundle.Manifest.Files = fileEntries(bundle.Files, func(_ string, data []byte) (string, string) {
		return kindName(data)
	})
	return bundle, nil
}

func normalizeIncludes(include []string) ([]string, error) {
	if len(include) == 0 {
		return append([]string(nil), BundleIncludes...), nil
	}
	seen := map[string]bool{}
	var out []string
	for _, section := range include {
		section = strings.TrimSpace(section)
		if section == "" {
			continue
		}
		if !slices.Contains(BundleIncludes, section) {
			return nil, fmt.Errorf("unknown --include section %q (valid: %s)", section, strings.Join(BundleIncludes, ", "))
		}
		if !seen[section] {
			seen[section] = true
			out = append(out, section)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("--include names no sections")
	}
	return out, nil
}

func exportInfra(ctx context.Context, c *kube.Clients, opts BundleOptions, bundle *Bundle) error {
	namespace := opts.Namespace
	if namespace == "" {
		namespace = DefaultOCMNamespace
	}
	cfg, notes, err := ExportLab(ctx, c.Dyn, namespace, opts.Pool)
	if err != nil {
		return err
	}
	for i := range cfg.Servers {
		cfg.Servers[i].BMC.Address = RedactAddress(cfg.Servers[i].BMC.Address)
	}
	data, err := yamlx.Marshal(cfg)
	if err != nil {
		return err
	}
	bundle.Files["infra/lab.yaml"] = append(data, '\n')
	bundle.Manifest.Notes = append(bundle.Manifest.Notes, notes...)
	return nil
}

func exportTemplates(ctx context.Context, c *kube.Clients, opts BundleOptions, bundle *Bundle) error {
	list, err := c.Dyn.Resource(kube.GVRClusterTemplate).Namespace(opts.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for i := range list.Items {
		ct := sanitize(&list.Items[i])
		name := safeName("clustertemplate-" + ct.GetNamespace() + "-" + ct.GetName())
		data, err := yamlx.Marshal(ct.Object)
		if err != nil {
			return err
		}
		bundle.Files[filepath.ToSlash(filepath.Join("templates", name))] = append(data, '\n')
		if err := exportTemplateConfigMaps(ctx, c, ct, bundle); err != nil {
			return err
		}
	}
	return nil
}

func exportTemplateConfigMaps(ctx context.Context, c *kube.Clients, ct *unstructured.Unstructured, bundle *Bundle) error {
	seen := map[string]bool{}
	for _, key := range []string{"clusterInstanceDefaults", "policyTemplateDefaults"} {
		name, _, _ := unstructured.NestedString(ct.Object, "spec", "templateDefaults", key)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		cm, err := c.Dyn.Resource(kube.GVRConfigMap).Namespace(ct.GetNamespace()).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("reading ConfigMap %s/%s: %w", ct.GetNamespace(), name, err)
		}
		if err := addConfigMap(bundle, sanitize(cm)); err != nil {
			return err
		}
		if key == "clusterInstanceDefaults" {
			if err := exportExtraManifests(ctx, c, ct.GetNamespace(), cm, seen, bundle); err != nil {
				return err
			}
		}
	}
	bundle.Manifest.Redactions = append(bundle.Manifest.Redactions, Redaction{
		Path:   "templates/" + ct.GetNamespace() + "/" + ct.GetName(),
		Reason: "Secret payloads are not exported; templates reference the pull Secret by name",
	})
	return nil
}

func exportExtraManifests(ctx context.Context, c *kube.Clients, namespace string, cm *unstructured.Unstructured, seen map[string]bool, bundle *Bundle) error {
	data, _, _ := unstructured.NestedStringMap(cm.Object, "data")
	var defaults struct {
		ExtraManifestsRefs []struct {
			Name string `yaml:"name"`
		} `yaml:"extraManifestsRefs"`
		PullSecretRef struct {
			Name string `yaml:"name"`
		} `yaml:"pullSecretRef"`
	}
	if err := yamlx.Unmarshal([]byte(data[clusterInstanceDefaultsKey]), &defaults); err != nil {
		return nil
	}
	for _, ref := range defaults.ExtraManifestsRefs {
		if ref.Name == "" || seen[ref.Name] {
			continue
		}
		seen[ref.Name] = true
		extra, err := c.Dyn.Resource(kube.GVRConfigMap).Namespace(namespace).Get(ctx, ref.Name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("reading ConfigMap %s/%s: %w", namespace, ref.Name, err)
		}
		if err := addConfigMap(bundle, sanitize(extra)); err != nil {
			return err
		}
	}
	if defaults.PullSecretRef.Name != "" {
		bundle.Manifest.Redactions = append(bundle.Manifest.Redactions, Redaction{
			Path:   "templates/" + namespace + "/" + defaults.PullSecretRef.Name,
			Reason: "pull Secret is referenced by name and must be supplied on the target hub",
		})
	}
	return nil
}

func addConfigMap(bundle *Bundle, cm *unstructured.Unstructured) error {
	name := safeName("configmap-" + cm.GetNamespace() + "-" + cm.GetName())
	path := filepath.ToSlash(filepath.Join("templates", name))
	if _, exists := bundle.Files[path]; exists {
		return nil
	}
	data, err := yamlx.Marshal(cm.Object)
	if err != nil {
		return err
	}
	bundle.Files[path] = append(data, '\n')
	return nil
}

func exportHardware(ctx context.Context, c *kube.Clients, opts BundleOptions, profile version.Profile, bundle *Bundle) error {
	profiles, err := c.Dyn.Resource(kube.GVRHardwareProfile).Namespace(opts.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for i := range profiles.Items {
		hwProfile := ExportHardwareProfile(&profiles.Items[i])
		data, err := yamlx.Marshal(hwProfile.Object)
		if err != nil {
			return err
		}
		name := safeName("hardwareprofile-" + hwProfile.GetNamespace() + "-" + hwProfile.GetName())
		bundle.Files[filepath.ToSlash(filepath.Join("hwprofiles", name))] = append(data, '\n')
	}
	if !profile.FirmwareCatalog {
		return nil
	}
	catalogs, err := c.Dyn.Resource(kube.GVRFirmwareCatalog).Namespace(opts.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for i := range catalogs.Items {
		catalog := sanitize(&catalogs.Items[i])
		data, err := yamlx.Marshal(catalog.Object)
		if err != nil {
			return err
		}
		name := safeName("firmwarecatalog-" + catalog.GetNamespace() + "-" + catalog.GetName())
		bundle.Files[filepath.ToSlash(filepath.Join("hwprofiles", name))] = append(data, '\n')
	}
	return nil
}

func exportValues(opts BundleOptions, bundle *Bundle) error {
	if len(opts.ValuesFiles) == 0 {
		bundle.Manifest.Notes = append(bundle.Manifest.Notes,
			"no values files were supplied; pass --values to include them")
	}
	for _, path := range opts.ValuesFiles {
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name := filepath.Base(path)
		if opts.Redact {
			var redactions []Redaction
			raw, redactions, err = redactValues(raw, "values/"+name)
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			bundle.Manifest.Redactions = append(bundle.Manifest.Redactions, redactions...)
		} else if err := rejectSecretValues(raw); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		bundle.Files[filepath.ToSlash(filepath.Join("values", name))] = raw
	}
	return nil
}

// Values keys that hold secret material, and keys that point at it.
var (
	secretValueKeys     = []string{"pullSecret", "sshPublicKey", "password", "token", "kubeconfig", "secret"}
	secretReferenceKeys = []string{"pullSecretFile", "sshPublicKeyFile"}
)

// redactValues removes references to local secret material from a values
// file. The referenced files themselves are never read into a bundle.
func redactValues(raw []byte, path string) ([]byte, []Redaction, error) {
	var values map[string]any
	if err := yamlx.Unmarshal(raw, &values); err != nil {
		return nil, nil, err
	}
	var redactions []Redaction
	for _, key := range secretValueKeys {
		if _, ok := values[key]; !ok {
			continue
		}
		values[key] = ""
		redactions = append(redactions, Redaction{Path: path, Reason: key + " omitted; supply it on the target hub"})
	}
	for _, key := range secretReferenceKeys {
		if _, ok := values[key]; !ok {
			continue
		}
		if key == "pullSecretFile" {
			values[key] = "pull-secret.json"
		} else {
			values[key] = "ssh-public-key.pub"
		}
		redactions = append(redactions, Redaction{Path: path, Reason: key + " omitted; supply it on the target hub"})
	}
	out, err := yamlx.Marshal(values)
	if err != nil {
		return nil, nil, err
	}
	return append(out, '\n'), redactions, nil
}

// rejectSecretValues keeps an unredacted export from carrying secret
// payloads. Paths to secret files are references, not payloads, so they are
// allowed; inline secret fields are not.
func rejectSecretValues(raw []byte) error {
	var values map[string]any
	if err := yamlx.Unmarshal(raw, &values); err != nil {
		return err
	}
	for _, key := range secretValueKeys {
		if value, ok := values[key]; ok && value != nil && value != "" {
			return fmt.Errorf("values contain %s; use --redact", key)
		}
	}
	return nil
}

// WriteBundle writes a deterministic tar.gz. Files are sorted and carry no
// timestamps, so the same input produces the same archive.
func WriteBundle(path string, bundle *Bundle) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".bundle-*.tar.gz")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(tmpName)
		}
	}()
	files := make(map[string][]byte, len(bundle.Files))
	for name, data := range bundle.Files {
		if name != bundleManifestName {
			files[name] = data
		}
	}
	manifest := bundle.Manifest
	manifest.Files = fileEntries(files, func(_ string, data []byte) (string, string) {
		return kindName(data)
	})
	manifestRaw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	manifestRaw = append(manifestRaw, '\n')
	gz := gzip.NewWriter(tmp)
	tw := tar.NewWriter(gz)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	// The manifest goes first so a reader can validate before unpacking.
	names = append([]string{bundleManifestName}, names...)
	for _, name := range names {
		if !filepath.IsLocal(name) {
			return fmt.Errorf("unsafe bundle path %q", name)
		}
		data := manifestRaw
		if name != bundleManifestName {
			data = files[name]
		}
		hdr := &tar.Header{
			Name:     filepath.ToSlash(name),
			Mode:     bundleFileMode,
			Size:     int64(len(data)),
			Typeflag: tar.TypeReg,
			Format:   tar.FormatPAX,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if _, err := tw.Write(data); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if renameErr := os.Rename(tmpName, path); renameErr != nil {
		err = renameErr
		return err
	}
	return nil
}

// ReadBundle validates the archive, manifest and every hash before returning
// any content. It is the only entry point import uses.
func ReadBundle(path string) (*Bundle, error) {
	files, err := readTarGz(path)
	if err != nil {
		return nil, err
	}
	manifestRaw, ok := files[bundleManifestName]
	if !ok {
		return nil, fmt.Errorf("%s has no %s", path, bundleManifestName)
	}
	var manifest BundleManifest
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", bundleManifestName, err)
	}
	if manifest.APIVersion != BundleAPIVersion || manifest.Kind != BundleKind || manifest.Schema != BundleSchema {
		return nil, fmt.Errorf("unsupported bundle %s/%s schema %q", manifest.APIVersion, manifest.Kind, manifest.Schema)
	}
	if _, err := version.RequireProfile(manifest.Release); err != nil {
		return nil, err
	}
	listed := map[string]bool{}
	for _, entry := range manifest.Files {
		if entry.Path == bundleManifestName || !filepath.IsLocal(entry.Path) {
			return nil, fmt.Errorf("manifest lists unsafe path %q", entry.Path)
		}
		data, ok := files[entry.Path]
		if !ok {
			return nil, fmt.Errorf("bundle is missing %s", entry.Path)
		}
		if sha256Hex(data) != entry.SHA256 {
			return nil, fmt.Errorf("%s failed its sha256 check", entry.Path)
		}
		listed[entry.Path] = true
	}
	for name := range files {
		if name == bundleManifestName {
			continue
		}
		if !listed[name] {
			return nil, fmt.Errorf("bundle contains unlisted file %s", name)
		}
	}
	delete(files, bundleManifestName)
	return &Bundle{Manifest: manifest, Files: files}, nil
}

func readTarGz(path string) (map[string][]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)
	files := map[string][]byte{}
	const maxSize = 64 << 20
	var total int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != 0 {
			return nil, fmt.Errorf("bundle entry %s is not a regular file", hdr.Name)
		}
		if !filepath.IsLocal(hdr.Name) {
			return nil, fmt.Errorf("bundle entry %q is not a safe path", hdr.Name)
		}
		if _, exists := files[hdr.Name]; exists {
			return nil, fmt.Errorf("bundle contains %s twice", hdr.Name)
		}
		total += hdr.Size
		if total > maxSize {
			return nil, fmt.Errorf("bundle is larger than %d bytes", maxSize)
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxSize))
		if err != nil {
			return nil, err
		}
		files[hdr.Name] = data
	}
	return files, nil
}

// BundleImportOptions configures ImportBundle.
type BundleImportOptions struct {
	BundlePath     string
	Namespace      string
	Pool           string
	Name           string
	ClusterName    string
	DryRun         bool
	CredentialsDir string
	TargetRelease  string
}

// BundleImportResult is the apply preview or outcome of a bundle import.
type BundleImportResult struct {
	Manifest BundleManifest `json:"manifest" yaml:"manifest"`
	Results  []Result       `json:"results" yaml:"results"`
	Notes    []string       `json:"notes,omitempty" yaml:"notes,omitempty"`
}

// ImportBundle validates a bundle and applies it. Validation completes before
// any write, so an incompatible or corrupt bundle changes nothing.
func ImportBundle(ctx context.Context, c *kube.Clients, opts BundleImportOptions) (*BundleImportResult, error) {
	bundle, err := ReadBundle(opts.BundlePath)
	if err != nil {
		return nil, err
	}
	if opts.TargetRelease != "" {
		target, err := version.RequireProfile(opts.TargetRelease)
		if err != nil {
			return nil, err
		}
		if target.Release != bundle.Manifest.Release {
			return nil, fmt.Errorf("bundle was exported from O-Cloud Manager %s, not %s", bundle.Manifest.Release, target.Release)
		}
	}
	out := &BundleImportResult{Manifest: bundle.Manifest, Notes: append([]string(nil), bundle.Manifest.Notes...)}
	renames := templateRenames(bundle.Files, opts.Name)
	if data, ok := bundle.Files["infra/lab.yaml"]; ok {
		results, notes, err := importInfra(ctx, c, data, opts)
		out.Results = append(out.Results, results...)
		out.Notes = append(out.Notes, notes...)
		if err != nil {
			return out, err
		}
	}
	var objects []*unstructured.Unstructured
	for _, section := range []string{"templates", "hwprofiles"} {
		paths := bundlePaths(bundle.Files, section)
		for _, path := range paths {
			objs, err := decodeObjects(bundle.Files[path])
			if err != nil {
				return out, fmt.Errorf("%s: %w", path, err)
			}
			objects = append(objects, objs...)
		}
	}
	// ConfigMaps and namespaces first: a ClusterTemplate must not be created
	// before the defaults it references.
	sort.SliceStable(objects, func(i, j int) bool { return importRank(objects[i]) < importRank(objects[j]) })
	for _, obj := range objects {
		results, err := importObject(ctx, c, obj, opts, renames)
		out.Results = append(out.Results, results...)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func importRank(obj *unstructured.Unstructured) int {
	switch obj.GetKind() {
	case "Namespace":
		return 0
	case "ConfigMap":
		return 1
	case hardwareProfileKind, "FirmwareCatalog":
		return 2
	case "ClusterTemplate":
		return 3
	}
	return 4
}

func bundlePaths(files map[string][]byte, dir string) []string {
	var paths []string
	for path := range files {
		if strings.HasPrefix(path, dir+"/") {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	return paths
}

func importInfra(ctx context.Context, c *kube.Clients, data []byte, opts BundleImportOptions) ([]Result, []string, error) {
	dir, err := os.MkdirTemp("", "ocloud-import-")
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "lab.yaml")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return nil, nil, err
	}
	cfg, err := LoadLab(path)
	if err != nil {
		return nil, nil, err
	}
	if opts.Namespace != "" {
		cfg.Namespace = opts.Namespace
	}
	if opts.Pool != "" {
		cfg.Pool.Name = opts.Pool
	}
	if err := cfg.Validate(); err != nil {
		return nil, nil, err
	}
	results, err := Apply(ctx, c.Dyn, cfg, cfg.NamespaceFor(opts.Namespace), opts.DryRun)
	if err != nil {
		return results, nil, err
	}
	var notes []string
	if len(cfg.Servers) == 0 {
		return results, nil, nil
	}
	if opts.CredentialsDir == "" {
		notes = append(notes, "servers were not imported: the bundle has credential placeholders; pass --credentials-dir with the BMC files")
		return results, notes, nil
	}
	for i := range cfg.Servers {
		cfg.Servers[i].BMC.CredentialsFile = filepath.Join(opts.CredentialsDir, filepath.Base(cfg.Servers[i].BMC.CredentialsFile))
	}
	serverResults, err := AddServers(ctx, c, cfg, nil, opts.DryRun)
	results = append(results, serverResults...)
	return results, notes, err
}

func templateRenames(files map[string][]byte, name string) map[string]string {
	renames := map[string]string{}
	if name == "" {
		return renames
	}
	for _, path := range bundlePaths(files, "templates") {
		objs, err := decodeObjects(files[path])
		if err != nil {
			continue
		}
		for _, obj := range objs {
			if obj.GetKind() != "ClusterTemplate" {
				continue
			}
			old, _, _ := unstructured.NestedString(obj.Object, "spec", "name")
			if old != "" {
				renames[old] = name
			}
		}
	}
	return renames
}

func importObject(ctx context.Context, c *kube.Clients, obj *unstructured.Unstructured, opts BundleImportOptions, renames map[string]string) ([]Result, error) {
	if obj.GetKind() == "Secret" {
		return []Result{{Kind: "Secret", Name: obj.GetName(), Namespace: obj.GetNamespace(), Action: ActionSkipped, Detail: "Secret payloads are never imported"}}, nil
	}
	if opts.Namespace != "" && obj.GetNamespace() != "" {
		obj.SetNamespace(opts.Namespace)
	}
	if opts.Name != "" {
		rewriteObject(obj, renames)
	}
	switch obj.GetKind() {
	case "ClusterTemplate", "ConfigMap", "Namespace":
		objs := []*unstructured.Unstructured{}
		if obj.GetKind() != "Namespace" && obj.GetNamespace() != "" {
			objs = append(objs, namespaceObject(obj.GetNamespace()))
		}
		return ApplyTemplateObjects(ctx, c, append(objs, obj), opts.DryRun)
	case hardwareProfileKind:
		res, err := ApplyHardwareProfile(ctx, c.Dyn, obj, opts.DryRun)
		return []Result{res}, err
	case "FirmwareCatalog":
		res, err := Upsert(ctx, c.Dyn, kube.GVRFirmwareCatalog, obj, UpsertOptions{DryRun: opts.DryRun})
		return []Result{res}, err
	}
	gvr, err := gvrFor(obj)
	if err != nil {
		return nil, err
	}
	res, err := Upsert(ctx, c.Dyn, gvr, obj, UpsertOptions{DryRun: opts.DryRun})
	return []Result{res}, err
}

func namespaceObject(name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Namespace",
		"metadata":   map[string]any{"name": name},
	}}
}

func gvrFor(obj *unstructured.Unstructured) (schema.GroupVersionResource, error) {
	switch obj.GetKind() {
	case "Location":
		return kube.GVRLocation, nil
	case "OCloudSite":
		return kube.GVROCloudSite, nil
	case "ResourcePool":
		return kube.GVRResourcePool, nil
	case "ProvisioningRequest":
		return kube.GVRProvisioningRequest, nil
	}
	return schema.GroupVersionResource{}, fmt.Errorf("cannot import %s %s", obj.GetKind(), obj.GetName())
}

func rewriteObject(obj *unstructured.Unstructured, renames map[string]string) {
	switch obj.GetKind() {
	case "ClusterTemplate":
		old, _, _ := unstructured.NestedString(obj.Object, "spec", "name")
		name := renames[old]
		if name == "" {
			return
		}
		_ = unstructured.SetNestedField(obj.Object, name, "spec", "name")
		if rest, ok := strings.CutPrefix(obj.GetName(), old); ok {
			obj.SetName(name + rest)
		}
		for _, key := range []string{"clusterInstanceDefaults", "policyTemplateDefaults"} {
			ref, _, _ := unstructured.NestedString(obj.Object, "spec", "templateDefaults", key)
			if rest, ok := strings.CutPrefix(ref, old); ok {
				_ = unstructured.SetNestedField(obj.Object, name+rest, "spec", "templateDefaults", key)
			}
		}
	case "ConfigMap":
		for old, name := range renames {
			if rest, ok := strings.CutPrefix(obj.GetName(), old); ok {
				obj.SetName(name + rest)
				rewriteConfigMapName(obj, old, name)
				return
			}
		}
	}
}

func rewriteConfigMapName(obj *unstructured.Unstructured, old, name string) {
	data, _, _ := unstructured.NestedStringMap(obj.Object, "data")
	raw := data[clusterInstanceDefaultsKey]
	if raw == "" {
		return
	}
	var defaults map[string]any
	if err := yamlx.Unmarshal([]byte(raw), &defaults); err != nil {
		return
	}
	if labels, ok := defaults["extraLabels"].(map[string]any); ok {
		if managed, ok := labels["ManagedCluster"].(map[string]any); ok {
			if value, ok := managed[old+"-policy"]; ok {
				delete(managed, old+"-policy")
				managed[name+"-policy"] = value
			}
		}
	}
	if refs, ok := defaults["extraManifestsRefs"].([]any); ok {
		for _, raw := range refs {
			if ref, ok := raw.(map[string]any); ok {
				if n, _ := ref["name"].(string); strings.HasPrefix(n, old) {
					ref["name"] = name + strings.TrimPrefix(n, old)
				}
			}
		}
	}
	out, err := yamlx.Marshal(defaults)
	if err != nil {
		return
	}
	data[clusterInstanceDefaultsKey] = string(out)
	_ = unstructured.SetNestedStringMap(obj.Object, data, "data")
}

func decodeObjects(data []byte) ([]*unstructured.Unstructured, error) {
	dec := utilyaml.NewYAMLOrJSONDecoder(strings.NewReader(string(data)), 4096)
	var out []*unstructured.Unstructured
	for {
		var raw json.RawMessage
		err := dec.Decode(&raw)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		u := &unstructured.Unstructured{}
		if err := u.UnmarshalJSON(raw); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
}

// bundleFileMode is the mode every file in an archive carries.
const bundleFileMode = 0o600
