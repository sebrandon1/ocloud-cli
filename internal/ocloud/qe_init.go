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
	// first validated one of the family when empty.
	FromTemplate string
	// SMONamespace, SMOImage and SMOSubdomain place the mock SMO.
	SMONamespace string
	SMOImage     string
	SMOSubdomain string
	// Skip steps.
	SkipCloudID, SkipTemplate, SkipSMO bool
	// Profile is the O-Cloud Manager release profile, for copying templates.
	Profile version.Profile
	DryRun  bool
}

// QEInit prepares a hub for the eco-gotests O-RAN suite: it sets the
// Inventory cloudID, adds the <name>.<affix>-v1 ClusterTemplate, deploys a
// mock SMO and registers it in the Inventory. Each step only adds what is
// missing and never replaces what someone else configured; those cases are
// reported as skipped with the reason. The mock SMO accepts unauthenticated
// calls, so no Keycloak is needed, and its route uses the router's default
// certificate, so no cluster-wide CA or Proxy change is made.
func QEInit(ctx context.Context, c *kube.Clients, opts QEInitOptions) ([]Result, error) {
	if opts.OCMNamespace == "" {
		opts.OCMNamespace = OCMNamespace(ctx, c.Dyn)
	}
	if opts.SMONamespace == "" {
		opts.SMONamespace = QEDefaultSMONamespace
	}
	if opts.SMOImage == "" {
		opts.SMOImage = QEDefaultSMOImage
	}
	if opts.SMOSubdomain == "" {
		opts.SMOSubdomain = QEDefaultSMOSubdomain
	}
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

func inventoryResult(inventory *unstructured.Unstructured) Result {
	return Result{Kind: "Inventory", Name: inventory.GetName(), Namespace: inventory.GetNamespace()}
}

func patchInventory(ctx context.Context, c *kube.Clients, inventory *unstructured.Unstructured, spec map[string]any) error {
	body, err := json.Marshal(map[string]any{"spec": spec})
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
		res.Action = "would update"
		return res, nil
	}
	if err := patchInventory(ctx, c, inventory, map[string]any{"cloudID": id}); err != nil {
		return res, err
	}
	res.Action = ActionUpdated
	return res, nil
}

func qeInitTemplate(ctx context.Context, c *kube.Clients, opts QEInitOptions) ([]Result, error) {
	family, err := qeFindFamily(ctx, c, opts.TemplateName, opts.TemplateAffix)
	if err != nil {
		return []Result{{Kind: "ClusterTemplate", Action: ActionSkipped, Detail: err.Error()}}, nil
	}
	target := family.full(qeValidTemplate)
	res := Result{Kind: "ClusterTemplate", Name: target, Namespace: family.namespace}
	if _, found := family.versions[qeValidTemplate]; found {
		res.Action = ActionUnchanged
		return []Result{res}, nil
	}
	source := opts.FromTemplate
	if source == "" {
		if source = family.firstValidated(); source == "" {
			res.Action, res.Detail = ActionSkipped, "no validated template in "+family.namespace+" to copy; pass --from-template"
			return []Result{res}, nil
		}
	}
	src, err := GetTemplate(ctx, c.Dyn, family.namespace, source)
	if err != nil {
		return []Result{res}, err
	}
	if src.GetAnnotations()[qeArgoTrackingAnnotation] != "" || src.GetLabels()[qeArgoInstanceLabel] != "" {
		res.Action, res.Detail = ActionSkipped, source+" is managed by Argo CD, which would prune a copy: add "+target+" to Git"
		return []Result{res}, nil
	}
	return BumpTemplate(ctx, c, family.namespace, source,
		BumpOptions{Version: family.affix + "-" + qeValidTemplate, DryRun: opts.DryRun}, opts.Profile)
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
	if _, err := c.Kube.AppsV1().Deployments(opts.SMONamespace).Get(ctx, qeMockSMODeployment, metav1.GetOptions{}); err == nil {
		deployRes.Action, deployRes.Detail = ActionSkipped, "already deployed; not changed"
		res, err := qeInitRegistration(ctx, c, opts, smoURL)
		return append([]Result{deployRes}, res...), err
	} else if !apierrors.IsNotFound(err) {
		return []Result{deployRes}, fmt.Errorf("reading the mock SMO: %w", err)
	}

	var results []Result
	steps := []func() (Result, error){
		func() (Result, error) { return ensureNamespace(ctx, c, opts.SMONamespace, opts.DryRun) },
	}
	for _, sa := range []string{qeMockSMODeployment, qeSMOTestClient} {
		steps = append(steps, func() (Result, error) { return qeEnsureServiceAccount(ctx, c, opts.SMONamespace, sa, opts.DryRun) })
	}
	for _, role := range qeSMOClusterRoles() {
		steps = append(steps, func() (Result, error) { return qeEnsureClusterRole(ctx, c, role, opts.DryRun) })
	}
	for _, binding := range qeSMOClusterRoleBindings(opts.SMONamespace) {
		steps = append(steps, func() (Result, error) { return qeEnsureClusterRoleBinding(ctx, c, binding, opts.DryRun) })
	}
	steps = append(steps,
		func() (Result, error) {
			return qeEnsureConfigMap(ctx, c, qeSMOTrustBundle(opts.SMONamespace), opts.DryRun)
		},
		func() (Result, error) { return qeEnsureService(ctx, c, qeSMOService(opts.SMONamespace), opts.DryRun) },
		func() (Result, error) {
			return qeEnsureDeployment(ctx, c, qeSMODeployment(opts.SMONamespace, opts.SMOImage, smoURL), opts.DryRun)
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
		res.Action, res.Detail = ActionUnchanged, "registration pending; O-Cloud Manager will register with the new mock SMO"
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
		ca, err := c.Kube.CoreV1().ConfigMaps(qeRouterCANamespace).Get(ctx, qeRouterCAConfigMap, metav1.GetOptions{})
		if err != nil || ca.Data[qeCABundleKey] == "" {
			return nil, fmt.Errorf("reading the router CA from %s/%s: %w", qeRouterCANamespace, qeRouterCAConfigMap, err)
		}
		cm := &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{Name: QESMOCABundle, Namespace: opts.OCMNamespace},
			Data:       map[string]string{qeCABundleKey: ca.Data[qeCABundleKey]},
		}
		res, err := qeEnsureConfigMap(ctx, c, cm, opts.DryRun)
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
		invRes.Action = "would update"
		return append(results, invRes), nil
	}
	if err := patchInventory(ctx, c, inventory, spec); err != nil {
		return append(results, invRes), err
	}
	invRes.Action = ActionUpdated
	return append(results, invRes), nil
}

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
		bind("oran-smo-server-rolebinding", "oran-o2ims-admin-role", qeMockSMODeployment),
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

func qeEnsureServiceAccount(ctx context.Context, c *kube.Clients, namespace, name string, dryRun bool) (Result, error) {
	client := c.Kube.CoreV1().ServiceAccounts(namespace)
	return qeEnsure(Result{Kind: "ServiceAccount", Name: name, Namespace: namespace}, dryRun,
		func() error { _, err := client.Get(ctx, name, metav1.GetOptions{}); return err },
		func() error {
			_, err := client.Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}}, metav1.CreateOptions{})
			return err
		})
}

func qeEnsureClusterRole(ctx context.Context, c *kube.Clients, role *rbacv1.ClusterRole, dryRun bool) (Result, error) {
	client := c.Kube.RbacV1().ClusterRoles()
	return qeEnsure(Result{Kind: "ClusterRole", Name: role.Name}, dryRun,
		func() error { _, err := client.Get(ctx, role.Name, metav1.GetOptions{}); return err },
		func() error { _, err := client.Create(ctx, role, metav1.CreateOptions{}); return err })
}

func qeEnsureClusterRoleBinding(ctx context.Context, c *kube.Clients, binding *rbacv1.ClusterRoleBinding, dryRun bool) (Result, error) {
	client := c.Kube.RbacV1().ClusterRoleBindings()
	return qeEnsure(Result{Kind: "ClusterRoleBinding", Name: binding.Name}, dryRun,
		func() error { _, err := client.Get(ctx, binding.Name, metav1.GetOptions{}); return err },
		func() error { _, err := client.Create(ctx, binding, metav1.CreateOptions{}); return err })
}

func qeEnsureConfigMap(ctx context.Context, c *kube.Clients, cm *corev1.ConfigMap, dryRun bool) (Result, error) {
	client := c.Kube.CoreV1().ConfigMaps(cm.Namespace)
	return qeEnsure(Result{Kind: "ConfigMap", Name: cm.Name, Namespace: cm.Namespace}, dryRun,
		func() error { _, err := client.Get(ctx, cm.Name, metav1.GetOptions{}); return err },
		func() error { _, err := client.Create(ctx, cm, metav1.CreateOptions{}); return err })
}

func qeEnsureService(ctx context.Context, c *kube.Clients, svc *corev1.Service, dryRun bool) (Result, error) {
	client := c.Kube.CoreV1().Services(svc.Namespace)
	return qeEnsure(Result{Kind: "Service", Name: svc.Name, Namespace: svc.Namespace}, dryRun,
		func() error { _, err := client.Get(ctx, svc.Name, metav1.GetOptions{}); return err },
		func() error { _, err := client.Create(ctx, svc, metav1.CreateOptions{}); return err })
}

func qeEnsureDeployment(ctx context.Context, c *kube.Clients, d *appsv1.Deployment, dryRun bool) (Result, error) {
	client := c.Kube.AppsV1().Deployments(d.Namespace)
	res, err := qeEnsure(Result{Kind: "Deployment", Name: d.Name, Namespace: d.Namespace}, dryRun,
		func() error { _, err := client.Get(ctx, d.Name, metav1.GetOptions{}); return err },
		func() error { _, err := client.Create(ctx, d, metav1.CreateOptions{}); return err })
	res.Detail = d.Spec.Template.Spec.Containers[0].Image
	return res, err
}

func qeEnsureRoute(ctx context.Context, c *kube.Clients, namespace, host string, dryRun bool) (Result, error) {
	client := c.Dyn.Resource(kube.GVRRoute).Namespace(namespace)
	route := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "route.openshift.io/v1",
		"kind":       "Route",
		"metadata":   map[string]any{"name": "oran-smo", "namespace": namespace},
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

// QETeardown removes the mock SMO that QEInit deploys and its registration.
// The Inventory is only changed when it still registers that mock SMO, and
// the CA bundle ConfigMap only when the Inventory still names it. The
// cloudID and the v1 ClusterTemplate are kept: removing a cloudID changes the
// O-Cloud's global ID, and the template may be in use.
func QETeardown(ctx context.Context, c *kube.Clients, opts QEInitOptions) ([]Result, error) {
	if opts.OCMNamespace == "" {
		opts.OCMNamespace = OCMNamespace(ctx, c.Dyn)
	}
	if opts.SMONamespace == "" {
		opts.SMONamespace = QEDefaultSMONamespace
	}
	if opts.SMOSubdomain == "" {
		opts.SMOSubdomain = QEDefaultSMOSubdomain
	}
	var results []Result
	inventory, err := FindInventory(ctx, c.Dyn, opts.OCMNamespace, "")
	if err != nil {
		return nil, err
	}
	invRes := inventoryResult(inventory)
	smoURL := "https://" + opts.SMOSubdomain + "." + AppsDomain(ctx, c)
	current := str(inventory, "spec", "smo", "url")
	ownBundle := str(inventory, "spec", "caBundleName") == QESMOCABundle
	switch {
	case current == "":
		invRes.Action, invRes.Detail = ActionUnchanged, "no SMO registered"
	case current != smoURL:
		invRes.Action, invRes.Detail = ActionSkipped, "registers "+current+", not the mock SMO; not changed"
		ownBundle = false
	default:
		spec := map[string]any{"smo": nil}
		invRes.Detail = "unregister SMO " + current
		if ownBundle {
			spec["caBundleName"] = nil
			invRes.Detail += ", unset caBundleName " + QESMOCABundle
		}
		if opts.DryRun {
			invRes.Action = "would update"
		} else if err := patchInventory(ctx, c, inventory, spec); err != nil {
			return []Result{invRes}, err
		} else {
			invRes.Action = ActionUpdated
			// Until O-Cloud Manager reports the SMO gone, its condition stays
			// True, and a later `qe init` would not register again.
			if err := qeWaitSMOStatus(ctx, c.Dyn, opts.OCMNamespace, inventory.GetName(), "False", qeSMOConditionWait); err != nil {
				invRes.Detail += "; " + err.Error() + ": a later qe init re-registers"
			}
		}
	}
	results = append(results, invRes)

	type deletion struct {
		res    Result
		delete func() error
	}
	none := metav1.DeleteOptions{}
	var deletions []deletion
	if ownBundle || str(inventory, "spec", "caBundleName") == "" {
		deletions = append(deletions, deletion{Result{Kind: "ConfigMap", Name: QESMOCABundle, Namespace: opts.OCMNamespace},
			func() error {
				return c.Kube.CoreV1().ConfigMaps(opts.OCMNamespace).Delete(ctx, QESMOCABundle, none)
			}})
	}
	for _, b := range qeSMOClusterRoleBindings(opts.SMONamespace) {
		deletions = append(deletions, deletion{Result{Kind: "ClusterRoleBinding", Name: b.Name},
			func() error { return c.Kube.RbacV1().ClusterRoleBindings().Delete(ctx, b.Name, none) }})
	}
	for _, r := range qeSMOClusterRoles() {
		deletions = append(deletions, deletion{Result{Kind: "ClusterRole", Name: r.Name},
			func() error { return c.Kube.RbacV1().ClusterRoles().Delete(ctx, r.Name, none) }})
	}
	deletions = append(deletions, deletion{Result{Kind: "Namespace", Name: opts.SMONamespace, Namespace: opts.SMONamespace},
		func() error { return c.Kube.CoreV1().Namespaces().Delete(ctx, opts.SMONamespace, none) }})

	for _, d := range deletions {
		res := d.res
		if opts.DryRun {
			res.Action = "would delete"
			results = append(results, res)
			continue
		}
		switch err := d.delete(); {
		case err == nil:
			res.Action = ActionDeleted
		case apierrors.IsNotFound(err):
			res.Action = ActionNotFound
		default:
			return append(results, res), fmt.Errorf("deleting %s %s: %w", res.Kind, res.Name, err)
		}
		results = append(results, res)
	}
	return append(results,
		Result{Kind: "Inventory", Name: inventory.GetName(), Namespace: opts.OCMNamespace, Action: ActionSkipped, Detail: "cloudID kept"},
		Result{Kind: "ClusterTemplate", Action: ActionSkipped, Detail: "the v1 template is kept"},
	), nil
}

// qeSMOConditionWait bounds how long teardown and re-registration wait for
// O-Cloud Manager to notice the SMO configuration changed. A variable so
// tests can shorten it.
var qeSMOConditionWait = 3 * time.Minute

// qeWaitSMOStatus waits until the Inventory's SmoRegistrationCompleted
// condition has the given status.
func qeWaitSMOStatus(ctx context.Context, dyn dynamic.Interface, namespace, name, status string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		inventory, err := FindInventory(ctx, dyn, namespace, name)
		if err != nil {
			return err
		}
		if conditionStatus(inventory, qeSMORegistered) == status {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s did not become %s within %s", qeSMORegistered, status, timeout)
		case <-time.After(2 * time.Second):
		}
	}
}

// QEWaitSMORegistered waits until the Inventory reports SmoRegistrationCompleted
// for smoURL. The condition keeps its old value until O-Cloud Manager
// reconciles the change, so a True left from another SMO does not count.
func QEWaitSMORegistered(ctx context.Context, dyn dynamic.Interface, namespace, smoURL string, interval, timeout time.Duration, report func(string)) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	last := ""
	for {
		inventory, err := FindInventory(ctx, dyn, namespace, "")
		if err != nil {
			return err
		}
		status, message := "", ""
		if cond := findCondition(inventory, qeSMORegistered); cond != nil {
			status, _ = cond["status"].(string)
			message, _ = cond["message"].(string)
		}
		if line := status + ": " + message; line != last {
			report(line)
			last = line
		}
		if status == "True" && str(inventory, "spec", "smo", "url") == smoURL &&
			(message == "" || strings.Contains(message, smoURL)) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("SMO %s not registered after %s: %s", smoURL, timeout, message)
		case <-time.After(interval):
		}
	}
}

// QESMOURL is the URL QEInit registers for the mock SMO.
func QESMOURL(ctx context.Context, c *kube.Clients, subdomain string) string {
	if subdomain == "" {
		subdomain = QEDefaultSMOSubdomain
	}
	return "https://" + subdomain + "." + AppsDomain(ctx, c)
}
