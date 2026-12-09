package ocloud

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

// Kinds a ZTP backup holds.
const (
	kindClusterInstance = "ClusterInstance"
	kindSecret          = "Secret"
	kindBareMetalHost   = "BareMetalHost"
	kindManagedCluster  = "ManagedCluster"
	kindApplication     = "Application"
)

// DefaultArgoNamespace is where OpenShift GitOps runs the ZTP applications.
const DefaultArgoNamespace = "openshift-gitops"

// sanitize strips the fields the API server owns, so a backup can be
// re-applied and diffed.
func sanitize(u *unstructured.Unstructured) *unstructured.Unstructured {
	c := u.DeepCopy()
	for _, f := range []string{"uid", "resourceVersion", "managedFields", "ownerReferences", "creationTimestamp", "generation", "selfLink"} {
		unstructured.RemoveNestedField(c.Object, "metadata", f)
	}
	unstructured.RemoveNestedField(c.Object, "status")
	return c
}

// BackupZTP gathers what is needed to rebuild a GitOps ZTP spoke, or to
// power off its hosts after it is gone: the ClusterInstance, its BMC and
// pull Secrets, the BareMetalHosts, the ManagedCluster and the Argo CD
// Applications that manage it. Optional objects that are missing become
// notes.
func BackupZTP(ctx context.Context, c *kube.Clients, cluster, argoNamespace string, apps []string) ([]*unstructured.Unstructured, []string, error) {
	ci, err := c.Dyn.Resource(kube.GVRClusterInstance).Namespace(cluster).Get(ctx, cluster, metav1.GetOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("reading ClusterInstance %s/%s: %w", cluster, cluster, err)
	}
	if err := CheckNotProvisioned(ci); err != nil {
		return nil, nil, err
	}
	objs := []*unstructured.Unstructured{sanitize(ci)}
	var notes []string

	for _, name := range clusterInstanceSecrets(ci) {
		secret, err := c.Kube.CoreV1().Secrets(cluster).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			notes = append(notes, fmt.Sprintf("Secret %s/%s: %v", cluster, name, err))
			continue
		}
		u, err := secretObject(secret)
		if err != nil {
			return nil, nil, err
		}
		objs = append(objs, sanitize(u))
	}

	bmhs, err := c.Dyn.Resource(kube.GVRBareMetalHost).Namespace(cluster).List(ctx, metav1.ListOptions{})
	if err != nil {
		notes = append(notes, fmt.Sprintf("BareMetalHosts in %s: %v", cluster, err))
	} else {
		for i := range bmhs.Items {
			objs = append(objs, sanitize(&bmhs.Items[i]))
		}
	}

	if mc, err := c.Dyn.Resource(kube.GVRManagedCluster).Get(ctx, cluster, metav1.GetOptions{}); err != nil {
		notes = append(notes, fmt.Sprintf("ManagedCluster %s: %v", cluster, err))
	} else {
		objs = append(objs, sanitize(mc))
	}

	if len(apps) == 0 {
		if apps, err = ManagingApps(ctx, c.Dyn, argoNamespace, cluster); err != nil {
			notes = append(notes, err.Error())
		}
	}
	for _, name := range apps {
		app, err := c.Dyn.Resource(kube.GVRApplication).Namespace(argoNamespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, nil, fmt.Errorf("reading Application %s/%s: %w", argoNamespace, name, err)
		}
		objs = append(objs, sanitize(app))
	}
	return objs, notes, nil
}

// clusterInstanceSecrets lists the pull secret and BMC credential Secrets a
// ClusterInstance refers to.
func clusterInstanceSecrets(ci *unstructured.Unstructured) []string {
	set := map[string]bool{}
	if name := str(ci, "spec", "pullSecretRef", "name"); name != "" {
		set[name] = true
	}
	for _, node := range clusterInstanceNodes(ci) {
		if name, _, _ := unstructured.NestedString(node, "bmcCredentialsName", "name"); name != "" {
			set[name] = true
		}
	}
	names := make([]string, 0, len(set))
	for n := range set {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func clusterInstanceNodes(ci *unstructured.Unstructured) []map[string]any {
	raw, _, _ := unstructured.NestedSlice(ci.Object, "spec", "nodes")
	var out []map[string]any
	for _, r := range raw {
		if m, ok := r.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func secretObject(s *corev1.Secret) (*unstructured.Unstructured, error) {
	s = s.DeepCopy()
	s.APIVersion, s.Kind = "v1", kindSecret
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(s)
	if err != nil {
		return nil, fmt.Errorf("converting Secret %s: %w", s.Name, err)
	}
	return &unstructured.Unstructured{Object: obj}, nil
}

// ManagingApps lists the Argo CD Applications whose resources include the
// cluster's ClusterInstance.
func ManagingApps(ctx context.Context, dyn dynamic.Interface, argoNamespace, cluster string) ([]string, error) {
	list, err := dyn.Resource(kube.GVRApplication).Namespace(argoNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing Argo CD Applications in %s: %w", argoNamespace, err)
	}
	var out []string
	for i := range list.Items {
		resources, _, _ := unstructured.NestedSlice(list.Items[i].Object, "status", "resources")
		for _, r := range resources {
			m, ok := r.(map[string]any)
			if ok && m["kind"] == kindClusterInstance && m["name"] == cluster && m["namespace"] == cluster {
				out = append(out, list.Items[i].GetName())
				break
			}
		}
	}
	return out, nil
}

// Backup is a ZTP backup read from disk.
type Backup struct {
	Objects []*unstructured.Unstructured
}

// LoadBackup reads every YAML file in dir.
func LoadBackup(dir string) (*Backup, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	b := &Backup{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", f, err)
		}
		j, err := utilyaml.ToJSON(raw)
		if err != nil {
			return nil, fmt.Errorf("parsing %s: %w", f, err)
		}
		u := &unstructured.Unstructured{}
		if err := u.UnmarshalJSON(j); err != nil {
			return nil, fmt.Errorf("parsing %s: %w", f, err)
		}
		b.Objects = append(b.Objects, u)
	}
	return b, nil
}

func (b *Backup) find(kind, namespace, name string) *unstructured.Unstructured {
	for _, o := range b.Objects {
		if o.GetKind() == kind && o.GetNamespace() == namespace && o.GetName() == name {
			return o
		}
	}
	return nil
}

func (b *Backup) ofKind(kind string) []*unstructured.Unstructured {
	var out []*unstructured.Unstructured
	for _, o := range b.Objects {
		if o.GetKind() == kind {
			out = append(out, o)
		}
	}
	return out
}

// ClusterInstance returns the backed-up ClusterInstance of the cluster.
func (b *Backup) ClusterInstance(cluster string) (*unstructured.Unstructured, error) {
	if ci := b.find(kindClusterInstance, cluster, cluster); ci != nil {
		return ci, nil
	}
	return nil, fmt.Errorf("the backup has no ClusterInstance %s/%s; run `ocloud ztp backup %s` first", cluster, cluster, cluster)
}

// BMCTarget is one host's BMC, from a backup.
type BMCTarget struct {
	Host     string
	Address  string
	Username string
	Password string
}

// BMCTargets returns the BMC of every node of the backed-up cluster. Only
// these systems are ever powered off: a shared BMC endpoint such as
// sushy-tools may also serve other clusters' hosts.
func (b *Backup) BMCTargets(cluster string) ([]BMCTarget, error) {
	ci, err := b.ClusterInstance(cluster)
	if err != nil {
		return nil, err
	}
	var out []BMCTarget
	for _, node := range clusterInstanceNodes(ci) {
		host, _, _ := unstructured.NestedString(node, "hostName")
		addr, _, _ := unstructured.NestedString(node, "bmcAddress")
		if addr == "" {
			return nil, fmt.Errorf("node %q has no bmcAddress", host)
		}
		creds, err := b.credentials(cluster, node)
		if err != nil {
			return nil, err
		}
		out = append(out, BMCTarget{Host: host, Address: addr, Username: creds.Username, Password: creds.Password})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("ClusterInstance %s/%s has no nodes", cluster, cluster)
	}
	return out, nil
}

// credentials reads a node's BMC login from the backed-up Secrets.
func (b *Backup) credentials(namespace string, node map[string]any) (BMCCredentials, error) {
	host, _, _ := unstructured.NestedString(node, "hostName")
	name, _, _ := unstructured.NestedString(node, "bmcCredentialsName", "name")
	if name == "" {
		return BMCCredentials{}, fmt.Errorf("node %q has no bmcCredentialsName", host)
	}
	secret := b.find(kindSecret, namespace, name)
	if secret == nil {
		return BMCCredentials{}, fmt.Errorf("the backup has no BMC Secret %s/%s for node %q", namespace, name, host)
	}
	user, err := secretValue(secret, "username")
	if err != nil {
		return BMCCredentials{}, err
	}
	pass, err := secretValue(secret, "password")
	if err != nil {
		return BMCCredentials{}, err
	}
	return BMCCredentials{Username: user, Password: pass}, nil
}

func secretValue(s *unstructured.Unstructured, key string) (string, error) {
	enc := str(s, "data", key)
	if enc == "" {
		return "", fmt.Errorf("secret %s/%s has no %s", s.GetNamespace(), s.GetName(), key)
	}
	b, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return "", fmt.Errorf("secret %s/%s: %s is not base64", s.GetNamespace(), s.GetName(), key)
	}
	return string(b), nil
}

// TeardownOptions configures TeardownZTP.
type TeardownOptions struct {
	ArgoNamespace string
	// Apps are the Argo CD Applications whose sync to turn off; empty means
	// every Application that manages the ClusterInstance.
	Apps []string
	// NoArgo says no Application manages the cluster, so deleting it without
	// turning off any sync is safe.
	NoArgo   bool
	DryRun   bool
	Wait     bool
	Interval time.Duration
	Timeout  time.Duration
}

// TeardownZTP removes a GitOps ZTP spoke so its hosts can be reused: it
// turns off Argo CD auto-sync (so git does not rebuild it), deletes the
// ClusterInstance and ManagedCluster, and optionally waits for the
// BareMetalHosts, ManagedCluster and namespace to go. Nothing is forced.
func TeardownZTP(ctx context.Context, c *kube.Clients, cluster string, opts TeardownOptions, report func(string)) ([]Result, error) {
	dyn := c.Dyn
	ci, err := dyn.Resource(kube.GVRClusterInstance).Namespace(cluster).Get(ctx, cluster, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		ci = nil
	case err != nil:
		return nil, fmt.Errorf("reading ClusterInstance %s/%s: %w", cluster, cluster, err)
	}
	if err := CheckNotProvisioned(ci); err != nil {
		return nil, err
	}
	apps := opts.Apps
	if len(apps) == 0 {
		var err error
		if apps, err = ManagingApps(ctx, dyn, opts.ArgoNamespace, cluster); err != nil {
			return nil, err
		}
	}
	if len(apps) == 0 && !opts.NoArgo {
		if err := checkUnmanaged(ci != nil, opts.ArgoNamespace, cluster); err != nil {
			return nil, err
		}
	}
	var results []Result
	for _, app := range apps {
		res, err := disableSync(ctx, dyn, opts.ArgoNamespace, app, opts.DryRun)
		results = append(results, res)
		if err != nil {
			return results, err
		}
	}
	for _, target := range []struct {
		gvr      schema.GroupVersionResource
		kind, ns string
	}{
		{kube.GVRClusterInstance, kindClusterInstance, cluster},
		{kube.GVRManagedCluster, kindManagedCluster, ""},
	} {
		res, err := deleteObject(ctx, dyn, target.gvr, target.kind, target.ns, cluster, opts.DryRun)
		results = append(results, res)
		if err != nil {
			return results, err
		}
	}
	if opts.DryRun || !opts.Wait {
		return results, nil
	}
	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	return results, waitTornDown(ctx, c, cluster, opts.Interval, report)
}

// provisioningRequestLabel names the ProvisioningRequest that created a
// ClusterInstance. Backups keep it, unlike ownerReferences.
const provisioningRequestLabel = "provisioningrequest.clcm.openshift.io/name"

// CheckNotProvisioned refuses a ClusterInstance that O-Cloud Manager created
// from a ProvisioningRequest: the ztp commands would delete or power off a
// spoke behind its back. Such a spoke is removed with `provision delete`.
func CheckNotProvisioned(ci *unstructured.Unstructured) error {
	if ci == nil {
		return nil
	}
	pr := ci.GetLabels()[provisioningRequestLabel]
	for _, ref := range ci.GetOwnerReferences() {
		if ref.Kind == "ProvisioningRequest" {
			pr = ref.Name
		}
	}
	if pr == "" {
		return nil
	}
	return fmt.Errorf("ClusterInstance %s/%s belongs to ProvisioningRequest %s: O-Cloud Manager manages this spoke, not GitOps ZTP; "+
		"remove it with `ocloud provision delete %s --confirm`", ci.GetNamespace(), ci.GetName(), pr, pr)
}

// checkUnmanaged refuses to go on when the ClusterInstance still exists and
// no Application was found for it: GitOps would rebuild what teardown deletes.
// A re-run after the ClusterInstance is gone has nothing left to protect.
func checkUnmanaged(ciExists bool, argoNamespace, cluster string) error {
	if !ciExists {
		return nil
	}
	return fmt.Errorf("no Argo CD Application in %s manages ClusterInstance %s/%s, so git may rebuild it: "+
		"pass --argo-app or --argo-namespace, or --no-argo if nothing manages it", argoNamespace, cluster, cluster)
}

func disableSync(ctx context.Context, dyn dynamic.Interface, ns, app string, dryRun bool) (Result, error) {
	res := Result{Kind: kindApplication, Name: app, Namespace: ns}
	client := dyn.Resource(kube.GVRApplication).Namespace(ns)
	current, err := client.Get(ctx, app, metav1.GetOptions{})
	if err != nil {
		return res, fmt.Errorf("reading Application %s/%s: %w", ns, app, err)
	}
	if _, set, _ := unstructured.NestedFieldNoCopy(current.Object, "spec", "syncPolicy", "automated"); !set {
		res.Action = "sync already off"
		return res, nil
	}
	if dryRun {
		res.Action = "would turn off sync"
		return res, nil
	}
	if _, err := client.Patch(ctx, app, types.MergePatchType, []byte(`{"spec":{"syncPolicy":null}}`), metav1.PatchOptions{}); err != nil {
		return res, fmt.Errorf("turning off sync of Application %s/%s: %w", ns, app, err)
	}
	// A parent app-of-apps can put the policy straight back; check.
	after, err := client.Get(ctx, app, metav1.GetOptions{})
	if err != nil {
		return res, fmt.Errorf("reading Application %s/%s: %w", ns, app, err)
	}
	if _, set, _ := unstructured.NestedFieldNoCopy(after.Object, "spec", "syncPolicy", "automated"); set {
		return res, fmt.Errorf("auto-sync of Application %s/%s is still on; is it managed by a parent application?", ns, app)
	}
	res.Action = "sync turned off"
	return res, nil
}

func deleteObject(ctx context.Context, dyn dynamic.Interface, gvr schema.GroupVersionResource, kind, ns, name string, dryRun bool) (Result, error) {
	res := Result{Kind: kind, Name: name, Namespace: ns}
	client := dyn.Resource(gvr).Namespace(ns)
	if _, err := client.Get(ctx, name, metav1.GetOptions{}); apierrors.IsNotFound(err) {
		res.Action = "not found"
		return res, nil
	} else if err != nil {
		return res, fmt.Errorf("reading %s %s: %w", kind, name, err)
	}
	if dryRun {
		res.Action = "would delete"
		return res, nil
	}
	if err := client.Delete(ctx, name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return res, fmt.Errorf("deleting %s %s: %w", kind, name, err)
	}
	res.Action = "deleted"
	return res, nil
}

// waitTornDown waits for the cluster's BareMetalHosts, its ManagedCluster
// and its namespace to be gone, in the order the finalizers release them.
func waitTornDown(ctx context.Context, c *kube.Clients, cluster string, interval time.Duration, report func(string)) error {
	steps := []struct {
		what string
		gone func() (bool, error)
	}{
		{"BareMetalHosts in " + cluster, func() (bool, error) {
			list, err := c.Dyn.Resource(kube.GVRBareMetalHost).Namespace(cluster).List(ctx, metav1.ListOptions{})
			return err == nil && len(list.Items) == 0, ignoreNotFound(err)
		}},
		{"ManagedCluster " + cluster, func() (bool, error) {
			_, err := c.Dyn.Resource(kube.GVRManagedCluster).Get(ctx, cluster, metav1.GetOptions{})
			return apierrors.IsNotFound(err), ignoreNotFound(err)
		}},
		{"namespace " + cluster, func() (bool, error) {
			_, err := c.Kube.CoreV1().Namespaces().Get(ctx, cluster, metav1.GetOptions{})
			return apierrors.IsNotFound(err), ignoreNotFound(err)
		}},
	}
	for _, s := range steps {
		if err := poll(ctx, interval, s.what+" to be deleted", s.gone); err != nil {
			return err
		}
		report(s.what + " deleted")
	}
	return nil
}

func ignoreNotFound(err error) error {
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// Power is the part of a BMC client PowerOff needs.
type Power interface {
	PowerState(ctx context.Context) (string, error)
	SetPower(ctx context.Context, resetType string) error
}

// How long PowerOff waits for a BMC to report Off, and how often it asks;
// variables so tests need not wait.
var (
	powerOffInterval = 2 * time.Second
	powerOffTimeout  = time.Minute
)

// PowerOff force-powers-off each target that is not already off.
func PowerOff(ctx context.Context, targets []BMCTarget, connect func(BMCTarget) (Power, error), dryRun bool) ([]Result, error) {
	var results []Result
	var errs []error
	for _, t := range targets {
		res := Result{Kind: "BMC", Name: t.Host, Detail: RedactAddress(t.Address)}
		bmc, err := connect(t)
		if err == nil {
			res.Action, err = powerOffOne(ctx, bmc, dryRun)
		}
		if err != nil {
			res.Action = "failed"
			errs = append(errs, fmt.Errorf("%s: %w", t.Host, err))
		}
		results = append(results, res)
	}
	return results, errors.Join(errs...)
}

func powerOffOne(ctx context.Context, bmc Power, dryRun bool) (Action, error) {
	state, err := bmc.PowerState(ctx)
	switch {
	case err != nil:
		return "", err
	case isOff(state):
		return ActionAlreadyOff, nil
	case dryRun:
		return Action("would power off (now " + state + ")"), nil
	}
	if err := bmc.SetPower(ctx, "ForceOff"); err != nil {
		return "", err
	}
	if err := waitPowerOff(ctx, bmc); err != nil {
		return "", err
	}
	return ActionPowerOff, nil
}

// isOff reports whether a Redfish PowerState means the host is off.
func isOff(state string) bool { return strings.EqualFold(state, "Off") }

// waitPowerOff waits for the BMC to report Off: a reset is only accepted, not
// done, when SetPower returns, and a host left on keeps holding the VIPs.
func waitPowerOff(ctx context.Context, bmc Power) error {
	ctx, cancel := context.WithTimeout(ctx, powerOffTimeout)
	defer cancel()
	last := ""
	err := poll(ctx, powerOffInterval, "the BMC to report Off", func() (bool, error) {
		state, err := bmc.PowerState(ctx)
		if err != nil {
			last = err.Error()
			return false, nil
		}
		last = "power state " + state
		return isOff(state), nil
	})
	if err != nil {
		return fmt.Errorf("%w (last: %s)", err, last)
	}
	return nil
}

// RedactAddress drops any credentials embedded in a BMC URL.
func RedactAddress(addr string) string {
	if at := strings.LastIndex(addr, "@"); at >= 0 {
		if scheme := strings.Index(addr, "://"); scheme >= 0 && scheme < at {
			return addr[:scheme+3] + addr[at+1:]
		}
	}
	return addr
}

// RestoreSync puts back the sync policy each backed-up Application had.
// only restricts the restore to those Application names when non-empty.
// fallback is used for Applications whose backup has none, such as one
// backed up after sync was already off; nil skips them.
func RestoreSync(ctx context.Context, dyn dynamic.Interface, b *Backup, only []string, fallback map[string]any, dryRun bool) ([]Result, error) {
	apps := b.ofKind(kindApplication)
	if len(only) > 0 {
		// Applications may live outside the default Argo CD namespace; match
		// on the name and keep the backup's namespace.
		var filtered []*unstructured.Unstructured
		for _, want := range only {
			var found *unstructured.Unstructured
			for _, app := range apps {
				if app.GetName() == want {
					found = app
					break
				}
			}
			if found == nil {
				return nil, fmt.Errorf("the backup has no Application %s", want)
			}
			filtered = append(filtered, found)
		}
		apps = filtered
	}
	if len(apps) == 0 {
		return nil, errors.New("the backup has no Argo CD Application")
	}
	var results []Result
	for _, app := range apps {
		res := Result{Kind: kindApplication, Name: app.GetName(), Namespace: app.GetNamespace()}
		policy, _, _ := unstructured.NestedMap(app.Object, "spec", "syncPolicy")
		if len(policy) == 0 {
			policy = fallback
		}
		if len(policy) == 0 {
			res.Action, res.Detail = "skipped", "the backup has no sync policy; use --automated"
			results = append(results, res)
			continue
		}
		if dryRun {
			res.Action = "would restore sync"
			results = append(results, res)
			continue
		}
		patch, err := (&unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"syncPolicy": policy}}}).MarshalJSON()
		if err != nil {
			return results, err
		}
		if _, err := dyn.Resource(kube.GVRApplication).Namespace(app.GetNamespace()).Patch(ctx, app.GetName(), types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
			return results, fmt.Errorf("restoring sync of Application %s/%s: %w", app.GetNamespace(), app.GetName(), err)
		}
		res.Action = "sync restored"
		results = append(results, res)
	}
	return results, nil
}
