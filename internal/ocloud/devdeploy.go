package ocloud

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	yamlutil "k8s.io/apimachinery/pkg/util/yaml"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

// DevDeployLabel marks the supplemental RBAC dev-deploy creates, so a
// rollback can remove exactly what it added.
const (
	DevDeployLabel        = "ocloud-dev-deploy"
	devDeployFieldManager = "ocloud-dev-deploy"
	// DevDeployImageAnnotation marks a CSV dev-deploy wrote, with the image it
	// runs, so a second dev-deploy keeps the backup of the release instead of
	// overwriting it with the dev CSV.
	DevDeployImageAnnotation = "ocloud-dev-deploy/image"
	// DevDeployCommitAnnotation, DevDeployBranchAnnotation and
	// DevDeployDeployedAnnotation record which build is running, so a later
	// --status can say more than "some dev image".
	DevDeployCommitAnnotation   = "ocloud-dev-deploy/commit"
	DevDeployBranchAnnotation   = "ocloud-dev-deploy/branch"
	DevDeployDeployedAnnotation = "ocloud-dev-deploy/deployed-at"
	// DevDeployDigestAnnotation is the digest the running pods resolved the
	// image tag to, recorded after a successful rollout.
	DevDeployDigestAnnotation = "ocloud-dev-deploy/image-digest"
	// olmCopiedFromLabel marks the copies OLM makes of a CSV in other namespaces.
	olmCopiedFromLabel = "olm.copiedFrom"
	// devBackupCSVFile is the file a backup keeps the installed CSV in.
	devBackupCSVFile = "csv.json"
	rbacAPIVersion   = "rbac.authorization.k8s.io/v1"
)

// DevBuildInfo is the branch build a dev deploy runs: the image and, when
// known, the commit and branch it was built from.
type DevBuildInfo struct {
	Image  string
	Commit string
	Branch string
}

// DevDeployOptions configures DevDeploy.
type DevDeployOptions struct {
	// Namespace is where the CSV lives; found from the installed CSV when empty.
	Namespace string
	// Image is the operator image the branch build was pushed to.
	Image string
	// BundleDir holds the branch build's bundle manifests.
	BundleDir string
	// BackupDir is where the installed CSV and CRDs are saved for rollback.
	BackupDir string
	// Commit and Branch identify the build, recorded on the CSV.
	Commit string
	Branch string
	// DryRun applies everything server-side with --dry-run and writes nothing.
	DryRun bool
	// Force allows the CSV swap while a Subscription manages it.
	Force bool
	// NoWait skips waiting for the CSV and the deployments.
	NoWait bool
	// Verify, when set, runs after a successful rollout. A failure is treated
	// as a deploy failure, so --rollback-on-fail restores the release.
	Verify func(ctx context.Context) error
	// RollbackOnFail restores the release when a failure happens after the
	// release backup was written.
	RollbackOnFail bool
	Timeout        time.Duration
	Interval       time.Duration
	Log            func(line string)
}

// DevDeployResult is one step of a dev deployment.
type DevDeployResult struct {
	Step   string `json:"step" yaml:"step"`
	Detail string `json:"detail,omitempty" yaml:"detail,omitempty"`
}

// DevBundle is a branch build's bundle: its CSV, CRDs and other manifests.
type DevBundle struct {
	CSV    *unstructured.Unstructured
	CRDs   []*unstructured.Unstructured
	Others []*unstructured.Unstructured
}

// LoadDevBundle reads every YAML and JSON manifest in dir and splits it into
// the CSV, the CRDs and the rest. Exactly one CSV is required.
func LoadDevBundle(dir string) (*DevBundle, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("reading the bundle: %w", err)
	}
	bundle := &DevBundle{}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		switch strings.ToLower(filepath.Ext(entry.Name())) {
		case ".yaml", ".yml", ".json":
		default:
			continue
		}
		objects, err := readManifests(filepath.Join(dir, entry.Name()))
		if err != nil {
			return nil, err
		}
		for _, obj := range objects {
			switch obj.GetKind() {
			case "ClusterServiceVersion":
				if bundle.CSV != nil {
					return nil, fmt.Errorf("the bundle has more than one ClusterServiceVersion: %s and %s",
						bundle.CSV.GetName(), obj.GetName())
				}
				bundle.CSV = obj
			case "CustomResourceDefinition":
				bundle.CRDs = append(bundle.CRDs, obj)
			default:
				bundle.Others = append(bundle.Others, obj)
			}
		}
	}
	if bundle.CSV == nil {
		return nil, fmt.Errorf("the bundle in %s has no ClusterServiceVersion", dir)
	}
	return bundle, nil
}

// readManifests splits a YAML or JSON file into objects.
func readManifests(path string) ([]*unstructured.Unstructured, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	var objects []*unstructured.Unstructured
	decoder := yamlutil.NewYAMLOrJSONDecoder(f, 4096)
	for {
		var raw map[string]any
		err := decoder.Decode(&raw)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("decoding %s: %w", path, err)
		}
		if len(raw) == 0 || raw["kind"] == nil {
			continue
		}
		objects = append(objects, &unstructured.Unstructured{Object: raw})
	}
	return objects, nil
}

// DevDeploy swaps the installed CSV for a patched one that runs the branch
// image, without deleting the O-Cloud Manager CRDs.
func DevDeploy(ctx context.Context, c *kube.Clients, opts DevDeployOptions) ([]DevDeployResult, error) {
	opts.applyDefaults()
	if opts.Image == "" {
		return nil, errors.New("--image is required")
	}
	if opts.BundleDir == "" {
		return nil, errors.New("--bundle is required")
	}
	bundle, err := LoadDevBundle(opts.BundleDir)
	if err != nil {
		return nil, err
	}
	installed, namespace, err := findInstalledCSV(ctx, c, opts.Namespace, bundle.CSV)
	if err != nil {
		return nil, err
	}
	if err := checkNoSubscriptionReplaces(ctx, c, namespace, installed.GetName(), opts.Force); err != nil {
		return nil, err
	}

	var results []DevDeployResult
	// Refuse before writing anything when a CRD version would be lost.
	updatedCRDs, err := checkCRDVersions(ctx, c, bundle.CRDs)
	if err != nil {
		return results, err
	}
	patched, err := PatchDevCSV(installed, bundle.CSV, DevBuildInfo{
		Image: opts.Image, Commit: opts.Commit, Branch: opts.Branch,
	})
	if err != nil {
		return results, err
	}

	others := inNamespace(bundle.Others, namespace)
	if opts.DryRun {
		for _, manifest := range slices.Concat(updatedCRDs, []*unstructured.Unstructured{patched}, others) {
			if err := serverSideApply(ctx, c, manifest, true); err != nil {
				return results, err
			}
			results = append(results, DevDeployResult{Step: "would apply ", Detail: describe(manifest)})
		}
		results = append(results, DevDeployResult{Step: "dry run", Detail: "no writes, no waits"})
		return results, nil
	}

	if _, redeploy := installed.GetAnnotations()[DevDeployImageAnnotation]; redeploy {
		// The installed CSV is already a dev deploy: the backup a rollback needs
		// is the one the first dev-deploy wrote, so keep it.
		dir := filepath.Join(opts.BackupDir, namespace)
		if _, err := os.Stat(filepath.Join(dir, devBackupCSVFile)); err != nil {
			return results, fmt.Errorf("%s is already a dev deploy and %s holds no backup of the release; "+
				"point --backup-dir at the first dev-deploy's backup", installed.GetName(), dir)
		}
		results = append(results, DevDeployResult{Step: "backup", Detail: "kept " + dir})
	} else {
		dir, err := WriteDevBackup(opts.BackupDir, namespace, installed, updatedCRDs)
		results = append(results, DevDeployResult{Step: "backup", Detail: dir})
		if err != nil {
			return results, err
		}
	}

	// Everything from here writes to the hub. A failure after the release
	// backup exists can be undone with --rollback-on-fail.
	applyErr := func() error {
		// CRDs first: the new controllers need their new fields to exist.
		for _, manifest := range updatedCRDs {
			if err := serverSideApply(ctx, c, manifest, false); err != nil {
				return err
			}
			results = append(results, DevDeployResult{Step: "crd", Detail: describe(manifest)})
		}

		// The permissions the new CSV adds, so OLM's requirement check passes
		// without an InstallPlan.
		for _, obj := range SupplementalRBAC(patched, installed, namespace) {
			if err := serverSideApply(ctx, c, obj, false); err != nil {
				return err
			}
			results = append(results, DevDeployResult{Step: "rbac", Detail: describe(obj)})
		}

		if err := serverSideApply(ctx, c, patched, false); err != nil {
			return err
		}
		results = append(results, DevDeployResult{Step: "csv", Detail: describe(patched)})

		for _, obj := range others {
			if err := serverSideApply(ctx, c, obj, false); err != nil {
				return err
			}
			results = append(results, DevDeployResult{Step: "manifest", Detail: describe(obj)})
		}

		// A pre-GA branch that edits its baseline migrations keeps the existing
		// database schema; say so rather than let it be a mystery.
		results = append(results, DevDeployResult{Step: "database",
			Detail: "an existing database keeps its schema; a branch that edits baseline migrations needs a fresh one"})

		if opts.NoWait {
			return nil
		}
		if err := waitForCSV(ctx, c, namespace, patched.GetName(), opts); err != nil {
			return err
		}
		results = append(results, DevDeployResult{Step: "csv", Detail: patched.GetName() + " Succeeded"})
		rolled, err := waitForDevDeployments(ctx, c, namespace, patched, opts)
		results = append(results, rolled...)
		if err != nil {
			return err
		}
		recordDevImageDigest(ctx, c, namespace, patched, opts)
		if opts.Verify == nil {
			return nil
		}
		if err := opts.Verify(ctx); err != nil {
			return fmt.Errorf("verification failed: %w", err)
		}
		results = append(results, DevDeployResult{Step: "verify", Detail: "passed"})
		return nil
	}()
	if applyErr == nil {
		return results, nil
	}

	if !opts.RollbackOnFail {
		return results, applyErr
	}
	restored, rollbackErr := DevRollback(ctx, c, opts.BackupDir, namespace, false)
	results = append(results, restored...)
	if rollbackErr != nil {
		return results, fmt.Errorf("%w; rollback also failed: %w", applyErr, rollbackErr)
	}
	results = append(results, DevDeployResult{Step: "rollback", Detail: "restored the release"})
	return results, applyErr
}

// recordDevImageDigest writes the digest the running pods resolved the image
// tag to, so --status can tell a stale tag from a fresh rollout. It is best
// effort: a failure is logged, not returned.
func recordDevImageDigest(ctx context.Context, c *kube.Clients, namespace string, csv *unstructured.Unstructured, opts DevDeployOptions) {
	digest := runningImageDigest(ctx, c, namespace, csv)
	if digest == "" {
		opts.logf("could not read the running image digest; --status will show no digest")
		return
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{
		DevDeployDigestAnnotation:   digest,
		DevDeployDeployedAnnotation: time.Now().UTC().Format(time.RFC3339),
	}}})
	if err != nil {
		opts.logf("encoding the digest annotation: %v", err)
		return
	}
	if _, err := c.Dyn.Resource(kube.GVRCSV).Namespace(namespace).Patch(ctx, csv.GetName(),
		types.MergePatchType, patch, metav1.PatchOptions{FieldManager: devDeployFieldManager}); err != nil {
		opts.logf("recording the image digest: %v", err)
	}
}

// runningImageDigest reads imageID from a pod that runs one of the CSV's
// deployments, and keeps the sha256: part.
func runningImageDigest(ctx context.Context, c *kube.Clients, namespace string, csv *unstructured.Unstructured) string {
	names := map[string]bool{}
	deployments, _, _ := unstructured.NestedSlice(csv.Object, "spec", "install", "spec", "deployments")
	for _, entry := range deployments {
		if deployment, ok := entry.(map[string]any); ok {
			if name, _ := deployment["name"].(string); name != "" {
				names[name] = true
			}
		}
	}
	pods, err := c.Kube.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return ""
	}
	for i := range pods.Items {
		pod := &pods.Items[i]
		if !names[pod.Labels["app"]] && !hasNamePrefix(pod.GetName(), names) {
			continue
		}
		for _, status := range pod.Status.ContainerStatuses {
			if digest := imageDigest(status.ImageID); digest != "" {
				return digest
			}
		}
	}
	return ""
}

// hasNamePrefix reports whether name starts with any of the given prefixes.
func hasNamePrefix(name string, prefixes map[string]bool) bool {
	for prefix := range prefixes {
		if strings.HasPrefix(name, prefix+"-") {
			return true
		}
	}
	return false
}

// imageDigest keeps the sha256: part of an imageID such as
// docker-pullable://quay.io/me/oran-o2ims@sha256:abc.
func imageDigest(imageID string) string {
	if _, after, ok := strings.Cut(imageID, "sha256:"); ok && after != "" {
		return "sha256:" + after
	}
	return ""
}

// applyDefaults fills the wait and backup settings.
func (o *DevDeployOptions) applyDefaults() {
	if o.Timeout == 0 {
		o.Timeout = 10 * time.Minute
	}
	if o.Interval == 0 {
		o.Interval = 5 * time.Second
	}
	if o.Log == nil {
		o.Log = func(string) {}
	}
	if o.BackupDir == "" {
		o.BackupDir = DefaultDevBackupDir()
	}
}

// logf writes a progress line when a logger is set.
func (o DevDeployOptions) logf(format string, args ...any) {
	if o.Log != nil {
		o.Log(fmt.Sprintf(format, args...))
	}
}

// DefaultDevBackupDir is where dev-deploy keeps the objects a rollback needs.
func DefaultDevBackupDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".ocloud/dev-deploy-backup"
	}
	return filepath.Join(home, ".config", "ocloud", "dev-deploy-backup")
}

// originalCSVs lists the CSVs in namespace, or in every namespace when it is
// empty, skipping the copies OLM makes of an all-namespaces operator's CSV.
func originalCSVs(ctx context.Context, c *kube.Clients, namespace string) ([]*unstructured.Unstructured, error) {
	client := c.Dyn.Resource(kube.GVRCSV)
	var list *unstructured.UnstructuredList
	var err error
	if namespace != "" {
		list, err = client.Namespace(namespace).List(ctx, metav1.ListOptions{})
	} else {
		list, err = client.List(ctx, metav1.ListOptions{})
	}
	if err != nil {
		return nil, fmt.Errorf("listing ClusterServiceVersions: %w", err)
	}
	var originals []*unstructured.Unstructured
	for i := range list.Items {
		if _, copied := list.Items[i].GetLabels()[olmCopiedFromLabel]; !copied {
			originals = append(originals, &list.Items[i])
		}
	}
	return originals, nil
}

// findInstalledCSV finds the CSV the bundle replaces: by package name first,
// then by owning one of the bundle's CRDs. A product build installs the same
// operator under another package name (o-cloud-manager.v5.0.0 for an
// oran-o2ims.v5.1.0 bundle), so the name alone does not find it.
func findInstalledCSV(ctx context.Context, c *kube.Clients, namespace string, bundle *unstructured.Unstructured) (*unstructured.Unstructured, string, error) {
	base := csvBaseName(bundle.GetName())
	originals, err := originalCSVs(ctx, c, namespace)
	if err != nil {
		return nil, "", err
	}
	for _, csv := range originals {
		if csvBaseName(csv.GetName()) == base {
			return csv, csv.GetNamespace(), nil
		}
	}
	bundleCRDs := ownedCRDs(bundle)
	for _, csv := range originals {
		for name := range ownedCRDs(csv) {
			if bundleCRDs[name] {
				return csv, csv.GetNamespace(), nil
			}
		}
	}
	return nil, "", fmt.Errorf("no installed ClusterServiceVersion for %s; is O-Cloud Manager installed?", base)
}

// ownedCRDs is the set of CRD names a CSV declares it owns.
func ownedCRDs(csv *unstructured.Unstructured) map[string]bool {
	owned, _, _ := unstructured.NestedSlice(csv.Object, "spec", "customresourcedefinitions", "owned")
	names := make(map[string]bool, len(owned))
	for _, item := range owned {
		if crd, ok := item.(map[string]any); ok {
			if name, ok := crd["name"].(string); ok && name != "" {
				names[name] = true
			}
		}
	}
	return names
}

// csvBaseName is the package part of a CSV name such as oran-o2ims.v5.0.0.
func csvBaseName(name string) string {
	if i := strings.LastIndex(name, ".v"); i > 0 {
		return name[:i]
	}
	return name
}

// checkNoSubscriptionReplaces refuses when a Subscription that manages the
// installed CSV would revert the edit on its next reconcile. It matches the
// Subscription by the CSV it installed, or by package name when the status is
// not filled in yet.
func checkNoSubscriptionReplaces(ctx context.Context, c *kube.Clients, namespace, installedName string, force bool) error {
	if force {
		return nil
	}
	base := csvBaseName(installedName)
	list, err := c.Dyn.Resource(kube.GVRSubscription).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		// No subscriptions is the common dev case; a broken list is not fatal.
		return nil
	}
	for i := range list.Items {
		sub := list.Items[i].Object
		pkg, _, _ := unstructured.NestedString(sub, "spec", "name")
		installedCSV, _, _ := unstructured.NestedString(sub, "status", "installedCSV")
		currentCSV, _, _ := unstructured.NestedString(sub, "status", "currentCSV")
		if pkg != base && installedCSV != installedName && currentCSV != installedName {
			continue
		}
		return fmt.Errorf("subscription %s manages %s and would revert the CSV edit; delete it, or pass --force",
			list.Items[i].GetName(), installedName)
	}
	return nil
}

// checkCRDVersions returns the CRDs to apply after refusing any that would
// stop serving a version the installed CRD serves.
func checkCRDVersions(ctx context.Context, c *kube.Clients, crds []*unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
	var out []*unstructured.Unstructured
	for _, crd := range crds {
		installed, err := c.Dyn.Resource(kube.GVRCRD).Get(ctx, crd.GetName(), metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			out = append(out, crd)
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading CRD %s: %w", crd.GetName(), err)
		}
		if err := CRDVersionDrift(installed, crd); err != nil {
			return nil, err
		}
		out = append(out, crd)
	}
	return out, nil
}

// CRDVersionDrift reports whether next would remove a served version, stop
// serving one, or move storage without keeping the installed one.
func CRDVersionDrift(installed, next *unstructured.Unstructured) error {
	old := crdVersions(installed)
	updated := crdVersions(next)
	for name, oldVersion := range old {
		newVersion, ok := updated[name]
		if oldVersion.served && (!ok || !newVersion.served) {
			return fmt.Errorf("the bundle's CRD %s would stop serving %s; refusing", next.GetName(), name)
		}
		if oldVersion.storage && (!ok || !newVersion.storage) {
			return fmt.Errorf("the bundle's CRD %s would move storage away from %s; refusing", next.GetName(), name)
		}
	}
	return nil
}

// crdVersion is one CRD version's served and storage flags.
type crdVersion struct {
	served  bool
	storage bool
}

// crdVersions reads spec.versions into a map.
func crdVersions(crd *unstructured.Unstructured) map[string]crdVersion {
	out := map[string]crdVersion{}
	versions, _, _ := unstructured.NestedSlice(crd.Object, "spec", "versions")
	for _, entry := range versions {
		version, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		name, _ := version["name"].(string)
		served, _ := version["served"].(bool)
		storage, _ := version["storage"].(bool)
		out[name] = crdVersion{served: served, storage: storage}
	}
	return out
}

// PatchDevCSV builds the CSV to install: the installed CSV's identity and
// labels with the branch build's install, webhooks and related images, and
// the operator pointed at build.Image.
func PatchDevCSV(installed, bundle *unstructured.Unstructured, build DevBuildInfo) (*unstructured.Unstructured, error) {
	image := build.Image
	patched := &unstructured.Unstructured{Object: runtime.DeepCopyJSON(installed.Object)}
	patched.SetName(installed.GetName())
	patched.SetNamespace(installed.GetNamespace())
	annotations := patched.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[DevDeployImageAnnotation] = image
	if build.Commit != "" {
		annotations[DevDeployCommitAnnotation] = build.Commit
	}
	if build.Branch != "" {
		annotations[DevDeployBranchAnnotation] = build.Branch
	}
	patched.SetAnnotations(annotations)

	bundleSpec, _, _ := unstructured.NestedMap(bundle.Object, "spec")
	if bundleSpec == nil {
		return nil, fmt.Errorf("the bundle's CSV %s has no spec", bundle.GetName())
	}
	if version, ok := bundleSpec["version"]; ok {
		_ = unstructured.SetNestedField(patched.Object, version, "spec", "version")
	}
	// A replaced CSV has no upgrade chain to follow.
	for _, field := range []string{"replaces", "skipRange"} {
		unstructured.RemoveNestedField(patched.Object, "spec", field)
	}
	for _, field := range []string{"install", "webhookdefinitions", "relatedImages"} {
		value, ok := bundleSpec[field]
		if !ok {
			continue
		}
		if err := unstructured.SetNestedField(patched.Object, runtime.DeepCopyJSONValue(value), "spec", field); err != nil {
			return nil, fmt.Errorf("copying spec.%s: %w", field, err)
		}
	}

	installedDeployments, _, _ := unstructured.NestedSlice(installed.Object, "spec", "install", "spec", "deployments")
	if err := patchOperatorDeployments(patched, installedDeployments, image); err != nil {
		return nil, err
	}
	return patched, nil
}

// patchOperatorDeployments points the operator containers at image and keeps
// the installed database image. The deployment selector is immutable, so a
// change is refused.
func patchOperatorDeployments(csv *unstructured.Unstructured, installed []any, image string) error {
	deployments, found, err := unstructured.NestedSlice(csv.Object, "spec", "install", "spec", "deployments")
	if err != nil || !found {
		return fmt.Errorf("the bundle's CSV has no spec.install.spec.deployments")
	}
	oldByName := map[string]map[string]any{}
	for _, entry := range installed {
		deployment, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		name, _ := deployment["name"].(string)
		oldByName[name] = deployment
	}
	patched := false
	for i, entry := range deployments {
		deployment, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		name, _ := deployment["name"].(string)
		if old, ok := oldByName[name]; ok {
			oldSelector, _, _ := unstructured.NestedMap(old, "spec", "selector")
			newSelector, _, _ := unstructured.NestedMap(deployment, "spec", "selector")
			if !reflect.DeepEqual(oldSelector, newSelector) {
				return fmt.Errorf("deployment %s changes its selector, which is immutable; refusing", name)
			}
		}
		if err := patchContainers(deployment, oldByName[name], image); err != nil {
			return err
		}
		deployments[i] = deployment
		patched = true
	}
	if !patched {
		return fmt.Errorf("the bundle's CSV has no operator deployment to point at %s", image)
	}
	return unstructured.SetNestedSlice(csv.Object, deployments, "spec", "install", "spec", "deployments")
}

// patchContainers sets the operator container's image and IMAGE env, and
// carries the installed POSTGRES_IMAGE across.
func patchContainers(deployment, installed map[string]any, image string) error {
	containers, found, err := unstructured.NestedSlice(deployment, "spec", "template", "spec", "containers")
	if err != nil || !found {
		return fmt.Errorf("deployment %v has no containers", deployment["name"])
	}
	var installedContainers []any
	if installed != nil {
		installedContainers, _, _ = unstructured.NestedSlice(installed, "spec", "template", "spec", "containers")
	}
	patched := false
	for i, entry := range containers {
		container, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		name, _ := container["name"].(string)
		if !isOperatorContainer(container, name) {
			continue
		}
		container["image"] = image
		container["env"] = patchEnv(container["env"], image, installedEnv(installedContainers, name, "POSTGRES_IMAGE"))
		containers[i] = container
		patched = true
	}
	if !patched {
		return fmt.Errorf("deployment %v has no controller-manager container to point at %s", deployment["name"], image)
	}
	return unstructured.SetNestedSlice(deployment, containers, "spec", "template", "spec", "containers")
}

// isOperatorContainer reports whether the container runs the operator itself,
// rather than a sidecar such as kube-rbac-proxy.
func isOperatorContainer(container map[string]any, name string) bool {
	if name == "manager" || name == "controller-manager" {
		return true
	}
	env, _, _ := unstructured.NestedSlice(container, "env")
	for _, entry := range env {
		if variable, ok := entry.(map[string]any); ok && variable["name"] == "IMAGE" {
			return true
		}
	}
	return false
}

// installedEnv finds a named env value in the installed container.
func installedEnv(containers []any, name, variable string) string {
	for _, entry := range containers {
		container, ok := entry.(map[string]any)
		if !ok || container["name"] != name {
			continue
		}
		env, _, _ := unstructured.NestedSlice(container, "env")
		for _, variableEntry := range env {
			if v, ok := variableEntry.(map[string]any); ok && v["name"] == variable {
				value, _ := v["value"].(string)
				return value
			}
		}
	}
	return ""
}

// patchEnv sets IMAGE and, when the installed value is known, POSTGRES_IMAGE.
func patchEnv(existing any, image, postgres string) []any {
	env, _ := existing.([]any)
	set := map[string]string{"IMAGE": image}
	if postgres != "" {
		set["POSTGRES_IMAGE"] = postgres
	}
	var out []any
	for _, entry := range env {
		variable, ok := entry.(map[string]any)
		if !ok {
			out = append(out, entry)
			continue
		}
		name, _ := variable["name"].(string)
		if value, ok := set[name]; ok {
			variable["value"] = value
			delete(set, name)
		}
		out = append(out, variable)
	}
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		out = append(out, map[string]any{"name": name, "value": set[name]})
	}
	return out
}

// SupplementalRBAC builds the Roles and bindings that meet the permission
// requirements the new CSV adds, so OLM's check passes without an InstallPlan.
func SupplementalRBAC(next, installed *unstructured.Unstructured, namespace string) []*unstructured.Unstructured {
	base := csvBaseName(next.GetName())
	label := map[string]any{DevDeployLabel: next.GetName()}

	var objects []*unstructured.Unstructured
	for _, kind := range []struct {
		field, roleKind, bindingKind string
		clusterScoped                bool
	}{
		{field: "clusterPermissions", roleKind: "ClusterRole", bindingKind: "ClusterRoleBinding", clusterScoped: true},
		{field: "permissions", roleKind: "Role", bindingKind: "RoleBinding"},
	} {
		oldEntries, _, _ := unstructured.NestedSlice(installed.Object, "spec", "install", "spec", kind.field)
		newEntries, _, _ := unstructured.NestedSlice(next.Object, "spec", "install", "spec", kind.field)
		for i, entry := range newEntries {
			permission, ok := entry.(map[string]any)
			if !ok || permissionsCovered(permission, oldEntries) {
				continue
			}
			serviceAccount, _ := permission["serviceAccountName"].(string)
			name := fmt.Sprintf("%s-dev-%d", base, i)
			role := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": rbacAPIVersion,
				"kind":       kind.roleKind,
				"metadata": map[string]any{
					"name":   name,
					"labels": label,
				},
				"rules": permission["rules"],
			}}
			binding := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": rbacAPIVersion,
				"kind":       kind.bindingKind,
				"metadata": map[string]any{
					"name":   name,
					"labels": label,
				},
				"roleRef": map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": kind.roleKind, "name": name},
				"subjects": []any{map[string]any{
					"kind": "ServiceAccount", "name": serviceAccount, "namespace": namespace,
				}},
			}}
			if !kind.clusterScoped {
				role.SetNamespace(namespace)
				binding.SetNamespace(namespace)
			}
			objects = append(objects, role, binding)
		}
	}
	return objects
}

// permissionsCovered reports whether the installed CSV already grants these
// rules to the same service account.
func permissionsCovered(permission map[string]any, installed []any) bool {
	for _, entry := range installed {
		granted, ok := entry.(map[string]any)
		if !ok || granted["serviceAccountName"] != permission["serviceAccountName"] {
			continue
		}
		if reflect.DeepEqual(granted["rules"], permission["rules"]) {
			return true
		}
	}
	return false
}

// WriteDevBackup saves the installed CSV and CRDs for a rollback and returns
// the directory they went to.
func WriteDevBackup(dir, namespace string, csv *unstructured.Unstructured, crds []*unstructured.Unstructured) (string, error) {
	target := filepath.Join(dir, namespace)
	if err := os.MkdirAll(target, 0o700); err != nil {
		return "", fmt.Errorf("creating %s: %w", target, err)
	}
	files := map[string]*unstructured.Unstructured{devBackupCSVFile: csv}
	for _, crd := range crds {
		files["crd-"+crd.GetName()+".json"] = crd
	}
	for name, obj := range files {
		body, err := json.MarshalIndent(obj.Object, "", "  ")
		if err != nil {
			return "", fmt.Errorf("encoding %s: %w", obj.GetName(), err)
		}
		if err := os.WriteFile(filepath.Join(target, name), body, 0o600); err != nil {
			return "", fmt.Errorf("writing %s: %w", filepath.Join(target, name), err)
		}
	}
	return target, nil
}

// ReadDevBackup reads the CSV and CRDs WriteDevBackup saved.
func ReadDevBackup(dir, namespace string) (*unstructured.Unstructured, []*unstructured.Unstructured, error) {
	target := filepath.Join(dir, namespace)
	entries, err := os.ReadDir(target)
	if err != nil {
		return nil, nil, fmt.Errorf("reading the backup in %s: %w", target, err)
	}
	var csv *unstructured.Unstructured
	var crds []*unstructured.Unstructured
	for _, entry := range entries {
		body, err := os.ReadFile(filepath.Join(target, entry.Name()))
		if err != nil {
			return nil, nil, err
		}
		var raw map[string]any
		if err := json.Unmarshal(body, &raw); err != nil {
			return nil, nil, fmt.Errorf("decoding %s: %w", entry.Name(), err)
		}
		obj := &unstructured.Unstructured{Object: raw}
		switch {
		case entry.Name() == devBackupCSVFile || obj.GetKind() == "ClusterServiceVersion":
			csv = obj
		case obj.GetKind() == "CustomResourceDefinition":
			crds = append(crds, obj)
		}
	}
	if csv == nil {
		return nil, nil, fmt.Errorf("the backup in %s has no CSV", target)
	}
	return csv, crds, nil
}

// DevRollback restores a saved CSV and CRDs and removes the supplemental RBAC.
func DevRollback(ctx context.Context, c *kube.Clients, backupDir, namespace string, dryRun bool) ([]DevDeployResult, error) {
	if namespace == "" {
		return nil, errors.New("rollback needs the namespace the CSV was backed up from")
	}
	csv, crds, err := ReadDevBackup(backupDir, namespace)
	if err != nil {
		return nil, err
	}
	var results []DevDeployResult
	for _, obj := range append(crds, csv) {
		if err := serverSideApply(ctx, c, obj, dryRun); err != nil {
			return results, err
		}
		results = append(results, DevDeployResult{Step: "restore", Detail: describe(obj)})
	}
	if dryRun {
		return results, nil
	}
	removed, err := deleteDevDeployRBAC(ctx, c, namespace, csv.GetName())
	results = append(results, DevDeployResult{Step: "rbac", Detail: fmt.Sprintf("removed %d supplemental objects", removed)})
	return results, err
}

// deleteDevDeployRBAC removes the Roles and bindings dev-deploy labelled for
// this CSV.
func deleteDevDeployRBAC(ctx context.Context, c *kube.Clients, namespace, csvName string) (int, error) {
	removed := 0
	for _, gvr := range []schema.GroupVersionResource{kube.GVRClusterRole, kube.GVRClusterRoleBinding} {
		list, err := c.Dyn.Resource(gvr).List(ctx, metav1.ListOptions{LabelSelector: DevDeployLabel + "=" + csvName})
		if err != nil {
			return removed, fmt.Errorf("listing %s: %w", gvr.Resource, err)
		}
		for i := range list.Items {
			if err := c.Dyn.Resource(gvr).Delete(ctx, list.Items[i].GetName(), metav1.DeleteOptions{}); err != nil {
				return removed, err
			}
			removed++
		}
	}
	for _, gvr := range []schema.GroupVersionResource{kube.GVRRole, kube.GVRRoleBinding} {
		list, err := c.Dyn.Resource(gvr).Namespace(namespace).List(ctx, metav1.ListOptions{LabelSelector: DevDeployLabel + "=" + csvName})
		if err != nil {
			return removed, fmt.Errorf("listing %s: %w", gvr.Resource, err)
		}
		for i := range list.Items {
			if err := c.Dyn.Resource(gvr).Namespace(namespace).Delete(ctx, list.Items[i].GetName(), metav1.DeleteOptions{}); err != nil {
				return removed, err
			}
			removed++
		}
	}
	return removed, nil
}

// serverSideApply applies obj with the dev-deploy field manager, taking over
// fields another manager applied (a kubectl apply --server-side of the same
// CRD, or an earlier rollback): dev-deploy is meant to replace them, and the
// CRD version check has already refused the unsafe changes.
func serverSideApply(ctx context.Context, c *kube.Clients, obj *unstructured.Unstructured, dryRun bool) error {
	gvr, ok := devGVR(obj)
	if !ok {
		return fmt.Errorf("no resource known for %s %s; refusing to apply it", obj.GetKind(), obj.GetName())
	}
	body, err := json.Marshal(applyBody(obj).Object)
	if err != nil {
		return err
	}
	force := true
	opts := metav1.PatchOptions{FieldManager: devDeployFieldManager, Force: &force}
	if dryRun {
		opts.DryRun = []string{metav1.DryRunAll}
	}
	if _, err := c.Dyn.Resource(gvr).Namespace(obj.GetNamespace()).Patch(ctx, obj.GetName(), types.ApplyPatchType, body, opts); err != nil {
		return fmt.Errorf("applying %s %s: %w", obj.GetKind(), obj.GetName(), err)
	}
	return nil
}

// applyBody is obj without the fields the server owns, which a server-side
// apply rejects (managedFields) or must not send (status, resourceVersion).
// Live objects carry them: the installed CSV dev-deploy patches, and the
// CSV and CRDs a backup saved for rollback.
func applyBody(obj *unstructured.Unstructured) *unstructured.Unstructured {
	body := obj.DeepCopy()
	body.SetManagedFields(nil)
	body.SetResourceVersion("")
	body.SetUID("")
	body.SetGeneration(0)
	unstructured.RemoveNestedField(body.Object, "metadata", "creationTimestamp")
	unstructured.RemoveNestedField(body.Object, "status")
	return body
}

// clusterScopedKinds are the bundle kinds that take no namespace.
var clusterScopedKinds = map[string]bool{
	"ClusterRole":              true,
	"ClusterRoleBinding":       true,
	"Namespace":                true,
	"CustomResourceDefinition": true,
}

// inNamespace places the namespaced manifests that name no namespace in the
// operator's namespace, as OLM does when it installs a bundle. A manifest
// that names one keeps it.
func inNamespace(objs []*unstructured.Unstructured, namespace string) []*unstructured.Unstructured {
	out := make([]*unstructured.Unstructured, 0, len(objs))
	for _, obj := range objs {
		if obj.GetNamespace() == "" && !clusterScopedKinds[obj.GetKind()] {
			obj = obj.DeepCopy()
			obj.SetNamespace(namespace)
		}
		out = append(out, obj)
	}
	return out
}

// devGVR maps the kinds a bundle carries to their resource.
func devGVR(obj *unstructured.Unstructured) (schema.GroupVersionResource, bool) {
	kind := obj.GetKind()
	if kind == "CustomResourceDefinition" {
		return kube.GVRCRD, true
	}
	resources := map[string]schema.GroupVersionResource{
		"ClusterServiceVersion": kube.GVRCSV,
		"ClusterRole":           kube.GVRClusterRole,
		"ClusterRoleBinding":    kube.GVRClusterRoleBinding,
		"Role":                  kube.GVRRole,
		"RoleBinding":           kube.GVRRoleBinding,
		"ServiceAccount":        kube.GVRServiceAccount,
		"Service":               kube.GVRService,
		"ConfigMap":             kube.GVRConfigMap,
		"Secret":                {Version: "v1", Resource: "secrets"},
		"Namespace":             {Version: "v1", Resource: "namespaces"},
		"Deployment":            kube.GVRDeployment,
		"ServiceMonitor":        kube.GVRServiceMonitor,
		"PrometheusRule":        kube.GVRPrometheusRule,
	}
	gvr, ok := resources[kind]
	return gvr, ok
}

// describe names an object for the results table.
func describe(obj *unstructured.Unstructured) string {
	if obj.GetNamespace() == "" {
		return fmt.Sprintf("%s %s", obj.GetKind(), obj.GetName())
	}
	return fmt.Sprintf("%s %s/%s", obj.GetKind(), obj.GetNamespace(), obj.GetName())
}

// waitForCSV polls until the CSV reaches Succeeded or the timeout passes.
func waitForCSV(ctx context.Context, c *kube.Clients, namespace, name string, opts DevDeployOptions) error {
	deadline := time.Now().Add(opts.Timeout)
	lastPhase := ""
	for {
		csv, err := c.Dyn.Resource(kube.GVRCSV).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
		if err == nil {
			phase, _, _ := unstructured.NestedString(csv.Object, "status", "phase")
			if phase != lastPhase {
				opts.logf("CSV %s is %s", name, phase)
				lastPhase = phase
			}
			switch phase {
			case "Succeeded":
				return nil
			case "Failed":
				reason, _, _ := unstructured.NestedString(csv.Object, "status", "reason")
				return fmt.Errorf("CSV %s failed: %s", name, reason)
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("CSV %s did not succeed within %s", name, opts.Timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(opts.Interval):
		}
	}
}

// waitForDevDeployments waits for the CSV's deployments to run the new image.
func waitForDevDeployments(ctx context.Context, c *kube.Clients, namespace string, csv *unstructured.Unstructured, opts DevDeployOptions) ([]DevDeployResult, error) {
	deployments, _, _ := unstructured.NestedSlice(csv.Object, "spec", "install", "spec", "deployments")
	deadline := time.Now().Add(opts.Timeout)
	var results []DevDeployResult
	for _, entry := range deployments {
		deployment, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		name, _ := deployment["name"].(string)
		if err := waitForDeployment(ctx, c, namespace, name, opts.Image, deadline, opts.Interval); err != nil {
			return results, err
		}
		results = append(results, DevDeployResult{Step: "deployment", Detail: name + " rolled out"})
	}
	return results, nil
}

// waitForDeployment polls one deployment until every replica runs image.
func waitForDeployment(ctx context.Context, c *kube.Clients, namespace, name, image string, deadline time.Time, interval time.Duration) error {
	for {
		deployment, err := c.Kube.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
		if err == nil && deploymentRunsImage(deployment, image) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("deployment %s did not roll out %s in time", name, image)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

// deploymentRunsImage reports whether the pod template runs image and every
// replica is up to date.
func deploymentRunsImage(deployment *appsv1.Deployment, image string) bool {
	for _, container := range deployment.Spec.Template.Spec.Containers {
		for _, env := range container.Env {
			if env.Name == "IMAGE" && env.Value != image {
				return false
			}
		}
		if container.Name == "manager" && container.Image != image {
			return false
		}
	}
	if deployment.Spec.Replicas != nil && deployment.Status.UpdatedReplicas < *deployment.Spec.Replicas {
		return false
	}
	return true
}
