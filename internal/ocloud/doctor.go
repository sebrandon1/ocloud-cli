package ocloud

import (
	"context"
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

// RequiredCRDs are the groups O-Cloud Manager's controllers watch. A missing
// CRD crash-loops the manager when an informer cannot sync.
var RequiredCRDs = []schema.GroupVersion{
	{Group: "clcm.openshift.io", Version: "v1alpha1"},
	{Group: "ocloud.openshift.io", Version: "v1alpha1"},
	{Group: "metal3.io", Version: "v1alpha1"},
	{Group: "siteconfig.open-cluster-management.io", Version: "v1alpha1"},
	{Group: "agent-install.openshift.io", Version: "v1beta1"},
}

// DoctorOptions configures Doctor.
type DoctorOptions struct {
	// OCMNamespace is where O-Cloud Manager runs; detected when empty.
	OCMNamespace string
	// PullSecret is used to check that release images still exist; nil skips
	// that check.
	PullSecret []byte
	// Images checks pullability; defaults to RegistryImageChecker.
	Images ImageChecker
}

// Doctor runs the pre-flight checks for provisioning on this hub. Each
// failing check carries a one-line hint in Detail.
func Doctor(ctx context.Context, c *kube.Clients, opts DoctorOptions) []Check {
	if opts.Images == nil {
		opts.Images = RegistryImageChecker
	}
	comp, _ := DetectOCM(ctx, c.Dyn)
	if opts.OCMNamespace == "" {
		opts.OCMNamespace = comp.Namespace
	}
	var checks []Check
	checks = append(checks, checkProfile(comp))
	checks = append(checks, checkOperands(c, opts.OCMNamespace))
	checks = append(checks, checkAlarmsObservability(ctx, c, opts.OCMNamespace))
	checks = append(checks, checkCRDs(c, RequiredCRDs)...)
	profile, found := version.ProfileFor(comp.Version)
	if !found {
		profile = version.Profiles[version.Default]
	}
	checks = append(checks, checkPrerequisites(ctx, c, profile)...)
	checks = append(checks, checkIronicExporter(ctx, c)...)
	checks = append(checks, checkImageSets(ctx, c, opts)...)
	checks = append(checks, checkArgoApps(ctx, c), checkBMCConflicts(ctx, c))
	checks = append(checks, checkObservability(ctx, c)...)
	return checks
}

func checkProfile(comp Component) Check {
	const what = "version profile"
	if !comp.Found {
		return fail(what, "O-Cloud Manager is not installed; run `ocloud hub install --wait`")
	}
	p, found := version.ProfileFor(comp.Version)
	if !found {
		return warn(what, fmt.Sprintf("no profile for O-Cloud Manager %s; commands fall back to %s", comp.Version, version.Default))
	}
	if !p.Verified {
		return warn(what, fmt.Sprintf("%s uses the unverified %s profile", comp.Version, p.Release))
	}
	return ok(what, fmt.Sprintf("O-Cloud Manager %s uses the %s profile", comp.Version, p.Release))
}

func checkOperands(c *kube.Clients, namespace string) Check {
	const what = "operand pods"
	pods, notes := gatherPods(context.Background(), c, namespace)
	if len(pods) == 0 {
		return fail(what, fmt.Sprintf("no pods in %s: %s", namespace, strings.Join(notes, "; ")))
	}
	// Completed pods belong to finished Jobs (the alarms cleanup CronJob),
	// not to a broken operand.
	var unhealthy []string
	for _, p := range pods {
		if p.Phase == string(corev1.PodSucceeded) {
			continue
		}
		if !p.Ready {
			unhealthy = append(unhealthy, fmt.Sprintf("%s %s", p.Name, p.Phase))
		}
	}
	if len(unhealthy) > 0 {
		return fail(what, "not ready: "+strings.Join(unhealthy, ", "))
	}
	return ok(what, fmt.Sprintf("%d pods ready in %s, including the hardware manager", len(pods), namespace))
}

// checkAlarmsObservability warns that the O2 alarms server needs ACM
// Observability: without its Alertmanager, the server's initial alert sync
// fails and the pod crash-loops.
func checkAlarmsObservability(ctx context.Context, c *kube.Clients, namespace string) Check {
	const what = "alarms server"
	list, err := c.Kube.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return warn(what, "listing pods in "+namespace+": "+err.Error())
	}
	deployed := false
	for i := range list.Items {
		if isAlarmsServer(&list.Items[i]) {
			deployed = true
			break
		}
	}
	if !deployed {
		return ok(what, "alarms-server is not deployed")
	}
	if _, err := c.Kube.CoreV1().Namespaces().Get(ctx, observabilityNamespace, metav1.GetOptions{}); err != nil {
		return fail(what, "will crash-loop: ACM Observability (MultiClusterObservability) is not enabled, "+
			"so the initial Alertmanager sync fails; enable ACM Observability")
	}
	if _, err := c.Kube.CoreV1().Services(observabilityNamespace).Get(ctx, "alertmanager", metav1.GetOptions{}); err != nil {
		return fail(what, "will crash-loop: no alertmanager service in "+observabilityNamespace+
			"; ACM Observability (MultiClusterObservability) is not enabled")
	}
	return ok(what, "ACM Observability provides the Alertmanager the alarms server syncs from")
}

// isAlarmsServer reports whether the pod runs the O2 alarms server, matched by
// the app label or the deployment-derived name.
func isAlarmsServer(pod *corev1.Pod) bool {
	return strings.Contains(pod.Labels["app"], "alarms-server") || strings.Contains(pod.Name, "alarms-server")
}

func checkCRDs(c *kube.Clients, gvs []schema.GroupVersion) []Check {
	var missing []string
	for _, gv := range gvs {
		if _, err := c.Discovery.ServerResourcesForGroupVersion(gv.String()); err != nil {
			missing = append(missing, gv.String())
		}
	}
	if len(missing) > 0 {
		return []Check{fail("required CRDs", "missing "+strings.Join(missing, ", ")+
			"; the manager's informers time out without them (see docs/dev/external-dependencies.md)")}
	}
	return []Check{ok("required CRDs", fmt.Sprintf("%d API groups served", len(gvs)))}
}

func provisioningConfig(ctx context.Context, c *kube.Clients) (exporter bool, network string, err error) {
	cfg, err := c.Dyn.Resource(kube.GVRProvisioningConfig).Get(ctx, "provisioning-configuration", metav1.GetOptions{})
	if err != nil {
		return false, "", err
	}
	exporter, _, _ = unstructured.NestedBool(cfg.Object, "spec", "prometheusExporter", "enabled")
	network = str(cfg, "spec", "provisioningNetwork")
	return exporter, network, nil
}

func checkIronicExporter(ctx context.Context, c *kube.Clients) []Check {
	exporter, network, err := provisioningConfig(ctx, c)
	if err != nil {
		return []Check{fail("ironic exporter", "reading Provisioning provisioning-configuration: "+err.Error())}
	}
	var checks []Check
	if exporter {
		checks = append(checks, ok("ironic exporter", "prometheusExporter enabled"))
	} else {
		checks = append(checks, warn("ironic exporter", "prometheusExporter is disabled, so there are no baremetal_* metrics; enable spec.prometheusExporter.enabled"))
	}
	mode := network
	if mode == "" {
		mode = "not set"
	}
	detail := "provisioning network " + mode
	if strings.EqualFold(network, "Disabled") {
		detail += "; inspection and install use virtual media, so each BMC must be reachable from the hub"
	}
	checks = append(checks, ok("provisioning network", detail))
	return checks
}

func checkImageSets(ctx context.Context, c *kube.Clients, opts DoctorOptions) []Check {
	list, err := c.Dyn.Resource(kube.GVRClusterImageSet).List(ctx, metav1.ListOptions{})
	if err != nil {
		return []Check{fail("cluster image sets", "listing ClusterImageSets: "+err.Error())}
	}
	if len(list.Items) == 0 {
		return []Check{fail("cluster image sets", "no ClusterImageSet: provisioning templates need one")}
	}
	if opts.PullSecret == nil || opts.Images == nil {
		return []Check{ok("cluster image sets", fmt.Sprintf("%d image sets (release images not checked)", len(list.Items)))}
	}

	// Many image sets share an image; check each image once, in parallel.
	imageSets := map[string][]string{}
	var images []string
	for i := range list.Items {
		image := str(&list.Items[i], "spec", "releaseImage")
		if image == "" {
			continue
		}
		if _, seen := imageSets[image]; !seen {
			images = append(images, image)
		}
		imageSets[image] = append(imageSets[image], list.Items[i].GetName())
	}
	bad := pullableImages(ctx, images, opts.Images, opts.PullSecret)

	checks := []Check{ok("cluster image sets", fmt.Sprintf("%d image sets, %d of %d release images pullable",
		len(list.Items), len(images)-len(bad), len(images)))}
	if len(bad) == 0 {
		return checks
	}
	var pruned []string
	for image := range bad {
		names := imageSets[image]
		sort.Strings(names)
		pruned = append(pruned, names[0]+" ("+image+")")
	}
	sort.Strings(pruned)
	detail := strings.Join(capList(pruned, 10), ", ")
	if len(pruned) > 10 {
		detail += fmt.Sprintf(", and %d more", len(pruned)-10)
	}
	return append(checks, fail("pruned image sets", detail+"; use an image set that is still published, such as img4.Y.Z-x86-64-appsub"))
}

// capList keeps the first n items.
func capList(items []string, n int) []string {
	if len(items) > n {
		return items[:n]
	}
	return items
}

func checkArgoApps(ctx context.Context, c *kube.Clients) Check {
	const what = "argo applications"
	list, err := c.Dyn.Resource(kube.GVRApplication).Namespace(DefaultArgoNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return warn(what, "no Argo CD in "+DefaultArgoNamespace+": "+err.Error())
	}
	var managing []string
	for i := range list.Items {
		resources, _, _ := unstructured.NestedSlice(list.Items[i].Object, "status", "resources")
		for _, r := range resources {
			if m, ok := r.(map[string]any); ok && m["kind"] == kindClusterInstance {
				managing = append(managing, list.Items[i].GetName())
				break
			}
		}
	}
	if len(managing) == 0 {
		return ok(what, "no Application manages a ClusterInstance")
	}
	sort.Strings(managing)
	return ok(what, "managing ClusterInstances: "+strings.Join(managing, ", "))
}

// checkBMCConflicts finds BMC addresses used by more than one BareMetalHost,
// such as a host left behind in a ZTP namespace after its cluster was
// re-provisioned through O-Cloud Manager.
func checkBMCConflicts(ctx context.Context, c *kube.Clients) Check {
	const what = "bmc conflicts"
	list, err := c.Dyn.Resource(kube.GVRBareMetalHost).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fail(what, "listing BareMetalHosts: "+err.Error())
	}
	byAddress := map[string][]string{}
	for i := range list.Items {
		b := &list.Items[i]
		addr := str(b, "spec", "bmc", "address")
		if addr == "" {
			continue
		}
		byAddress[addr] = append(byAddress[addr], b.GetNamespace()+"/"+b.GetName())
	}
	var conflicts []string
	for addr, hosts := range byAddress {
		if len(hosts) > 1 {
			sort.Strings(hosts)
			conflicts = append(conflicts, addr+" is claimed by "+strings.Join(hosts, " and "))
		}
	}
	if len(conflicts) > 0 {
		sort.Strings(conflicts)
		return fail(what, strings.Join(conflicts, "; ")+"; remove the stale BareMetalHost or its bmc address")
	}
	return ok(what, fmt.Sprintf("%d BareMetalHosts, no shared BMC address", len(list.Items)))
}

func checkObservability(ctx context.Context, c *kube.Clients) []Check {
	const what = "observability"
	list, err := c.Dyn.Resource(kube.GVRMCO).List(ctx, metav1.ListOptions{})
	if err != nil || len(list.Items) == 0 {
		return []Check{warn(what, "ACM Observability is not enabled; there are no cluster or hardware metrics in Thanos")}
	}
	detail := "MultiClusterObservability present"
	if _, err := c.Kube.CoreV1().ConfigMaps(observabilityNamespace).Get(ctx, "observability-metrics-custom-allowlist", metav1.GetOptions{}); err != nil {
		return []Check{ok(what, detail), warn("metric allowlist", "no observability-metrics-custom-allowlist ConfigMap; baremetal_* series may be dropped")}
	}
	return []Check{ok(what, detail+", with a custom metric allowlist")}
}
