package ocloud

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/o2"
)

// QE suite defaults. They match the O-RAN suite in rh-ecosystem-edge/eco-gotests
// (tests/cnf/ran/oran).
const (
	QEDefaultSMONamespace = "oran-smo"
	QEDefaultTestClient   = "test-client"
	qeMockSMODeployment   = "oran-smo-server"
	qeAgentTemplateLabel  = "clustertemplates.clcm.openshift.io/templateId"
	qeTemplateValidated   = "ClusterTemplateValidated"
	qeSMORegistered       = "SmoRegistrationCompleted"
	qeValidTemplate       = "v1"
)

// QEProvisionTemplateVersions are the ClusterTemplate versions the suite's
// provisioning and day-2 specs ask for, besides the valid template v1.
var QEProvisionTemplateVersions = []string{
	"v7", "v8", "v9", "v10", "v11", "v12", "v14", "v15", "v16", "v17", "v18", "v19", "v20",
}

// QEO2 is the part of the O2 IMS client the precheck uses.
type QEO2 interface {
	ClusterResourceTypes(ctx context.Context) ([]o2.ClusterResourceType, error)
	ClusterResources(ctx context.Context) ([]o2.ClusterResource, error)
}

// QEOptions configures QEPrecheck.
type QEOptions struct {
	// OCMNamespace is where O-Cloud Manager runs; detected when empty.
	OCMNamespace string
	// TemplateName and TemplateAffix select the ClusterTemplate family
	// <name>.<affix>-vN in namespace <name>-<affix>. Inferred when empty.
	TemplateName  string
	TemplateAffix string
	// SMONamespace is where the mock SMO runs; QEDefaultSMONamespace when empty.
	SMONamespace string
	// TestClient is the service account the suite's token mode uses, in the
	// O-Cloud Manager namespace; QEDefaultTestClient when empty.
	TestClient string
	// O2 is a client authenticated as the test client. Nil skips the API
	// checks, and O2Skipped says why.
	O2        QEO2
	O2Skipped string
	// Spoke reports the spoke's server version. Nil skips the spoke check.
	Spoke func(ctx context.Context) (string, error)
}

// QEEnv is what the precheck learned that the suite takes as input.
type QEEnv struct {
	AppsDomain    string `json:"appsDomain,omitempty" yaml:"appsDomain,omitempty"`
	OCMNamespace  string `json:"ocmNamespace,omitempty" yaml:"ocmNamespace,omitempty"`
	TemplateName  string `json:"templateName,omitempty" yaml:"templateName,omitempty"`
	TemplateAffix string `json:"templateAffix,omitempty" yaml:"templateAffix,omitempty"`
	SMONamespace  string `json:"smoNamespace,omitempty" yaml:"smoNamespace,omitempty"`
	SMOSubdomain  string `json:"smoSubdomain,omitempty" yaml:"smoSubdomain,omitempty"`
	TestClient    string `json:"testClient,omitempty" yaml:"testClient,omitempty"`
}

// QEResult is the precheck report.
type QEResult struct {
	Checks []Check `json:"checks" yaml:"checks"`
	Env    QEEnv   `json:"env" yaml:"env"`
}

// QEPrecheck checks a hub for what the eco-gotests O-RAN suite needs. Each
// failing check names the specs it breaks and how to fix it. It only reads.
func QEPrecheck(ctx context.Context, c *kube.Clients, opts QEOptions) QEResult {
	comp, _ := DetectOCM(ctx, c.Dyn)
	if opts.OCMNamespace == "" {
		opts.OCMNamespace = comp.Namespace
	}
	if opts.SMONamespace == "" {
		opts.SMONamespace = QEDefaultSMONamespace
	}
	if opts.TestClient == "" {
		opts.TestClient = QEDefaultTestClient
	}
	env := QEEnv{OCMNamespace: opts.OCMNamespace, SMONamespace: opts.SMONamespace, TestClient: opts.TestClient}
	env.AppsDomain = AppsDomain(ctx, c)

	var checks []Check
	if comp.Found {
		checks = append(checks, ok("O-Cloud Manager", fmt.Sprintf("%s in %s", comp.Version, comp.Namespace)))
		checks = append(checks, checkOperands(c, opts.OCMNamespace))
	} else {
		checks = append(checks, fail("O-Cloud Manager", "no O-Cloud Manager CSV found: every spec needs it"))
	}
	checks = append(checks, qeCheckTestClient(ctx, c, opts.OCMNamespace, opts.TestClient))

	inventory, invErr := FindInventory(ctx, c.Dyn, opts.OCMNamespace, "")
	if invErr != nil {
		checks = append(checks, fail("Inventory", invErr.Error()))
	} else {
		checks = append(checks, qeCheckCloudID(inventory), qeCheckSMORegistration(inventory))
	}
	var smoURL string
	if inventory != nil {
		smoURL = str(inventory, "spec", "smo", "url")
	}
	env.SMOSubdomain = smoSubdomain(smoURL, env.AppsDomain)
	checks = append(checks, qeCheckMockSMO(ctx, c, opts.SMONamespace, smoURL)...)
	checks = append(checks, qeCheckKeycloak(ctx, c))

	tmplChecks, name, affix := qeCheckTemplates(ctx, c, opts.TemplateName, opts.TemplateAffix)
	checks = append(checks, tmplChecks...)
	env.TemplateName, env.TemplateAffix = name, affix

	checks = append(checks, qeCheckAgents(ctx, c))
	checks = append(checks, qeCheckO2(ctx, opts)...)
	checks = append(checks, qeCheckSpoke(ctx, opts.Spoke))
	return QEResult{Checks: checks, Env: env}
}

// AppsDomain is the cluster's default ingress domain, such as
// apps.hub.example.com, or empty when it cannot be read.
func AppsDomain(ctx context.Context, c *kube.Clients) string {
	u, err := c.Dyn.Resource(kube.GVRIngressConfig).Get(ctx, "cluster", metav1.GetOptions{})
	if err != nil {
		return ""
	}
	return str(u, "spec", "domain")
}

// smoSubdomain is the SMO host's part in front of the apps domain, which is
// what the suite's ECO_CNF_RAN_MOCK_SMO_SUBDOMAIN wants.
func smoSubdomain(smoURL, appsDomain string) string {
	host := urlHost(smoURL)
	if host == "" || appsDomain == "" {
		return ""
	}
	sub, found := strings.CutSuffix(host, "."+appsDomain)
	if !found {
		return ""
	}
	return sub
}

func urlHost(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func qeCheckTestClient(ctx context.Context, c *kube.Clients, namespace, name string) Check {
	what := "test client " + namespace + "/" + name
	_, err := c.Kube.CoreV1().ServiceAccounts(namespace).Get(ctx, name, metav1.GetOptions{})
	switch {
	case err == nil:
		return ok(what, "the suite's token mode can mint ECO_CNF_RAN_O2IMS_TOKEN from it")
	case apierrors.IsNotFound(err):
		return fail(what, "not found: token mode has no service account to mint ECO_CNF_RAN_O2IMS_TOKEN from")
	default:
		return fail(what, err.Error())
	}
}

func qeCheckCloudID(inventory *unstructured.Unstructured) Check {
	const what = "Inventory cloudID"
	if id := str(inventory, "spec", "cloudID"); id != "" {
		return ok(what, id)
	}
	return fail(what, fmt.Sprintf("spec.cloudID is empty, so globalCloudId is the nil UUID and 89890 fails; "+
		"set it with: oc patch inventory %s -n %s --type merge -p '{\"spec\":{\"cloudID\":\"'$(uuidgen)'\"}}'",
		inventory.GetName(), inventory.GetNamespace()))
}

func qeCheckSMORegistration(inventory *unstructured.Unstructured) Check {
	const what = "SMO registration"
	smoURL := str(inventory, "spec", "smo", "url")
	if smoURL == "" {
		return fail(what, "spec.smo.url is empty: O2 IMS rejects every subscription callback with "+
			"400 callback URL validation failed, so 89880-89883, 89886, 89900, 89901 and the alarms specs fail")
	}
	cond := findCondition(inventory, qeSMORegistered)
	if cond == nil {
		return fail(what, fmt.Sprintf("%s has no %s condition yet", smoURL, qeSMORegistered))
	}
	if status, _ := cond["status"].(string); status != "True" {
		message, _ := cond["message"].(string)
		return fail(what, fmt.Sprintf("%s not registered: %s", smoURL, message))
	}
	return ok(what, smoURL)
}

func qeCheckMockSMO(ctx context.Context, c *kube.Clients, namespace, smoURL string) []Check {
	what := "mock SMO " + namespace + "/" + qeMockSMODeployment
	deploy, err := c.Kube.AppsV1().Deployments(namespace).Get(ctx, qeMockSMODeployment, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return []Check{fail(what, "not deployed: the notification and alarms specs read its logs "+
			"(the eco-ci-cd role oran_setup_mtls_oauth deploys it)")}
	}
	if err != nil {
		return []Check{fail(what, err.Error())}
	}
	if !deploymentAvailable(deploy) {
		return []Check{fail(what, fmt.Sprintf("not available: %d/%d replicas ready",
			deploy.Status.ReadyReplicas, deploy.Status.Replicas))}
	}
	checks := []Check{ok(what, "available")}

	host := urlHost(smoURL)
	if host == "" {
		return checks
	}
	hosts := qeExposedHosts(ctx, c, namespace)
	const hostWhat = "mock SMO host"
	if len(hosts) == 0 {
		return append(checks, warn(hostWhat, "no Ingress or Route in "+namespace+" to compare with "+host))
	}
	for _, h := range hosts {
		if h == host {
			return append(checks, ok(hostWhat, host+" matches the Inventory's SMO URL"))
		}
	}
	return append(checks, fail(hostWhat, fmt.Sprintf("%s exposes %s, but the Inventory registers %s: "+
		"callbacks to the mock SMO fail validation", namespace, strings.Join(hosts, ", "), host)))
}

func deploymentAvailable(d *appsv1.Deployment) bool {
	for _, cond := range d.Status.Conditions {
		if cond.Type == appsv1.DeploymentAvailable {
			return cond.Status == corev1.ConditionTrue
		}
	}
	return false
}

// qeExposedHosts lists the hosts of the Ingresses and Routes in a namespace.
func qeExposedHosts(ctx context.Context, c *kube.Clients, namespace string) []string {
	seen := map[string]bool{}
	if ingresses, err := c.Kube.NetworkingV1().Ingresses(namespace).List(ctx, metav1.ListOptions{}); err == nil {
		for _, ing := range ingresses.Items {
			for _, rule := range ing.Spec.Rules {
				if rule.Host != "" {
					seen[rule.Host] = true
				}
			}
		}
	}
	if routes, err := c.Dyn.Resource(kube.GVRRoute).Namespace(namespace).List(ctx, metav1.ListOptions{}); err == nil {
		for i := range routes.Items {
			if h := str(&routes.Items[i], "spec", "host"); h != "" {
				seen[h] = true
			}
		}
	}
	hosts := make([]string, 0, len(seen))
	for h := range seen {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	return hosts
}

func qeCheckKeycloak(ctx context.Context, c *kube.Clients) Check {
	const what = "Keycloak realm"
	imports, err := c.Dyn.Resource(kube.GVRKeycloakRealmImport).List(ctx, metav1.ListOptions{})
	if err != nil {
		return warn(what, "Red Hat build of Keycloak not installed: use token mode; OAuth mode and 89915 are skipped")
	}
	var done []string
	for i := range imports.Items {
		if conditionStatus(&imports.Items[i], "Done") == "True" {
			done = append(done, imports.Items[i].GetNamespace()+"/"+imports.Items[i].GetName())
		}
	}
	if len(done) == 0 {
		return warn(what, "no realm import has finished: use token mode; OAuth mode and 89915 are skipped")
	}
	sort.Strings(done)
	return ok(what, "imported: "+strings.Join(done, ", "))
}

// qeTemplate is one ClusterTemplate as the suite addresses it.
type qeTemplate struct {
	name, affix, version string
	validated            bool
}

func qeCheckTemplates(ctx context.Context, c *kube.Clients, name, affix string) ([]Check, string, string) {
	const what = "ClusterTemplate family"
	list, err := c.Dyn.Resource(kube.GVRClusterTemplate).List(ctx, metav1.ListOptions{})
	if err != nil {
		return []Check{fail(what, err.Error())}, name, affix
	}
	var templates []qeTemplate
	families := map[string]bool{}
	for i := range list.Items {
		t := &list.Items[i]
		base := str(t, "spec", "name")
		ns := t.GetNamespace()
		famAffix, found := strings.CutPrefix(ns, base+"-")
		if base == "" || !found {
			continue
		}
		version, found := strings.CutPrefix(str(t, "spec", "version"), famAffix+"-")
		if !found {
			continue
		}
		templates = append(templates, qeTemplate{name: base, affix: famAffix, version: version,
			validated: conditionStatus(t, qeTemplateValidated) == "True"})
		if (name == "" || name == base) && (affix == "" || affix == famAffix) {
			families[base+"/"+famAffix] = true
		}
	}
	if name == "" || affix == "" {
		switch len(families) {
		case 0:
			return []Check{fail(what, "no ClusterTemplate named <name>.<affix>-<version> in namespace <name>-<affix>; "+
				"template-inventory and provisioning specs need one")}, name, affix
		case 1:
			for f := range families {
				name, affix, _ = strings.Cut(f, "/")
			}
		default:
			names := make([]string, 0, len(families))
			for f := range families {
				names = append(names, f)
			}
			sort.Strings(names)
			return []Check{warn(what, "several families ("+strings.Join(names, ", ")+"): pass --template and --affix")},
				name, affix
		}
	}

	versions := map[string]bool{}
	for _, t := range templates {
		if t.name == name && t.affix == affix {
			versions[t.version] = t.validated
		}
	}
	full := func(v string) string { return fmt.Sprintf("%s.%s-%s", name, affix, v) }
	var checks []Check
	validated, found := versions[qeValidTemplate]
	switch {
	case !found:
		checks = append(checks, fail("ClusterTemplate "+full(qeValidTemplate), fmt.Sprintf(
			"missing from %s-%s: 82941, 82942 and the provisioning specs pull it", name, affix)))
	case !validated:
		checks = append(checks, fail("ClusterTemplate "+full(qeValidTemplate), qeTemplateValidated+" is not True"))
	default:
		checks = append(checks, ok("ClusterTemplate "+full(qeValidTemplate), "validated"))
	}
	var missing []string
	for _, v := range QEProvisionTemplateVersions {
		if _, found := versions[v]; !found {
			missing = append(missing, v)
		}
	}
	if len(missing) > 0 {
		checks = append(checks, warn("provisioning templates", fmt.Sprintf(
			"missing %s: only needed for the provision, post-provision and metal3-day2 labels",
			strings.Join(missing, ", "))))
	} else {
		checks = append(checks, ok("provisioning templates", "all present"))
	}
	return checks, name, affix
}

func qeCheckAgents(ctx context.Context, c *kube.Clients) Check {
	const what = "ORAN-eligible Agents"
	agents, err := c.Dyn.Resource(kube.GVRAgent).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fail(what, err.Error())
	}
	eligible := 0
	for i := range agents.Items {
		a := &agents.Items[i]
		if _, labeled := a.GetLabels()[qeAgentTemplateLabel]; labeled && conditionStatus(a, "Installed") == "True" {
			eligible++
		}
	}
	if eligible == 0 {
		return fail(what, "none: an installed Agent from a ClusterTemplate is needed by the cluster-api specs")
	}
	return ok(what, fmt.Sprintf("%d installed from a ClusterTemplate", eligible))
}

func qeCheckO2(ctx context.Context, opts QEOptions) []Check {
	const what = "O2 IMS API"
	if opts.O2 == nil {
		return []Check{warn(what, "not checked: "+opts.O2Skipped)}
	}
	types, err := opts.O2.ClusterResourceTypes(ctx)
	if err != nil {
		return []Check{fail(what, err.Error())}
	}
	resources, err := opts.O2.ClusterResources(ctx)
	if err != nil {
		return []Check{fail(what, err.Error())}
	}
	checks := []Check{ok(what, "reachable as the test client")}
	used := map[string]bool{}
	for _, r := range resources {
		used[r.ClusterResourceTypeID] = true
	}
	var orphaned []string
	for _, t := range types {
		if !used[t.ClusterResourceTypeID] {
			orphaned = append(orphaned, t.Name)
		}
	}
	if len(orphaned) > 0 {
		checks = append(checks, warn("ClusterResourceTypes", fmt.Sprintf(
			"no ClusterResource uses %s: 89876 and 89877 fail on eco-gotests versions that do not ignore them",
			strings.Join(orphaned, ", "))))
	} else {
		checks = append(checks, ok("ClusterResourceTypes", fmt.Sprintf("%d, all in use", len(types))))
	}
	return checks
}

func qeCheckSpoke(ctx context.Context, spoke func(context.Context) (string, error)) Check {
	const what = "spoke cluster"
	if spoke == nil {
		return warn(what, "not checked: pass --spoke-kubeconfig (the suite's KUBECONFIG)")
	}
	v, err := spoke(ctx)
	if err != nil {
		return fail(what, err.Error())
	}
	return ok(what, "reachable, Kubernetes "+v)
}
