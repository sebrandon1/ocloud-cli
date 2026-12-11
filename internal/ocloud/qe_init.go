package ocloud

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

// Mock SMO defaults for `qe init`.
const (
	// QEDefaultSMOImage is the mock SMO the eco-ci-cd QE setup deploys,
	// pinned by digest.
	QEDefaultSMOImage = "quay.io/rh-ee-klaskosk/oran-mock-smo@sha256:b755fdc5ed74cbb1f6e1e1c111574bc1b8f425a76024437c806c0d93b94a8d3d"
	// QEDefaultSMOSubdomain is the route host in front of the apps domain,
	// the suite's ECO_CNF_RAN_MOCK_SMO_SUBDOMAIN default.
	QEDefaultSMOSubdomain = "smo"
	// QESMOCABundle is the ConfigMap in the O-Cloud Manager namespace that
	// holds the router CA, so O2 IMS trusts the mock SMO's route.
	QESMOCABundle = "o2ims-smo-ca-bundle"

	qeSMORegistrationEndpoint = "/mock_smo/v1/o2ims_ocloud_observer"
	qeSMOTestClient           = "oran-smo-test-client"
	qeSMOPort                 = 8443
	qeRouterCANamespace       = "openshift-config-managed"
	qeRouterCAConfigMap       = "default-ingress-cert"
	qeCABundleKey             = "ca-bundle.crt"
	qeArgoTrackingAnnotation  = "argocd.argoproj.io/tracking-id"
	qeArgoInstanceLabel       = "app.kubernetes.io/instance"
	// qeO2AdminRole is the O-Cloud Manager ClusterRole with full O2 access.
	qeO2AdminRole = "oran-o2ims-admin-role"

	// QEManagedByLabel and QEManagedBy mark every object QEInit creates, so
	// QETeardown deletes only those.
	QEManagedByLabel = "app.kubernetes.io/managed-by"
	QEManagedBy      = "ocloud-qe"
	// QERegisteredAnnotation on the Inventory holds the SMO URL QEInit
	// registered, so QETeardown unregisters only its own registration.
	QERegisteredAnnotation = "qe.ocloud-cli/registered-smo"
)

// QEInitOptions configures QEInit.
type QEInitOptions struct {
	// OCMNamespace is where O-Cloud Manager runs; detected when empty.
	OCMNamespace string
	// CloudID is set when the Inventory has none; a random UUID when empty.
	CloudID string
	// TemplateName and TemplateAffix select the ClusterTemplate family;
	// inferred when the hub has one.
	TemplateName  string
	TemplateAffix string
	// FromTemplate is the ClusterTemplate copied to <name>.<affix>-v1; the
	// first validated one of the family when empty. As namespace/name it can
	// be in another namespace, which starts the family in <name>-<affix>.
	FromTemplate string
	// TestClient is the service account in OCMNamespace that the suite's
	// token mode mints tokens for; QEDefaultTestClient when empty.
	TestClient string
	// SMONamespace, SMOImage and SMOSubdomain place the mock SMO.
	SMONamespace string
	SMOImage     string
	SMOSubdomain string
	// Skip steps.
	SkipCloudID, SkipTestClient, SkipTemplate, SkipSMO bool
	// Force makes QETeardown remove the mock SMO's objects and registration
	// even without the marks QEInit leaves, for hubs set up before them.
	Force bool
	// Profile is the O-Cloud Manager release profile, for copying templates.
	Profile version.Profile
	DryRun  bool
}

// QEInit prepares a hub for the eco-gotests O-RAN suite: it sets the
// Inventory cloudID, creates the test client service account, adds the
// <name>.<affix>-v1 ClusterTemplate, deploys a mock SMO and registers it in
// the Inventory. Each step only adds what is missing and never replaces what
// someone else configured; those cases are reported as skipped with the
// reason. The mock SMO accepts unauthenticated calls, so no Keycloak is
// needed, and its route uses the router's default certificate, so no
// cluster-wide CA or Proxy change is made.
func QEInit(ctx context.Context, c *kube.Clients, opts QEInitOptions) ([]Result, error) {
	opts = opts.withDefaults(ctx, c)
	inventory, err := FindInventory(ctx, c.Dyn, opts.OCMNamespace, "")
	if err != nil {
		return nil, err
	}

	var results []Result
	if !opts.SkipCloudID {
		res, err := qeInitCloudID(ctx, c, inventory, opts)
		results = append(results, res)
		if err != nil {
			return results, err
		}
	}
	if !opts.SkipTestClient {
		res, err := qeInitTestClient(ctx, c, opts)
		results = append(results, res...)
		if err != nil {
			return results, err
		}
	}
	if !opts.SkipTemplate {
		res, err := qeInitTemplate(ctx, c, opts)
		results = append(results, res...)
		if err != nil {
			return results, err
		}
	}
	if !opts.SkipSMO {
		res, err := qeInitSMO(ctx, c, opts)
		results = append(results, res...)
		if err != nil {
			return results, err
		}
	}
	return results, nil
}

// withDefaults fills the namespaces, image and subdomain left empty.
func (o QEInitOptions) withDefaults(ctx context.Context, c *kube.Clients) QEInitOptions {
	if o.OCMNamespace == "" {
		o.OCMNamespace = OCMNamespace(ctx, c.Dyn)
	}
	if o.SMONamespace == "" {
		o.SMONamespace = QEDefaultSMONamespace
	}
	if o.SMOImage == "" {
		o.SMOImage = QEDefaultSMOImage
	}
	if o.SMOSubdomain == "" {
		o.SMOSubdomain = QEDefaultSMOSubdomain
	}
	if o.TestClient == "" {
		o.TestClient = QEDefaultTestClient
	}
	return o
}

func inventoryResult(inventory *unstructured.Unstructured) Result {
	return Result{Kind: "Inventory", Name: inventory.GetName(), Namespace: inventory.GetNamespace()}
}

func patchInventory(ctx context.Context, c *kube.Clients, inventory *unstructured.Unstructured, spec map[string]any) error {
	return patchInventoryBody(ctx, c, inventory, map[string]any{"spec": spec})
}

// patchInventoryBody merge-patches the Inventory with body, for changes
// that also touch metadata.
func patchInventoryBody(ctx context.Context, c *kube.Clients, inventory *unstructured.Unstructured, patch map[string]any) error {
	body, err := json.Marshal(patch)
	if err != nil {
		return err
	}
	_, err = c.Dyn.Resource(kube.GVRInventory).Namespace(inventory.GetNamespace()).
		Patch(ctx, inventory.GetName(), types.MergePatchType, body, metav1.PatchOptions{})
	if err != nil {
		return fmt.Errorf("patching Inventory %s: %w", inventory.GetName(), err)
	}
	return nil
}

func qeInitCloudID(ctx context.Context, c *kube.Clients, inventory *unstructured.Unstructured, opts QEInitOptions) (Result, error) {
	res := inventoryResult(inventory)
	if current := str(inventory, "spec", "cloudID"); current != "" {
		res.Action, res.Detail = ActionUnchanged, "cloudID "+current
		return res, nil
	}
	id := opts.CloudID
	if id == "" {
		id = uuid.NewString()
	}
	if _, err := uuid.Parse(id); err != nil {
		return res, fmt.Errorf("cloud ID %q is not a UUID", id)
	}
	res.Detail = "cloudID " + id
	if opts.DryRun {
		res.Action = ActionWouldUpdate
		return res, nil
	}
	if err := patchInventory(ctx, c, inventory, map[string]any{"cloudID": id}); err != nil {
		return res, err
	}
	res.Action = ActionUpdated
	return res, nil
}

// qeInitTestClient creates the service account the suite's token mode mints
// tokens for, bound to the O2 admin role the way upstream's testing manifest
// does.
func qeInitTestClient(ctx context.Context, c *kube.Clients, opts QEInitOptions) ([]Result, error) {
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: opts.TestClient, Namespace: opts.OCMNamespace}}
	res, err := qeEnsureTyped(ctx, c.Kube.CoreV1().ServiceAccounts(opts.OCMNamespace), "ServiceAccount", sa, opts.DryRun)
	if err != nil {
		return []Result{res}, err
	}
	binding := qeTestClientBinding(opts.OCMNamespace, opts.TestClient)
	bres, err := qeEnsureTyped(ctx, c.Kube.RbacV1().ClusterRoleBindings(), "ClusterRoleBinding", binding, opts.DryRun)
	return []Result{res, bres}, err
}

// qeTestClientBinding binds the test client to the O2 admin role. For the
// default test client it has upstream's name, oran-o2ims-test-client-binding.
func qeTestClientBinding(namespace, testClient string) *rbacv1.ClusterRoleBinding {
	return &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "oran-o2ims-" + testClient + "-binding"},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: qeO2AdminRole},
		Subjects:   []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: testClient, Namespace: namespace}},
	}
}

func qeInitTemplate(ctx context.Context, c *kube.Clients, opts QEInitOptions) ([]Result, error) {
	sourceNS, source := "", opts.FromTemplate
	if strings.Contains(source, "/") {
		ns, name, err := ParseRef(source)
		if err != nil {
			return []Result{{Kind: "ClusterTemplate", Action: ActionSkipped, Detail: "--from-template: " + err.Error()}}, err
		}
		sourceNS, source = ns, name
	}
	family, err := qeFindFamily(ctx, c, opts.TemplateName, opts.TemplateAffix)
	if err != nil {
		// A source in another namespace can start a family the hub lacks.
		if sourceNS == "" || opts.TemplateName == "" || opts.TemplateAffix == "" {
			return []Result{{Kind: "ClusterTemplate", Action: ActionSkipped, Detail: err.Error()}}, nil
		}
		family = qeFamily{
			name: opts.TemplateName, affix: opts.TemplateAffix,
			namespace: opts.TemplateName + "-" + opts.TemplateAffix, versions: map[string]qeFamilyMember{},
		}
	}
	if sourceNS == "" {
		sourceNS = family.namespace
	}
	target := family.full(qeValidTemplate)
	res := Result{Kind: "ClusterTemplate", Name: target, Namespace: family.namespace}
	if _, found := family.versions[qeValidTemplate]; found {
		res.Action = ActionUnchanged
		return []Result{res}, nil
	}
	if source == "" {
		if source = family.firstValidated(); source == "" {
			res.Action, res.Detail = ActionSkipped, "no validated template in "+family.namespace+" to copy; pass --from-template"
			return []Result{res}, nil
		}
	}
	src, err := GetTemplate(ctx, c.Dyn, sourceNS, source)
	if err != nil {
		return []Result{res}, err
	}
	if src.GetAnnotations()[qeArgoTrackingAnnotation] != "" || src.GetLabels()[qeArgoInstanceLabel] != "" {
		res.Action, res.Detail = ActionSkipped, source+" is managed by Argo CD, which would prune a copy: add "+target+" to Git"
		return []Result{res}, nil
	}
	// The copy keeps the source's spec.name, which names the template.
	if name := str(src, "spec", "name"); name != family.name {
		res.Action, res.Detail = ActionSkipped, fmt.Sprintf("%s/%s has spec.name %q, not %q", sourceNS, source, name, family.name)
		return []Result{res}, nil
	}
	var results []Result
	if sourceNS != family.namespace {
		// O-Cloud Manager writes each cluster's policy ConfigMap to the
		// policy namespace, and validation fails without it.
		for _, ns := range []string{family.namespace, opts.Profile.PolicyNamespacePrefix + family.namespace} {
			nsRes, err := qeEnsureTyped(ctx, c.Kube.CoreV1().Namespaces(), "Namespace",
				&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, opts.DryRun)
			results = append(results, nsRes)
			if err != nil {
				return results, err
			}
		}
	}
	bumped, err := BumpTemplate(ctx, c, sourceNS, source, BumpOptions{
		Version: family.affix + "-" + qeValidTemplate, TargetNamespace: family.namespace, DryRun: opts.DryRun,
	}, opts.Profile)
	return append(results, bumped...), err
}

// errSeveralFamilies means the family cannot be inferred.
var errSeveralFamilies = errors.New("several template families")

// qeFamily is one ClusterTemplate family as the suite addresses it.
type qeFamily struct {
	name, affix, namespace string
	// versions maps the suite's version (v1, v7, ...) to the template's
	// metadata name and whether it is validated.
	versions map[string]qeFamilyMember
}

type qeFamilyMember struct {
	object    string
	validated bool
}

func (f qeFamily) full(v string) string { return fmt.Sprintf("%s.%s-%s", f.name, f.affix, v) }

// firstValidated is the validated member with the lowest name, for a stable
// choice.
func (f qeFamily) firstValidated() string {
	var names []string
	for _, m := range f.versions {
		if m.validated {
			names = append(names, m.object)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

// qeFindFamily finds the ClusterTemplate family <name>.<affix>-<version> in
// namespace <name>-<affix>, inferring name and affix when the hub has a
// single family.
func qeFindFamily(ctx context.Context, c *kube.Clients, name, affix string) (qeFamily, error) {
	list, err := c.Dyn.Resource(kube.GVRClusterTemplate).List(ctx, metav1.ListOptions{})
	if err != nil {
		return qeFamily{}, err
	}
	families := map[string]*qeFamily{}
	for i := range list.Items {
		t := &list.Items[i]
		base := str(t, "spec", "name")
		famAffix, found := strings.CutPrefix(t.GetNamespace(), base+"-")
		if base == "" || !found {
			continue
		}
		v, found := strings.CutPrefix(str(t, "spec", "version"), famAffix+"-")
		if !found || (name != "" && name != base) || (affix != "" && affix != famAffix) {
			continue
		}
		key := base + "/" + famAffix
		f := families[key]
		if f == nil {
			f = &qeFamily{name: base, affix: famAffix, namespace: t.GetNamespace(), versions: map[string]qeFamilyMember{}}
			families[key] = f
		}
		f.versions[v] = qeFamilyMember{object: t.GetName(), validated: conditionStatus(t, qeTemplateValidated) == "True"}
	}
	switch len(families) {
	case 0:
		if name != "" && affix != "" {
			return qeFamily{}, fmt.Errorf("no ClusterTemplate %s.%s-<version> in namespace %s-%s", name, affix, name, affix)
		}
		return qeFamily{}, fmt.Errorf("no ClusterTemplate named <name>.<affix>-<version> in namespace <name>-<affix>")
	case 1:
		for _, f := range families {
			return *f, nil
		}
	}
	keys := make([]string, 0, len(families))
	for k := range families {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return qeFamily{}, fmt.Errorf("%w (%s): pass --template and --affix", errSeveralFamilies, strings.Join(keys, ", "))
}

func qeInitSMO(ctx context.Context, c *kube.Clients, opts QEInitOptions) ([]Result, error) {
	domain := AppsDomain(ctx, c)
	if domain == "" {
		return nil, fmt.Errorf("cannot read the cluster's apps domain from ingresses.config.openshift.io/cluster")
	}
	host := opts.SMOSubdomain + "." + domain
	smoURL := "https://" + host

	// Leave an SMO someone else deployed, such as the eco-ci-cd OAuth setup.
	deployRes := Result{Kind: "Deployment", Name: qeMockSMODeployment, Namespace: opts.SMONamespace}
	// A namespace still terminating after QETeardown keeps its Deployment
	// for a while; it must be gone before checking, or the old Deployment
	// passes for an existing SMO and nothing is recreated.
	if !opts.DryRun {
		if err := qeWaitNamespaceGone(ctx, c, opts.SMONamespace, qeSMOConditionWait); err != nil {
			return []Result{deployRes}, err
		}
	}
	if _, err := c.Kube.AppsV1().Deployments(opts.SMONamespace).Get(ctx, qeMockSMODeployment, metav1.GetOptions{}); err == nil {
		deployRes.Action, deployRes.Detail = ActionSkipped, "already deployed; not changed"
		res, err := qeInitRegistration(ctx, c, opts, smoURL)
		return append([]Result{deployRes}, res...), err
	} else if !apierrors.IsNotFound(err) {
		return []Result{deployRes}, fmt.Errorf("reading the mock SMO: %w", err)
	}

	var results []Result
	steps := []func() (Result, error){
		func() (Result, error) {
			ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: opts.SMONamespace}}
			return qeEnsureTyped(ctx, c.Kube.CoreV1().Namespaces(), "Namespace", ns, opts.DryRun)
		},
	}
	for _, sa := range []string{qeMockSMODeployment, qeSMOTestClient} {
		obj := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: sa, Namespace: opts.SMONamespace}}
		steps = append(steps, func() (Result, error) {
			return qeEnsureTyped(ctx, c.Kube.CoreV1().ServiceAccounts(opts.SMONamespace), "ServiceAccount", obj, opts.DryRun)
		})
	}
	for _, role := range qeSMOClusterRoles() {
		steps = append(steps, func() (Result, error) {
			return qeEnsureTyped(ctx, c.Kube.RbacV1().ClusterRoles(), "ClusterRole", role, opts.DryRun)
		})
	}
	for _, binding := range qeSMOClusterRoleBindings(opts.SMONamespace) {
		steps = append(steps, func() (Result, error) {
			return qeEnsureTyped(ctx, c.Kube.RbacV1().ClusterRoleBindings(), "ClusterRoleBinding", binding, opts.DryRun)
		})
	}
	steps = append(steps,
		func() (Result, error) {
			return qeEnsureTyped(ctx, c.Kube.CoreV1().ConfigMaps(opts.SMONamespace), "ConfigMap", qeSMOTrustBundle(opts.SMONamespace), opts.DryRun)
		},
		func() (Result, error) {
			return qeEnsureTyped(ctx, c.Kube.CoreV1().Services(opts.SMONamespace), "Service", qeSMOService(opts.SMONamespace), opts.DryRun)
		},
		func() (Result, error) {
			res, err := qeEnsureTyped(ctx, c.Kube.AppsV1().Deployments(opts.SMONamespace), "Deployment", qeSMODeployment(opts.SMONamespace, opts.SMOImage, smoURL), opts.DryRun)
			res.Detail = opts.SMOImage
			return res, err
		},
		func() (Result, error) { return qeEnsureRoute(ctx, c, opts.SMONamespace, host, opts.DryRun) },
	)
	for _, step := range steps {
		res, err := step()
		results = append(results, res)
		if err != nil {
			return results, err
		}
	}
	// O-Cloud Manager calls the mock SMO as soon as the Inventory names it;
	// calls that fail while the pod starts push its retries into a backoff.
	if !opts.DryRun {
		if err := qeWaitDeploymentReady(ctx, c, opts.SMONamespace, qeSMOConditionWait); err != nil {
			return results, err
		}
	}
	res, err := qeInitRegistration(ctx, c, opts, smoURL)
	results = append(results, res...)
	if err != nil || opts.DryRun || len(res) == 0 || res[len(res)-1].Action != ActionUnchanged {
		return results, err
	}
	// The Inventory already registered this URL, but the mock SMO behind it
	// is new. O-Cloud Manager only registers while the condition is not True,
	// so the new mock never hears from it unless the registration is redone.
	rereg, err := qeReregister(ctx, c, opts.OCMNamespace)
	return append(results, rereg), err
}

// qeReregister makes O-Cloud Manager register with the SMO again: it removes
// the SMO from the Inventory, waits for the operator to report it gone, and
// puts it back.
func qeReregister(ctx context.Context, c *kube.Clients, namespace string) (Result, error) {
	inventory, err := FindInventory(ctx, c.Dyn, namespace, "")
	if err != nil {
		return Result{Kind: "Inventory"}, err
	}
	res := inventoryResult(inventory)
	smo, _, _ := unstructured.NestedMap(inventory.Object, "spec", "smo")
	if conditionStatus(inventory, qeSMORegistered) != "True" {
		// Earlier calls to an SMO that was not serving yet leave O-Cloud
		// Manager retrying with a backoff that can reach minutes. Changing
		// spec.smo queues a reconcile now.
		if err := patchInventory(ctx, c, inventory, map[string]any{"smo": nil}); err != nil {
			return res, err
		}
		if err := patchInventory(ctx, c, inventory, map[string]any{"smo": smo}); err != nil {
			return res, err
		}
		res.Action, res.Detail = ActionUpdated, "registration retried now: the mock SMO was redeployed"
		return res, nil
	}
	if err := patchInventory(ctx, c, inventory, map[string]any{"smo": nil}); err != nil {
		return res, err
	}
	waitErr := qeWaitSMOStatus(ctx, c.Dyn, namespace, inventory.GetName(), "False", qeSMOConditionWait)
	// Put the SMO back even if the wait failed, so the Inventory is never
	// left without it.
	if err := patchInventory(ctx, c, inventory, map[string]any{"smo": smo}); err != nil {
		return res, err
	}
	if waitErr != nil {
		return res, fmt.Errorf("re-registering with the new mock SMO: %w", waitErr)
	}
	res.Action, res.Detail = ActionUpdated, "re-registered: the mock SMO was redeployed"
	return res, nil
}

// qeInitRegistration adds the router CA bundle and registers smoURL in the
// Inventory, unless the Inventory already names another SMO or CA bundle.
func qeInitRegistration(ctx context.Context, c *kube.Clients, opts QEInitOptions, smoURL string) ([]Result, error) {
	inventory, err := FindInventory(ctx, c.Dyn, opts.OCMNamespace, "")
	if err != nil {
		return nil, err
	}
	invRes := inventoryResult(inventory)
	current := str(inventory, "spec", "smo", "url")
	switch {
	case current == smoURL:
		invRes.Action, invRes.Detail = ActionUnchanged, "SMO "+smoURL
		return []Result{invRes}, nil
	case current != "":
		invRes.Action, invRes.Detail = ActionSkipped, "already registers SMO "+current+"; not changed"
		return []Result{invRes}, nil
	}

	var results []Result
	spec := map[string]any{"smo": map[string]any{"url": smoURL, "registrationEndpoint": qeSMORegistrationEndpoint}}
	invRes.Detail = "SMO " + smoURL
	switch bundle := str(inventory, "spec", "caBundleName"); bundle {
	case "", QESMOCABundle:
		ca, err := RouterCA(ctx, c)
		if err != nil {
			return nil, err
		}
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: QESMOCABundle, Namespace: opts.OCMNamespace},
			Data:       map[string]string{qeCABundleKey: string(ca)},
		}
		res, err := qeEnsureTyped(ctx, c.Kube.CoreV1().ConfigMaps(opts.OCMNamespace), "ConfigMap", cm, opts.DryRun)
		results = append(results, res)
		if err != nil {
			return results, err
		}
		spec["caBundleName"] = QESMOCABundle
		invRes.Detail += ", caBundleName " + QESMOCABundle
	default:
		invRes.Detail += fmt.Sprintf("; caBundleName %s is kept: it must trust the router CA from %s/%s",
			bundle, qeRouterCANamespace, qeRouterCAConfigMap)
	}
	if opts.DryRun {
		invRes.Action = ActionWouldUpdate
		return append(results, invRes), nil
	}
	patch := map[string]any{
		"metadata": map[string]any{"annotations": map[string]any{QERegisteredAnnotation: smoURL}},
		"spec":     spec,
	}
	if err := patchInventoryBody(ctx, c, inventory, patch); err != nil {
		return append(results, invRes), err
	}
	invRes.Action = ActionUpdated
	return append(results, invRes), nil
}

// RouterCA is the hub's default router CA, which signs the routes'
// default certificate.
func RouterCA(ctx context.Context, c *kube.Clients) ([]byte, error) {
	cm, err := c.Kube.CoreV1().ConfigMaps(qeRouterCANamespace).Get(ctx, qeRouterCAConfigMap, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("reading the router CA from %s/%s: %w", qeRouterCANamespace, qeRouterCAConfigMap, err)
	}
	if cm.Data[qeCABundleKey] == "" {
		return nil, fmt.Errorf("%s/%s has no %s", qeRouterCANamespace, qeRouterCAConfigMap, qeCABundleKey)
	}
	return []byte(cm.Data[qeCABundleKey]), nil
}

// qeOwned adds the QEInit mark to labels.
func qeOwned(labels map[string]string) map[string]string {
	out := map[string]string{QEManagedByLabel: QEManagedBy}
	for k, v := range labels {
		out[k] = v
	}
	return out
}

// qeIsOwned reports whether QEInit created the object.
func qeIsOwned(labels map[string]string) bool { return labels[QEManagedByLabel] == QEManagedBy }

// pointer returns a pointer to v, for optional API fields.
func pointer[T any](v T) *T { return &v }

func qeSMOLabels() map[string]string { return map[string]string{"app": qeMockSMODeployment} }

func qeSMOClusterRoles() []*rbacv1.ClusterRole {
	return []*rbacv1.ClusterRole{
		{
			ObjectMeta: metav1.ObjectMeta{Name: "oran-smo-token-reviewer-role"},
			Rules: []rbacv1.PolicyRule{
				{APIGroups: []string{"authentication.k8s.io"}, Resources: []string{"tokenreviews"}, Verbs: []string{"create"}},
				{APIGroups: []string{"authorization.k8s.io"}, Resources: []string{"subjectaccessreviews"}, Verbs: []string{"create"}},
			},
		},
		{
			ObjectMeta: metav1.ObjectMeta{Name: "oran-smo-ocloud-manager-role"},
			Rules: []rbacv1.PolicyRule{
				{NonResourceURLs: []string{"/mock_smo/v1/*"}, Verbs: []string{"get", "list", "create"}},
			},
		},
	}
}

func qeSMOClusterRoleBindings(namespace string) []*rbacv1.ClusterRoleBinding {
	bind := func(name, role, sa string) *rbacv1.ClusterRoleBinding {
		return &rbacv1.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role},
			Subjects:   []rbacv1.Subject{{Kind: rbacv1.ServiceAccountKind, Name: sa, Namespace: namespace}},
		}
	}
	return []*rbacv1.ClusterRoleBinding{
		// The mock SMO calls the O2 APIs after registration.
		bind("oran-smo-server-rolebinding", qeO2AdminRole, qeMockSMODeployment),
		bind("oran-smo-token-reviewer-rolebinding", "oran-smo-token-reviewer-role", qeMockSMODeployment),
		bind("oran-smo-test-client-rolebinding", "oran-smo-ocloud-manager-role", qeSMOTestClient),
	}
}

// qeSMOTrustBundle is filled with the cluster's trusted CAs by the network
// operator, so the mock SMO trusts the O2 IMS route.
func qeSMOTrustBundle(namespace string) *corev1.ConfigMap {
	return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
		Name: "ca-bundle", Namespace: namespace,
		Labels: map[string]string{"config.openshift.io/inject-trusted-cabundle": "true"},
	}}
}

func qeSMOService(namespace string) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name: qeMockSMODeployment, Namespace: namespace, Labels: qeSMOLabels(),
			Annotations: map[string]string{"service.beta.openshift.io/serving-cert-secret-name": "smo-tls"},
		},
		Spec: corev1.ServiceSpec{
			Selector: qeSMOLabels(),
			Ports: []corev1.ServicePort{{
				Name: "api", Port: qeSMOPort, Protocol: corev1.ProtocolTCP, TargetPort: intstr.FromString("https"),
			}},
		},
	}
}

func qeSMODeployment(namespace, image, smoURL string) *appsv1.Deployment {
	env := []corev1.EnvVar{
		{Name: "LISTEN_ADDRESS", Value: fmt.Sprintf("0.0.0.0:%d", qeSMOPort)},
		{Name: "SMO_URL", Value: smoURL},
		{Name: "TLS_CERT_FILE", Value: "/secrets/tls/tls.crt"},
		{Name: "TLS_KEY_FILE", Value: "/secrets/tls/tls.key"},
		{Name: "TLS_CA_BUNDLE", Value: "/secrets/ca/ca-bundle.crt"},
		// O2 IMS sends no credentials when the Inventory has no smo.oauth,
		// so the mock must not require any.
		{Name: "USE_KUBERNETES_AUTH", Value: "false"},
	}
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: qeMockSMODeployment, Namespace: namespace, Labels: qeSMOLabels()},
		Spec: appsv1.DeploymentSpec{
			Replicas: pointer[int32](1),
			Selector: &metav1.LabelSelector{MatchLabels: qeSMOLabels()},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: qeSMOLabels()},
				Spec: corev1.PodSpec{
					ServiceAccountName:            qeMockSMODeployment,
					SecurityContext:               &corev1.PodSecurityContext{RunAsNonRoot: pointer(true)},
					TerminationGracePeriodSeconds: pointer[int64](10),
					Containers: []corev1.Container{{
						Name:    qeMockSMODeployment,
						Image:   image,
						Command: []string{"/usr/bin/oran-mock-smo"},
						Env:     env,
						Ports:   []corev1.ContainerPort{{Name: "https", ContainerPort: qeSMOPort, Protocol: corev1.ProtocolTCP}},
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: pointer(false),
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
						VolumeMounts: []corev1.VolumeMount{
							{Name: "service-tls", MountPath: "/secrets/tls"},
							{Name: "ca-bundle", MountPath: "/secrets/ca"},
						},
					}},
					Volumes: []corev1.Volume{
						{Name: "service-tls", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "smo-tls"}}},
						{Name: "ca-bundle", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
							LocalObjectReference: corev1.LocalObjectReference{Name: "ca-bundle"},
						}}},
					},
				},
			},
		},
	}
}

// qeEnsure creates an object when get reports it missing, and otherwise
// leaves it alone.
func qeEnsure(res Result, dryRun bool, get, create func() error) (Result, error) {
	err := get()
	switch {
	case err == nil:
		res.Action = ActionUnchanged
		return res, nil
	case !apierrors.IsNotFound(err):
		return res, fmt.Errorf("reading %s %s: %w", res.Kind, res.Name, err)
	case dryRun:
		res.Action = ActionWouldCreate
		return res, nil
	}
	if err := create(); err != nil {
		return res, fmt.Errorf("creating %s %s: %w", res.Kind, res.Name, err)
	}
	res.Action = ActionCreated
	return res, nil
}

// typedClient is the part of a client-go typed client qeEnsureTyped uses.
type typedClient[T metav1.Object] interface {
	Get(ctx context.Context, name string, opts metav1.GetOptions) (T, error)
	Create(ctx context.Context, obj T, opts metav1.CreateOptions) (T, error)
}

// qeEnsureTyped creates obj with a typed client unless it exists, marked
// as created by QEInit.
func qeEnsureTyped[T metav1.Object](ctx context.Context, client typedClient[T], kind string, obj T, dryRun bool) (Result, error) {
	obj.SetLabels(qeOwned(obj.GetLabels()))
	return qeEnsure(Result{Kind: kind, Name: obj.GetName(), Namespace: obj.GetNamespace()}, dryRun,
		func() error { _, err := client.Get(ctx, obj.GetName(), metav1.GetOptions{}); return err },
		func() error { _, err := client.Create(ctx, obj, metav1.CreateOptions{}); return err })
}

func qeEnsureRoute(ctx context.Context, c *kube.Clients, namespace, host string, dryRun bool) (Result, error) {
	client := c.Dyn.Resource(kube.GVRRoute).Namespace(namespace)
	route := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "route.openshift.io/v1",
		"kind":       "Route",
		"metadata": map[string]any{
			"name": "oran-smo", "namespace": namespace,
			"labels": map[string]any{QEManagedByLabel: QEManagedBy},
		},
		"spec": map[string]any{
			"host": host,
			"to":   map[string]any{"kind": "Service", "name": qeMockSMODeployment},
			"port": map[string]any{"targetPort": "api"},
			// Reencrypt with the router's default certificate: the service
			// serving cert is trusted by the router, and nothing new has to
			// be trusted cluster-wide.
			"tls": map[string]any{"termination": "reencrypt", "insecureEdgeTerminationPolicy": "Redirect"},
		},
	}}
	res, err := qeEnsure(Result{Kind: "Route", Name: "oran-smo", Namespace: namespace}, dryRun,
		func() error { _, err := client.Get(ctx, "oran-smo", metav1.GetOptions{}); return err },
		func() error { _, err := client.Create(ctx, route, metav1.CreateOptions{}); return err })
	res.Detail = host
	return res, err
}

// QETeardown removes the test client and the mock SMO that QEInit deployed,
// and the SMO registration. It only removes what QEInit marked as its own:
// objects with the QEManagedByLabel label, and an Inventory registration
// recorded in the QERegisteredAnnotation annotation. Force also removes
// unmarked ones, for hubs set up before the marks, except for the test
// client, which QEInit has always marked. The cloudID and the v1
// ClusterTemplate, with any namespaces created for it, are kept: removing a
// cloudID changes the O-Cloud's global ID, and the template may be in use.
func QETeardown(ctx context.Context, c *kube.Clients, opts QEInitOptions) ([]Result, error) {
	opts = opts.withDefaults(ctx, c)
	inventory, err := FindInventory(ctx, c.Dyn, opts.OCMNamespace, "")
	if err != nil {
		return nil, err
	}
	invRes, err := qeTeardownRegistration(ctx, c, inventory, opts)
	results := []Result{invRes}
	if err != nil {
		return results, err
	}

	none := metav1.DeleteOptions{}
	kube := c.Kube
	type deletion struct {
		res    Result
		get    func() (metav1.Object, error)
		delete func() error
		// markedOnly ignores Force, for objects QEInit has marked since it
		// first created them: an unmarked one is someone else's.
		markedOnly bool
	}
	var deletions []deletion
	// The CA bundle goes only when the Inventory no longer names it.
	unregistered := invRes.Action == ActionUpdated || invRes.Action == ActionWouldUpdate
	if bundle := str(inventory, "spec", "caBundleName"); bundle == "" || (bundle == QESMOCABundle && unregistered) {
		deletions = append(deletions, deletion{Result{Kind: "ConfigMap", Name: QESMOCABundle, Namespace: opts.OCMNamespace},
			func() (metav1.Object, error) {
				return kube.CoreV1().ConfigMaps(opts.OCMNamespace).Get(ctx, QESMOCABundle, metav1.GetOptions{})
			},
			func() error { return kube.CoreV1().ConfigMaps(opts.OCMNamespace).Delete(ctx, QESMOCABundle, none) }, false})
	}
	testClientBinding := qeTestClientBinding(opts.OCMNamespace, opts.TestClient).Name
	deletions = append(deletions,
		deletion{Result{Kind: "ClusterRoleBinding", Name: testClientBinding},
			func() (metav1.Object, error) {
				return kube.RbacV1().ClusterRoleBindings().Get(ctx, testClientBinding, metav1.GetOptions{})
			},
			func() error { return kube.RbacV1().ClusterRoleBindings().Delete(ctx, testClientBinding, none) }, true},
		deletion{Result{Kind: "ServiceAccount", Name: opts.TestClient, Namespace: opts.OCMNamespace},
			func() (metav1.Object, error) {
				return kube.CoreV1().ServiceAccounts(opts.OCMNamespace).Get(ctx, opts.TestClient, metav1.GetOptions{})
			},
			func() error {
				return kube.CoreV1().ServiceAccounts(opts.OCMNamespace).Delete(ctx, opts.TestClient, none)
			}, true})
	for _, b := range qeSMOClusterRoleBindings(opts.SMONamespace) {
		deletions = append(deletions, deletion{Result{Kind: "ClusterRoleBinding", Name: b.Name},
			func() (metav1.Object, error) {
				return kube.RbacV1().ClusterRoleBindings().Get(ctx, b.Name, metav1.GetOptions{})
			},
			func() error { return kube.RbacV1().ClusterRoleBindings().Delete(ctx, b.Name, none) }, false})
	}
	for _, r := range qeSMOClusterRoles() {
		deletions = append(deletions, deletion{Result{Kind: "ClusterRole", Name: r.Name},
			func() (metav1.Object, error) {
				return kube.RbacV1().ClusterRoles().Get(ctx, r.Name, metav1.GetOptions{})
			},
			func() error { return kube.RbacV1().ClusterRoles().Delete(ctx, r.Name, none) }, false})
	}
	deletions = append(deletions, deletion{Result{Kind: "Namespace", Name: opts.SMONamespace, Namespace: opts.SMONamespace},
		func() (metav1.Object, error) {
			return kube.CoreV1().Namespaces().Get(ctx, opts.SMONamespace, metav1.GetOptions{})
		},
		func() error { return kube.CoreV1().Namespaces().Delete(ctx, opts.SMONamespace, none) }, false})

	for _, d := range deletions {
		res := d.res
		obj, err := d.get()
		switch {
		case apierrors.IsNotFound(err):
			res.Action = ActionNotFound
		case err != nil:
			return append(results, res), fmt.Errorf("reading %s %s: %w", res.Kind, res.Name, err)
		case d.markedOnly && !qeIsOwned(obj.GetLabels()):
			res.Action, res.Detail = ActionSkipped, "not created by qe init (no "+QEManagedByLabel+"="+QEManagedBy+" label)"
		case !opts.Force && !qeIsOwned(obj.GetLabels()):
			res.Action, res.Detail = ActionSkipped, "not created by qe init (no "+QEManagedByLabel+"="+QEManagedBy+" label); pass --force to delete it"
		case opts.DryRun:
			res.Action = ActionWouldDelete
		default:
			if err := d.delete(); err != nil && !apierrors.IsNotFound(err) {
				return append(results, res), fmt.Errorf("deleting %s %s: %w", res.Kind, res.Name, err)
			}
			res.Action = ActionDeleted
		}
		results = append(results, res)
	}
	return append(results,
		Result{Kind: "Inventory", Name: inventory.GetName(), Namespace: opts.OCMNamespace, Action: ActionSkipped, Detail: "cloudID kept"},
		Result{Kind: "ClusterTemplate", Action: ActionSkipped, Detail: "the v1 template is kept"},
	), nil
}

// qeTeardownRegistration unregisters the mock SMO from the Inventory when
// QEInit registered it, and waits for O-Cloud Manager to notice, so a later
// QEInit registers again.
func qeTeardownRegistration(ctx context.Context, c *kube.Clients, inventory *unstructured.Unstructured, opts QEInitOptions) (Result, error) {
	res := inventoryResult(inventory)
	smoURL := QESMOURL(ctx, c, opts.SMOSubdomain)
	current := str(inventory, "spec", "smo", "url")
	marked := inventory.GetAnnotations()[QERegisteredAnnotation] == current
	switch {
	case current == "":
		res.Action, res.Detail = ActionUnchanged, "no SMO registered"
		return res, nil
	case current != smoURL:
		res.Action, res.Detail = ActionSkipped, "registers "+current+", not the mock SMO; not changed"
		return res, nil
	case !marked && !opts.Force:
		res.Action, res.Detail = ActionSkipped, "registration of "+current+" not made by qe init (no "+QERegisteredAnnotation+" annotation); pass --force to remove it"
		return res, nil
	}
	spec := map[string]any{"smo": nil}
	res.Detail = "unregister SMO " + current
	if str(inventory, "spec", "caBundleName") == QESMOCABundle {
		spec["caBundleName"] = nil
		res.Detail += ", unset caBundleName " + QESMOCABundle
	}
	if opts.DryRun {
		res.Action = ActionWouldUpdate
		return res, nil
	}
	patch := map[string]any{
		"metadata": map[string]any{"annotations": map[string]any{QERegisteredAnnotation: nil}},
		"spec":     spec,
	}
	if err := patchInventoryBody(ctx, c, inventory, patch); err != nil {
		return res, err
	}
	res.Action = ActionUpdated
	// Until O-Cloud Manager reports the SMO gone, its condition stays True,
	// and a later `qe init` would not register again.
	if err := qeWaitSMOStatus(ctx, c.Dyn, opts.OCMNamespace, inventory.GetName(), "False", qeSMOConditionWait); err != nil {
		res.Detail += "; " + err.Error() + ": a later qe init re-registers"
	}
	return res, nil
}

// qeSMOConditionWait bounds how long teardown and re-registration wait for
// O-Cloud Manager to notice the SMO configuration changed. A variable so
// tests can shorten it.
var qeSMOConditionWait = 3 * time.Minute

// qeWaitDeploymentReady waits until the mock SMO Deployment has a ready
// replica.
func qeWaitDeploymentReady(ctx context.Context, c *kube.Clients, namespace string, timeout time.Duration) error {
	name := qeMockSMODeployment
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return poll(ctx, 2*time.Second, "deployment "+namespace+"/"+name+" to be ready", func() (bool, error) {
		d, err := c.Kube.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, fmt.Errorf("reading deployment %s/%s: %w", namespace, name, err)
		}
		return d.Status.ReadyReplicas > 0, nil
	})
}

// qeWaitNamespaceGone waits while namespace is terminating, such as right
// after QETeardown, since nothing can be created in it until it is gone.
func qeWaitNamespaceGone(ctx context.Context, c *kube.Clients, namespace string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return poll(ctx, 2*time.Second, "namespace "+namespace+" to finish terminating", func() (bool, error) {
		ns, err := c.Kube.CoreV1().Namespaces().Get(ctx, namespace, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			return true, nil
		case err != nil:
			return false, fmt.Errorf("reading namespace %s: %w", namespace, err)
		}
		return ns.DeletionTimestamp == nil, nil
	})
}

// qeSMOCondition is the Inventory's SmoRegistrationCompleted status and
// message, empty when the condition is missing.
func qeSMOCondition(inventory *unstructured.Unstructured) (status, message string) {
	if cond := findCondition(inventory, qeSMORegistered); cond != nil {
		status, _ = cond["status"].(string)
		message, _ = cond["message"].(string)
	}
	return status, message
}

// qeWaitSMOStatus waits until the Inventory's SmoRegistrationCompleted
// condition has the given status.
func qeWaitSMOStatus(ctx context.Context, dyn dynamic.Interface, namespace, name, status string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return poll(ctx, 2*time.Second, qeSMORegistered+" to become "+status, func() (bool, error) {
		inventory, err := FindInventory(ctx, dyn, namespace, name)
		if err != nil {
			return false, err
		}
		got, _ := qeSMOCondition(inventory)
		return got == status, nil
	})
}

// QEWaitSMORegistered waits until the Inventory reports SmoRegistrationCompleted
// for smoURL. The condition keeps its old value until O-Cloud Manager
// reconciles the change, so a True left from another SMO does not count.
func QEWaitSMORegistered(ctx context.Context, dyn dynamic.Interface, namespace, smoURL string, interval, timeout time.Duration, report func(string)) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	last := ""
	err := poll(ctx, interval, "SMO "+smoURL+" to be registered", func() (bool, error) {
		inventory, err := FindInventory(ctx, dyn, namespace, "")
		if err != nil {
			return false, err
		}
		status, message := qeSMOCondition(inventory)
		if line := status + ": " + message; line != last {
			report(line)
			last = line
		}
		return status == "True" && str(inventory, "spec", "smo", "url") == smoURL &&
			(message == "" || strings.Contains(message, smoURL)), nil
	})
	if err != nil {
		return fmt.Errorf("SMO %s not registered: %w", smoURL, err)
	}
	return nil
}

// QESMOURL is the URL QEInit registers for the mock SMO.
func QESMOURL(ctx context.Context, c *kube.Clients, subdomain string) string {
	if subdomain == "" {
		subdomain = QEDefaultSMOSubdomain
	}
	return "https://" + subdomain + "." + AppsDomain(ctx, c)
}
