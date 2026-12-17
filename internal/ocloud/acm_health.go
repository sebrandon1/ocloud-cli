/*
SPDX-FileCopyrightText: Red Hat

SPDX-License-Identifier: Apache-2.0
*/

package ocloud

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

// acmObservabilityNamespace holds ACM's Thanos query service.
const acmObservabilityNamespace = "open-cluster-management-observability"

// subscriptionFamily is one operator whose install state acm-health reports.
type subscriptionFamily struct {
	check     string
	namespace string
	pkg       string
	required  bool
}

// acmSubscriptionFamilies are the operators an ACM hub runs. The observability
// operator is optional: ACM works without observability, but the O-Cloud
// Manager alarms server and the performance API need it.
var acmSubscriptionFamilies = []subscriptionFamily{ //nolint:gochecknoglobals // constant
	{"acm subscription", "open-cluster-management", "advanced-cluster-management", true},
	{"mce subscription", "multicluster-engine", "multicluster-engine", true},
	{"observability operator", "openshift-cluster-observability-operator", "cluster-observability-operator", false},
}

// thanosClusterLabels is a test seam for the hub Thanos query.
var thanosClusterLabels = queryThanosClusterLabels //nolint:gochecknoglobals // test seam

// ACMHealth checks the ACM hub end to end: the MultiClusterHub, the ACM and
// MCE operators and their subscriptions, ACM/MCE pod readiness, managed
// cluster join/availability, observability readiness, and which clusters are
// reporting to hub Thanos. Only FAIL makes the command exit non-zero.
func ACMHealth(ctx context.Context, c *kube.Clients) []Check {
	checks := []Check{
		checkMulticlusterHub(ctx, c),
		checkOperatorHealth(ctx, c, "acm operator", acmSpec),
		checkOperatorHealth(ctx, c, "mce operator", mceSpec),
	}
	checks = append(checks, checkSubscriptions(ctx, c)...)
	checks = append(checks,
		checkACMPods(ctx, c),
		checkManagedClusters(ctx, c),
		checkObservabilityHealth(ctx, c),
		checkThanosReporting(ctx, c),
	)
	return checks
}

func checkMulticlusterHub(ctx context.Context, c *kube.Clients) Check {
	const what = "multiclusterhub"
	list, err := c.Dyn.Resource(kube.GVRMultiClusterHub).List(ctx, metav1.ListOptions{})
	if err != nil {
		return warn(what, "listing MultiClusterHub: "+err.Error())
	}
	if len(list.Items) == 0 {
		return fail(what, "no MultiClusterHub found; ACM is not installed")
	}
	u := &list.Items[0]
	phase, _, _ := unstructured.NestedString(u.Object, "status", "phase")
	if phase != "Running" {
		return fail(what, fmt.Sprintf("%s phase is %s, want Running", u.GetName(), dashValue(phase)))
	}
	if s := conditionStatus(u, "Complete"); s != "True" {
		return fail(what, fmt.Sprintf("%s Complete=%s, want True", u.GetName(), s))
	}
	message := ""
	if cond := findCondition(u, "Complete"); cond != nil {
		message, _ = cond["message"].(string)
	}
	return ok(what, fmt.Sprintf("%s %s %s", u.GetName(), phase, paren(message)))
}

func checkOperatorHealth(ctx context.Context, c *kube.Clients, what string, spec componentSpec) Check {
	comp, err := findCSV(ctx, c.Dyn, spec)
	switch {
	case err != nil:
		return warn(what, "reading the operator: "+err.Error())
	case !comp.Found:
		return fail(what, spec.Display+" is not installed")
	case comp.Phase != "" && comp.Phase != "Succeeded":
		return fail(what, fmt.Sprintf("%s %s is %s", spec.Display, comp.Version, comp.Phase))
	}
	return ok(what, strings.TrimSpace(spec.Display+" "+comp.Version))
}

// checkSubscriptions reports each operator family's Subscription state. The
// state advances to AtLatestKnown once OLM has nothing left to install.
func checkSubscriptions(ctx context.Context, c *kube.Clients) []Check {
	list, err := c.Dyn.Resource(kube.GVRSubscription).Namespace("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return []Check{warn("operator subscriptions", "listing Subscriptions: "+err.Error())}
	}
	var checks []Check
	for _, family := range acmSubscriptionFamilies {
		var sub *unstructured.Unstructured
		for i := range list.Items {
			u := &list.Items[i]
			name, _, _ := unstructured.NestedString(u.Object, "spec", "name")
			csv, _, _ := unstructured.NestedString(u.Object, "status", "installedCSV")
			if name == family.pkg || u.GetName() == family.pkg || strings.HasPrefix(csv, family.pkg+".") {
				sub = u
				break
			}
		}
		checks = append(checks, subscriptionCheck(family, sub))
	}
	return checks
}

func subscriptionCheck(family subscriptionFamily, sub *unstructured.Unstructured) Check {
	if sub == nil {
		if family.required {
			return fail(family.check, family.pkg+" is not installed")
		}
		return warn(family.check, family.pkg+" is not installed")
	}
	state, _, _ := unstructured.NestedString(sub.Object, "status", "state")
	csv, _, _ := unstructured.NestedString(sub.Object, "status", "installedCSV")
	detail := strings.TrimSpace(csv + " " + paren(state))
	switch state {
	case "AtLatestKnown":
		return ok(family.check, detail)
	case "":
		return warn(family.check, "no subscription state yet")
	default:
		return warn(family.check, detail)
	}
}

func checkACMPods(ctx context.Context, c *kube.Clients) Check {
	const what = "acm pods"
	pods, err := c.Kube.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
	if err != nil {
		return warn(what, "listing pods: "+err.Error())
	}
	total := 0
	var notReady []string
	for i := range pods.Items {
		p := &pods.Items[i]
		if !isACMNamespace(p.Namespace) {
			continue
		}
		total++
		if p.Status.Phase == corev1.PodSucceeded || acmPodReady(p) {
			continue
		}
		notReady = append(notReady, p.Namespace+"/"+p.Name+" "+podState(p))
	}
	if total == 0 {
		return fail(what, "no pods found in ACM or MCE namespaces")
	}
	if len(notReady) > 0 {
		sort.Strings(notReady)
		return fail(what, fmt.Sprintf("%d/%d not ready: %s", len(notReady), total, summarizeList(notReady, 3)))
	}
	return ok(what, fmt.Sprintf("%d running", total))
}

func checkManagedClusters(ctx context.Context, c *kube.Clients) Check {
	const what = "managed clusters"
	list, err := c.Dyn.Resource(kube.GVRManagedCluster).List(ctx, metav1.ListOptions{})
	if err != nil {
		return warn(what, "listing ManagedClusters: "+err.Error())
	}
	if len(list.Items) == 0 {
		return warn(what, "no ManagedClusters found")
	}
	var bad []string
	for i := range list.Items {
		u := &list.Items[i]
		joined := conditionStatus(u, conditionMCJoined)
		available := conditionStatus(u, conditionMCAvailable)
		if joined != "True" || available != "True" {
			bad = append(bad, fmt.Sprintf("%s joined=%s available=%s", u.GetName(), joined, available))
		}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		return fail(what, summarizeList(bad, 3))
	}
	return ok(what, fmt.Sprintf("%d joined and available", len(list.Items)))
}

func checkObservabilityHealth(ctx context.Context, c *kube.Clients) Check {
	const what = "observability"
	list, err := c.Dyn.Resource(kube.GVRMCO).List(ctx, metav1.ListOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return warn(what, "MultiClusterObservability is not installed")
		}
		return warn(what, "listing MultiClusterObservability: "+err.Error())
	}
	if len(list.Items) == 0 {
		return warn(what, "not enabled; no MultiClusterObservability")
	}
	u := &list.Items[0]
	if s := conditionStatus(u, "Ready"); s != "True" {
		return fail(what, fmt.Sprintf("%s Ready=%s", u.GetName(), s))
	}
	mode := "legacy collector"
	if v, _, _ := unstructured.NestedBool(u.Object, "spec", "capabilities", "platform", "metrics", "default", "enabled"); v {
		mode = "MCOA"
	}
	interval, _, _ := unstructured.NestedInt64(u.Object, "spec", "observabilityAddonSpec", "interval")
	if interval == 0 {
		interval = 300
	}
	return ok(what, fmt.Sprintf("%s Ready=True, %s, interval %ds", u.GetName(), mode, interval))
}

func checkThanosReporting(ctx context.Context, c *kube.Clients) Check {
	const what = "thanos reporting"
	clusters, err := thanosClusterLabels(ctx, c)
	if err != nil {
		return warn(what, err.Error())
	}
	if len(clusters) == 0 {
		return warn(what, "no clusters report to Thanos yet")
	}
	return ok(what, strings.Join(clusters, ", "))
}

// queryThanosClusterLabels asks hub Thanos which clusters have series, through
// the API-server service proxy so no port-forward is needed. It checks the
// service first so a hub without observability gets a clear warning instead of
// a proxy error.
func queryThanosClusterLabels(ctx context.Context, c *kube.Clients) ([]string, error) {
	if _, err := c.Kube.CoreV1().Services(acmObservabilityNamespace).
		Get(ctx, "observability-thanos-query", metav1.GetOptions{}); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, errors.New("observability is not installed")
		}
		return nil, fmt.Errorf("reading the Thanos service: %w", err)
	}
	raw, err := c.Kube.CoreV1().Services(acmObservabilityNamespace).
		ProxyGet("http", "observability-thanos-query", "9090", "/api/v1/label/cluster/values", nil).DoRaw(ctx)
	if err != nil {
		return nil, fmt.Errorf("querying Thanos: %w (is ACM Observability enabled?)", err)
	}
	var body struct {
		Status string   `json:"status"`
		Data   []string `json:"data"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("decoding Thanos response: %w", err)
	}
	if body.Status != "success" {
		return nil, fmt.Errorf("Thanos returned status %q", body.Status)
	}
	sort.Strings(body.Data)
	return body.Data, nil
}

func isACMNamespace(ns string) bool {
	return strings.HasPrefix(ns, "open-cluster-management") || ns == "multicluster-engine"
}

func acmPodReady(p *corev1.Pod) bool {
	if p.Status.Phase != corev1.PodRunning {
		return false
	}
	for _, cs := range p.Status.ContainerStatuses {
		if !cs.Ready {
			return false
		}
	}
	return true
}

func podState(p *corev1.Pod) string {
	if p.Status.Phase != corev1.PodRunning {
		return string(p.Status.Phase)
	}
	return "not ready"
}

// summarize joins the first n entries and counts the rest.
func summarizeList(items []string, n int) string {
	if len(items) <= n {
		return strings.Join(items, ", ")
	}
	return fmt.Sprintf("%s (+%d more)", strings.Join(items[:n], ", "), len(items)-n)
}

func paren(s string) string {
	if s == "" {
		return ""
	}
	return "(" + s + ")"
}
