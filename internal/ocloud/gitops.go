package ocloud

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/fileutil"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
	"github.com/sebrandon1/ocloud-cli/internal/render"
)

// GitOps and bundle manifest identifiers. The schema version is part of the
// contract: a bundle with a newer schema is refused rather than guessed at.
const (
	GitOpsAPIVersion = "ocloud.openshift.io/gitops/v1"
	GitOpsKind       = "GitOpsManifest"
	BundleAPIVersion = "ocloud.openshift.io/bundle/v1"
	BundleKind       = "SiteBundle"
	BundleSchema     = "v1"

	gitopsManifestName = "gitops.json"
	bundleManifestName = "manifest.json"
	redactedMarker     = "ocloud.openshift.io/redacted"
)

// SourceRef pins where generated policy came from. Revision is the immutable
// commit a moving version such as main resolved to, when it could be resolved.
type SourceRef struct {
	Repository string `json:"repository,omitempty" yaml:"repository,omitempty"`
	Version    string `json:"version,omitempty" yaml:"version,omitempty"`
	Revision   string `json:"revision,omitempty" yaml:"revision,omitempty"`
}

// BundleFile records one file's identity and content hash.
type BundleFile struct {
	Path   string `json:"path" yaml:"path"`
	SHA256 string `json:"sha256" yaml:"sha256"`
	Kind   string `json:"kind,omitempty" yaml:"kind,omitempty"`
	Name   string `json:"name,omitempty" yaml:"name,omitempty"`
}

// Redaction says what was deliberately left out of a package.
type Redaction struct {
	Path   string `json:"path" yaml:"path"`
	Reason string `json:"reason" yaml:"reason"`
}

// GitOpsManifest describes a rendered kustomize package.
type GitOpsManifest struct {
	APIVersion string       `json:"apiVersion" yaml:"apiVersion"`
	Kind       string       `json:"kind" yaml:"kind"`
	Release    string       `json:"release" yaml:"release"`
	Profile    string       `json:"profile" yaml:"profile"`
	Policy     SourceRef    `json:"policy" yaml:"policy"`
	Files      []BundleFile `json:"files" yaml:"files"`
	Redactions []Redaction  `json:"redactions,omitempty" yaml:"redactions,omitempty"`
	Notes      []string     `json:"notes,omitempty" yaml:"notes,omitempty"`
}

// BundleManifest describes a portable site bundle.
type BundleManifest struct {
	APIVersion string       `json:"apiVersion" yaml:"apiVersion"`
	Kind       string       `json:"kind" yaml:"kind"`
	Schema     string       `json:"schema" yaml:"schema"`
	CLIVersion string       `json:"cliVersion" yaml:"cliVersion"`
	Release    string       `json:"release" yaml:"release"`
	Profile    string       `json:"profile" yaml:"profile"`
	Policy     SourceRef    `json:"policy" yaml:"policy"`
	Includes   []string     `json:"includes" yaml:"includes"`
	Files      []BundleFile `json:"files" yaml:"files"`
	Redactions []Redaction  `json:"redactions,omitempty" yaml:"redactions,omitempty"`
	Notes      []string     `json:"notes,omitempty" yaml:"notes,omitempty"`
}

// GitOpsOptions configures RenderGitOps.
type GitOpsOptions struct {
	ValuesFile       string
	OCMVersion       string
	Name             string
	Namespace        string
	ClusterName      string
	Site             string
	UUID             string
	ProvisionValues  string
	PolicyVersion    string
	PolicyRepository string
	PolicyRevision   string
	ArgoCD           bool
	ArgoRepoURL      string
	ArgoRevision     string
	ArgoPath         string
}

// GitOpsPackage is a rendered set of files plus its manifest.
type GitOpsPackage struct {
	Manifest GitOpsManifest
	Files    map[string][]byte
}

// Bundle is a portable site package. Files does not include the manifest.
type Bundle struct {
	Manifest BundleManifest
	Files    map[string][]byte
}

// RenderGitOps renders a kustomize-ready package from a values file. It never
// writes to disk and never includes Secret payloads.
func RenderGitOps(opts GitOpsOptions) (*GitOpsPackage, error) {
	values, err := render.LoadValues(opts.ValuesFile)
	if err != nil {
		return nil, err
	}
	if opts.Name != "" {
		values.Name = opts.Name
	}
	if opts.Namespace != "" {
		values.Namespace = opts.Namespace
	}
	release := opts.OCMVersion
	if release == "" {
		release = values.OCMVersion
	}
	if release == "" {
		release = version.Default
	}
	profile, err := version.RequireProfile(release)
	if err != nil {
		return nil, err
	}
	objs, err := render.Render(values, profile)
	if err != nil {
		return nil, err
	}
	ct := findRendered(objs, "ClusterTemplate")
	if ct == nil {
		return nil, fmt.Errorf("rendered objects contain no ClusterTemplate")
	}

	clusterName := opts.ClusterName
	if clusterName == "" {
		clusterName = values.Name
	}
	policy := SourceRef{Repository: opts.PolicyRepository, Version: opts.PolicyVersion}
	if policy.Version == "" {
		policy.Version = "main"
	}
	policy.Revision = opts.PolicyRevision
	if policy.Revision == "" && policy.Repository != "" {
		policy.Revision = resolveRevision(policy.Repository, policy.Version)
	}

	pr, err := gitOpsProvisionRequest(opts, values, profile, clusterName)
	if err != nil {
		return nil, err
	}
	if err := ValidateParameters(ct, pr.Object["spec"].(map[string]any)["templateParameters"].(map[string]any)); err != nil {
		return nil, err
	}
	policies := policyObjects(values, profile, clusterName, policy)

	pkg := &GitOpsPackage{
		Manifest: GitOpsManifest{
			APIVersion: GitOpsAPIVersion,
			Kind:       GitOpsKind,
			Release:    profile.Release,
			Profile:    profile.Release,
			Policy:     policy,
		},
		Files: map[string][]byte{},
	}
	var redactions []Redaction
	ctFiles, ctRedactions, err := renderedFiles("clustertemplate", objs)
	if err != nil {
		return nil, err
	}
	for path, data := range ctFiles {
		pkg.Files[path] = data
	}
	redactions = append(redactions, ctRedactions...)
	policyFiles, err := objectFiles("policies", policies)
	if err != nil {
		return nil, err
	}
	for path, data := range policyFiles {
		pkg.Files[path] = data
	}
	prYAML, err := yamlx.Marshal(pr.Object)
	if err != nil {
		return nil, err
	}
	pkg.Files["provisioningrequest.yaml"] = append(prYAML, '\n')

	pkg.Files["clustertemplate/kustomization.yaml"] = kustomizationDir(ctFiles, "clustertemplate")
	pkg.Files["policies/kustomization.yaml"] = kustomizationDir(policyFiles, "policies")
	rootResources := []string{"clustertemplate", "policies", "provisioningrequest.yaml"}
	if opts.ArgoCD {
		app := argoApplication(values, opts)
		appYAML, err := yamlx.Marshal(app.Object)
		if err != nil {
			return nil, err
		}
		pkg.Files["argocd-app.yaml"] = append(appYAML, '\n')
		pkg.Manifest.Notes = append(pkg.Manifest.Notes,
			"argocd-app.yaml is not part of kustomization.yaml; apply it to the Argo CD namespace after the package is in git")
	}
	pkg.Files["kustomization.yaml"] = kustomization(rootResources)
	if policy.Repository != "" && policy.Revision == "" {
		pkg.Manifest.Notes = append(pkg.Manifest.Notes,
			"policy version could not be resolved to an immutable revision; set --policy-revision")
	}
	pkg.Manifest.Redactions = redactions
	return pkg, pkg.finishGitOps()
}

// finishGitOps hashes the files in stable order and records the manifest.
func (p *GitOpsPackage) finishGitOps() error {
	p.Manifest.Files = fileEntries(p.Files, func(_ string, data []byte) (string, string) {
		kind, name := kindName(data)
		return kind, name
	})
	manifest, err := json.MarshalIndent(p.Manifest, "", "  ")
	if err != nil {
		return err
	}
	p.Files[gitopsManifestName] = append(manifest, '\n')
	return nil
}

// provisioningRequest builds the request from an existing pr-values file or a
// deterministic minimal one. A random UUID would make repeated renders differ,
// so the generated name is a UUIDv5 of the package identity.
func gitOpsProvisionRequest(opts GitOpsOptions, values *render.Values, profile version.Profile, clusterName string) (*unstructured.Unstructured, error) {
	var pv *ProvisionValues
	if opts.ProvisionValues != "" {
		loaded, err := LoadProvisionValues(opts.ProvisionValues)
		if err != nil {
			return nil, err
		}
		pv = loaded
	} else {
		pv = &ProvisionValues{
			Name:            clusterName,
			TemplateName:    values.Name,
			TemplateVersion: values.Version,
			TemplateParameters: map[string]any{
				"nodeClusterName":          clusterName,
				"oCloudSiteId":             opts.Site,
				"policyTemplateParameters": map[string]any{"install-plan-approval": "Automatic"},
				"clusterInstanceParameters": map[string]any{
					"clusterName": clusterName,
				},
			},
		}
		addNodeParameters(pv.TemplateParameters["clusterInstanceParameters"].(map[string]any), values, profile)
	}
	id := opts.UUID
	if id == "" {
		id = pv.UUID
	}
	if id == "" {
		id = uuid.NewSHA1(uuid.NameSpaceURL, []byte("ocloud:"+values.Namespace+"/"+pv.Name)).String()
	}
	if _, err := uuid.Parse(id); err != nil {
		return nil, fmt.Errorf("uuid %q is not a UUID", id)
	}
	return ProvisionObject(id, pv), nil
}

// addNodeParameters gives the request enough nodes to satisfy the rendered
// schema. Hosts are placeholders; the ProvisioningRequest is edited or the
// pr-values file supplies real ones.
func addNodeParameters(params map[string]any, values *render.Values, p version.Profile) {
	host := func(role string, i int) map[string]any {
		return map[string]any{"hostName": fmt.Sprintf("%s-%s-%d.%s", values.Name, role, i+1, values.BaseDomain)}
	}
	masters, workers := 1, 0
	if values.Topology != string(render.SNO) {
		masters = 3
	}
	if values.Topology == string(render.Std) {
		workers = values.Workers
	}
	if p.Nodes == version.NodesInGroups {
		groups := []any{map[string]any{"name": "master", "nodes": nodeList(masters, host, "master")}}
		if workers > 0 {
			groups = append(groups, map[string]any{"name": "worker", "nodes": nodeList(workers, host, "worker")})
		}
		params["nodeGroups"] = groups
	} else {
		nodes := nodeList(masters, host, "master")
		nodes = append(nodes, nodeList(workers, host, "worker")...)
		params["nodes"] = nodes
	}
	if masters > 1 {
		params["apiVIPs"] = []any{}
		params["ingressVIPs"] = []any{}
	}
}

func nodeList(count int, host func(string, int) map[string]any, role string) []any {
	out := make([]any, 0, count)
	for i := range count {
		out = append(out, host(role, i))
	}
	return out
}

// policyObjects renders the ACM policy set that labels the provisioned
// ManagedCluster, plus the Placement that selects it.
func policyObjects(values *render.Values, p version.Profile, clusterName string, source SourceRef) []*unstructured.Unstructured {
	ns := p.PolicyNamespacePrefix + values.Namespace
	name := values.Name + "-" + values.Version
	labels := map[string]any{
		"app.kubernetes.io/managed-by":   "ocloud",
		"ocloud.openshift.io/policy-set": values.Name,
	}
	annotations := map[string]any{
		"policy.open-cluster-management.io/categories": "CM Configuration Management",
		"policy.open-cluster-management.io/controls":   "CM-2 Baseline Configuration",
		"policy.open-cluster-management.io/standards":  "NIST SP 800-53",
		"ocloud.openshift.io/policy-version":           source.Version,
	}
	if source.Revision != "" {
		annotations["ocloud.openshift.io/policy-revision"] = source.Revision
	}
	managedCluster := map[string]any{
		"apiVersion": "cluster.open-cluster-management.io/v1",
		"kind":       "ManagedCluster",
		"metadata": map[string]any{
			"name":   clusterName,
			"labels": map[string]any{p.ClusterVersionLabel: values.ClusterVersion},
		},
	}
	configurationPolicy := map[string]any{
		"apiVersion": "policy.open-cluster-management.io/v1",
		"kind":       "ConfigurationPolicy",
		"metadata":   map[string]any{"name": name + "-managed-cluster"},
		"spec": map[string]any{
			"remediationAction": "enforce",
			"severity":          "low",
			"object-templates": []any{
				map[string]any{
					"complianceType":   "musthave",
					"objectDefinition": managedCluster,
				},
			},
		},
	}
	policy := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "policy.open-cluster-management.io/v1",
		"kind":       "Policy",
		"metadata": map[string]any{
			"name": name, "namespace": ns, "labels": labels, "annotations": annotations,
		},
		"spec": map[string]any{
			"disabled":          false,
			"remediationAction": "enforce",
			"policy-templates": []any{
				map[string]any{"objectDefinition": configurationPolicy},
			},
		},
	}}
	placement := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cluster.open-cluster-management.io/v1beta1",
		"kind":       "Placement",
		"metadata":   map[string]any{"name": name, "namespace": ns, "labels": labels},
		"spec": map[string]any{
			"predicates": []any{map[string]any{
				"requiredClusterSelector": map[string]any{
					"labelSelector": map[string]any{
						"matchLabels": map[string]any{p.ClusterVersionLabel: values.ClusterVersion},
					},
				},
			}},
		},
	}}
	binding := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "policy.open-cluster-management.io/v1",
		"kind":       "PlacementBinding",
		"metadata":   map[string]any{"name": name, "namespace": ns, "labels": labels},
		"placementRef": map[string]any{
			"name": name, "apiGroup": "cluster.open-cluster-management.io", "kind": "Placement",
		},
		"subjects": []any{map[string]any{
			"name": name, "apiGroup": "policy.open-cluster-management.io", "kind": "Policy",
		}},
	}}
	return []*unstructured.Unstructured{policy, placement, binding}
}

func argoApplication(values *render.Values, opts GitOpsOptions) *unstructured.Unstructured {
	repo := opts.ArgoRepoURL
	if repo == "" {
		repo = "https://example.com/ocloud-gitops.git"
	}
	revision := opts.ArgoRevision
	if revision == "" {
		revision = "HEAD"
	}
	path := opts.ArgoPath
	if path == "" {
		path = "."
	}
	name := values.Name + "-" + values.Version
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Application",
		"metadata": map[string]any{
			"name": name, "namespace": DefaultArgoNamespace,
			"labels": map[string]any{"app.kubernetes.io/managed-by": "ocloud"},
		},
		"spec": map[string]any{
			"project": "default",
			"source": map[string]any{
				"repoURL": repo, "targetRevision": revision, "path": path,
			},
			"destination": map[string]any{
				"server": "https://kubernetes.default.svc", "namespace": values.Namespace,
			},
			"syncPolicy": map[string]any{
				"automated": map[string]any{"prune": true, "selfHeal": true},
			},
		},
	}}
}

func findRendered(objs []*unstructured.Unstructured, kind string) *unstructured.Unstructured {
	for _, o := range objs {
		if o.GetKind() == kind {
			return o
		}
	}
	return nil
}

// renderedFiles writes one file per object, with Secret payloads removed.
func renderedFiles(dir string, objs []*unstructured.Unstructured) (map[string][]byte, []Redaction, error) {
	files := map[string][]byte{}
	var redactions []Redaction
	for _, o := range objs {
		out := o
		if o.GetKind() == "Secret" {
			out = redactSecret(o)
			redactions = append(redactions, Redaction{
				Path:   filepath.ToSlash(filepath.Join(dir, fileName(o))),
				Reason: "Secret " + o.GetNamespace() + "/" + o.GetName() + " data omitted; supply it outside the package",
			})
		}
		data, err := yamlx.Marshal(out.Object)
		if err != nil {
			return nil, nil, err
		}
		files[filepath.ToSlash(filepath.Join(dir, fileName(o)))] = append(data, '\n')
	}
	return files, redactions, nil
}

func objectFiles(dir string, objs []*unstructured.Unstructured) (map[string][]byte, error) {
	files := map[string][]byte{}
	for _, o := range objs {
		data, err := yamlx.Marshal(o.Object)
		if err != nil {
			return nil, err
		}
		files[filepath.ToSlash(filepath.Join(dir, fileName(o)))] = append(data, '\n')
	}
	return files, nil
}

func redactSecret(o *unstructured.Unstructured) *unstructured.Unstructured {
	c := o.DeepCopy()
	annotations := c.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[redactedMarker] = "true"
	c.SetAnnotations(annotations)
	for _, field := range []string{"data", "stringData"} {
		values, _, _ := unstructured.NestedStringMap(c.Object, field)
		for key := range values {
			values[key] = ""
		}
		if len(values) > 0 {
			_ = unstructured.SetNestedStringMap(c.Object, values, field)
		}
	}
	return c
}

func fileName(o *unstructured.Unstructured) string {
	return safeName(strings.ToLower(o.GetKind()) + "-" + o.GetName())
}

func safeName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-.") + ".yaml"
}

func kustomizationDir(files map[string][]byte, dir string) []byte {
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, strings.TrimPrefix(path, dir+"/"))
	}
	return kustomization(paths)
}

func kustomization(paths []string) []byte {
	paths = append([]string(nil), paths...)
	sort.Strings(paths)
	var b strings.Builder
	b.WriteString("apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n")
	for _, path := range paths {
		b.WriteString("- " + path + "\n")
	}
	return []byte(b.String())
}

func fileEntries(files map[string][]byte, identify func(string, []byte) (string, string)) []BundleFile {
	paths := make([]string, 0, len(files))
	for path := range files {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	entries := make([]BundleFile, 0, len(paths))
	for _, path := range paths {
		kind, name := identify(path, files[path])
		entries = append(entries, BundleFile{Path: path, SHA256: sha256Hex(files[path]), Kind: kind, Name: name})
	}
	return entries
}

func kindName(data []byte) (string, string) {
	var obj map[string]any
	if err := yamlx.Unmarshal(data, &obj); err != nil {
		return "", ""
	}
	kind, _ := obj["kind"].(string)
	name := ""
	if metadata, ok := obj["metadata"].(map[string]any); ok {
		name, _ = metadata["name"].(string)
	}
	return kind, name
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// resolveRevision resolves a branch or tag to a commit with git ls-remote.
// Failure is not fatal: the version is still recorded, and the caller notes
// that no immutable revision was available.
func resolveRevision(repo, ref string) string {
	if len(ref) == 40 {
		if _, err := hex.DecodeString(ref); err == nil {
			return ref
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "ls-remote", repo, ref).Output()
	if err != nil {
		return ""
	}
	for line := range strings.Lines(string(out)) {
		fields := strings.Fields(line)
		if len(fields) == 2 && (fields[1] == ref || strings.HasSuffix(fields[1], "/"+ref)) {
			return fields[0]
		}
	}
	return ""
}

// WriteGitOps writes a package under root. A non-empty root is refused unless
// force is set, and every path must stay inside root.
func WriteGitOps(root string, pkg *GitOpsPackage, force bool) error {
	if err := checkOutputDir(root, force); err != nil {
		return err
	}
	paths := make([]string, 0, len(pkg.Files))
	for path := range pkg.Files {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		full, err := safeJoin(root, path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			return err
		}
		if err := fileutil.WritePrivate(full, pkg.Files[path]); err != nil {
			return err
		}
	}
	return nil
}

func checkOutputDir(root string, force bool) error {
	entries, err := os.ReadDir(root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(entries) > 0 && !force {
		return fmt.Errorf("%s is not empty; pass --force to overwrite it", root)
	}
	return nil
}

func safeJoin(root, name string) (string, error) {
	if !filepath.IsLocal(name) {
		return "", fmt.Errorf("unsafe path %q", name)
	}
	full := filepath.Join(root, filepath.FromSlash(name))
	rel, err := filepath.Rel(root, full)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("path %q escapes %s", name, root)
	}
	return full, nil
}
