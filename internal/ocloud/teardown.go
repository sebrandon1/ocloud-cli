package ocloud

import (
	"context"
	"fmt"
	"sort"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

// TeardownSchema is the versioned document shape emitted by `teardown plan`.
const TeardownSchema = "ocloud.teardown/v1"

const (
	teardownDelete  = "delete"
	teardownRelease = "release"
	teardownRetain  = "retain"
)

// TeardownPlanOptions configures graph discovery.
type TeardownPlanOptions struct {
	// Orphans also reports objects whose owning request/cluster is gone.
	Orphans bool
}

// ApplyTeardownOptions configures execution of a reviewed plan.
type ApplyTeardownOptions struct {
	Orphans  bool
	Interval time.Duration
	Timeout  time.Duration
	Report   func(string)
}

// TeardownNode is one object in the dependency graph.
type TeardownNode struct {
	Kind      string `json:"kind" yaml:"kind"`
	Namespace string `json:"namespace,omitempty" yaml:"namespace,omitempty"`
	Name      string `json:"name" yaml:"name"`
	Action    string `json:"action" yaml:"action"`
	Reason    string `json:"reason,omitempty" yaml:"reason,omitempty"`
	Shared    bool   `json:"shared,omitempty" yaml:"shared,omitempty"`
	Deleting  bool   `json:"deleting,omitempty" yaml:"deleting,omitempty"`
}

// Key is the stable object identity used in edges and output.
func (n TeardownNode) Key() string {
	return teardownKey(n.Kind, n.Namespace, n.Name)
}

func teardownKey(kind, namespace, name string) string {
	if namespace != "" {
		return kind + "/" + namespace + "/" + name
	}
	return kind + "/" + name
}

// TeardownEdge says Before must be removed or released before After.
type TeardownEdge struct {
	Before string `json:"before" yaml:"before"`
	After  string `json:"after" yaml:"after"`
	Reason string `json:"reason,omitempty" yaml:"reason,omitempty"`
}

// TeardownStep is one ordered action in the plan.
type TeardownStep struct {
	Order     int    `json:"order" yaml:"order"`
	Action    string `json:"action" yaml:"action"`
	Kind      string `json:"kind" yaml:"kind"`
	Namespace string `json:"namespace,omitempty" yaml:"namespace,omitempty"`
	Name      string `json:"name" yaml:"name"`
	Reason    string `json:"reason,omitempty" yaml:"reason,omitempty"`
}

// Key is the stable object identity for a step.
func (s TeardownStep) Key() string {
	return teardownKey(s.Kind, s.Namespace, s.Name)
}

// TeardownBlocker is a condition that makes --apply unsafe.
type TeardownBlocker struct {
	Object string `json:"object" yaml:"object"`
	Reason string `json:"reason" yaml:"reason"`
}

// TeardownPlan is the complete graph, ordered plan and safety findings.
type TeardownPlan struct {
	Schema           string            `json:"schema" yaml:"schema"`
	Cluster          string            `json:"cluster,omitempty" yaml:"cluster,omitempty"`
	UUID             string            `json:"uuid" yaml:"uuid"`
	Nodes            []TeardownNode    `json:"nodes" yaml:"nodes"`
	Edges            []TeardownEdge    `json:"edges" yaml:"edges"`
	Steps            []TeardownStep    `json:"steps" yaml:"steps"`
	Blockers         []TeardownBlocker `json:"blockers,omitempty" yaml:"blockers,omitempty"`
	Orphans          []TeardownNode    `json:"orphans,omitempty" yaml:"orphans,omitempty"`
	CollectionErrors []string          `json:"collectionErrors,omitempty" yaml:"collectionErrors,omitempty"`
}

// BuildTeardownPlan discovers the request's dependency graph and computes a
// safe deletion order. It is read-only.
func BuildTeardownPlan(ctx context.Context, dyn dynamic.Interface, target string, profile version.Profile, opts TeardownPlanOptions) (*TeardownPlan, error) {
	prs, err := listAll(ctx, dyn, kube.GVRProvisioningRequest, "ProvisioningRequests")
	if err != nil {
		return nil, err
	}
	pr, err := resolveTeardownTarget(prs, target)
	if err != nil {
		return nil, err
	}
	plan := &TeardownPlan{
		Schema:  TeardownSchema,
		Cluster: str(pr, "spec", "name"),
		UUID:    pr.GetName(),
	}
	nodes := map[string]TeardownNode{}
	edges := map[string]TeardownEdge{}
	addNode := func(node TeardownNode) {
		key := node.Key()
		if existing, ok := nodes[key]; ok {
			// Retain wins over delete when two references disagree.
			if existing.Action == teardownRetain || node.Action == teardownRetain {
				existing.Action = teardownRetain
				existing.Shared = existing.Shared || node.Shared
				if node.Reason != "" {
					existing.Reason = node.Reason
				}
				nodes[key] = existing
			}
			return
		}
		nodes[key] = node
	}
	addEdge := func(before, after TeardownNode, reason string) {
		if before.Key() == after.Key() {
			return
		}
		edge := TeardownEdge{Before: before.Key(), After: after.Key(), Reason: reason}
		edges[edge.Before+"\x00"+edge.After] = edge
	}

	prNode := TeardownNode{Kind: provisioningRequestKind, Name: pr.GetName(), Action: teardownDelete, Reason: "root of the cluster"}
	prNode.Deleting = pr.GetDeletionTimestamp() != nil
	addNode(prNode)

	nars, err := listAll(ctx, dyn, kube.GVRNodeAllocationRequest, "NodeAllocationRequests")
	if err != nil {
		return nil, err
	}
	var narNode *TeardownNode
	for i := range nars {
		if nars[i].GetName() != pr.GetName() {
			continue
		}
		n := TeardownNode{
			Kind: kindNodeAllocationRequest, Namespace: nars[i].GetNamespace(), Name: nars[i].GetName(),
			Action: teardownDelete, Reason: "node allocation for the request",
			Deleting: nars[i].GetDeletionTimestamp() != nil,
		}
		addNode(n)
		narNode = &n
		addEdge(prNode, n, "request owns its allocation")
	}

	allNodes, err := listAll(ctx, dyn, kube.GVRAllocatedNode, "AllocatedNodes")
	if err != nil {
		return nil, err
	}
	bmhUsers := map[string]map[string]bool{}
	for i := range allNodes {
		ns := str(&allNodes[i], "spec", "hwMgrNodeNs")
		name := str(&allNodes[i], "spec", "hwMgrNodeId")
		if name == "" {
			continue
		}
		key := ns + "/" + name
		if bmhUsers[key] == nil {
			bmhUsers[key] = map[string]bool{}
		}
		bmhUsers[key][str(&allNodes[i], "spec", "nodeAllocationRequest")] = true
	}

	var bmhNodes []TeardownNode
	for i := range allNodes {
		an := &allNodes[i]
		if str(an, "spec", "nodeAllocationRequest") != pr.GetName() {
			continue
		}
		node := TeardownNode{
			Kind: kindAllocatedNode, Namespace: an.GetNamespace(), Name: an.GetName(),
			Action: teardownDelete, Reason: "allocated to the request",
			Deleting: an.GetDeletionTimestamp() != nil,
		}
		addNode(node)
		if narNode != nil {
			addEdge(*narNode, node, "allocation owns its nodes")
		} else {
			addEdge(prNode, node, "request owns its nodes")
		}

		ns := str(an, "spec", "hwMgrNodeNs")
		name := str(an, "spec", "hwMgrNodeId")
		if name == "" {
			continue
		}
		bmh, err := dyn.Resource(kube.GVRBareMetalHost).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			plan.CollectionErrors = append(plan.CollectionErrors, fmt.Sprintf("BareMetalHost %s/%s is referenced but not found", ns, name))
			continue
		}
		if err != nil {
			plan.CollectionErrors = append(plan.CollectionErrors, fmt.Sprintf("reading BareMetalHost %s/%s: %v", ns, name, err))
			continue
		}
		shared := false
		for owner := range bmhUsers[ns+"/"+name] {
			if owner != pr.GetName() {
				shared = true
			}
		}
		bmhNode := TeardownNode{
			Kind: kindBareMetalHost, Namespace: ns, Name: name,
			Action: teardownRelease, Reason: "released after its AllocatedNode is removed",
			Deleting: bmh.GetDeletionTimestamp() != nil,
		}
		if shared {
			bmhNode.Action = teardownRetain
			bmhNode.Shared = true
			bmhNode.Reason = "used by another cluster"
		} else {
			bmhNodes = append(bmhNodes, bmhNode)
			addEdge(node, bmhNode, "host is released after its allocation")
		}
		addNode(bmhNode)
		if secret := str(bmh, "spec", "bmc", "credentialsName"); secret != "" {
			addNode(TeardownNode{
				Kind: kindSecret, Namespace: ns, Name: secret, Action: teardownRetain,
				Reason: "BMC credentials are shared infrastructure",
			})
		}
	}

	var ci *unstructured.Unstructured
	if plan.Cluster != "" {
		ci, err = dyn.Resource(kube.GVRClusterInstance).Namespace(plan.Cluster).Get(ctx, plan.Cluster, metav1.GetOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			plan.CollectionErrors = append(plan.CollectionErrors, fmt.Sprintf("reading ClusterInstance %s/%s: %v", plan.Cluster, plan.Cluster, err))
		}
		if ci != nil {
			ciNode := TeardownNode{
				Kind: "ClusterInstance", Namespace: ci.GetNamespace(), Name: ci.GetName(),
				Action: teardownDelete, Reason: "cluster definition",
				Deleting: ci.GetDeletionTimestamp() != nil,
			}
			addNode(ciNode)
			addEdge(prNode, ciNode, "request owns the ClusterInstance")
		}
		aci, err := dyn.Resource(kube.GVRAgentClusterInstall).Namespace(plan.Cluster).Get(ctx, plan.Cluster, metav1.GetOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			plan.CollectionErrors = append(plan.CollectionErrors, fmt.Sprintf("reading AgentClusterInstall %s/%s: %v", plan.Cluster, plan.Cluster, err))
		}
		if aci != nil {
			aciNode := TeardownNode{
				Kind: "AgentClusterInstall", Namespace: aci.GetNamespace(), Name: aci.GetName(),
				Action: teardownDelete, Reason: "assisted-installer state",
				Deleting: aci.GetDeletionTimestamp() != nil,
			}
			addNode(aciNode)
			addEdge(prNode, aciNode, "request owns the install state")
		}
		agents, err := dyn.Resource(kube.GVRAgent).Namespace("").List(ctx, metav1.ListOptions{
			LabelSelector: labelAgentClusterNamespace + "=" + plan.Cluster,
		})
		if err != nil {
			plan.CollectionErrors = append(plan.CollectionErrors, fmt.Sprintf("listing Agents: %v", err))
		} else {
			for i := range agents.Items {
				agent := &agents.Items[i]
				agentNode := TeardownNode{
					Kind: "Agent", Namespace: agent.GetNamespace(), Name: agent.GetName(),
					Action: teardownDelete, Reason: "assisted-installer agent",
					Deleting: agent.GetDeletionTimestamp() != nil,
				}
				addNode(agentNode)
				addEdge(prNode, agentNode, "request owns its agents")
			}
		}
		mc, err := dyn.Resource(kube.GVRManagedCluster).Get(ctx, plan.Cluster, metav1.GetOptions{})
		if err == nil {
			mcNode := TeardownNode{
				Kind: "ManagedCluster", Name: mc.GetName(), Action: teardownDelete,
				Reason: "ACM registration", Deleting: mc.GetDeletionTimestamp() != nil,
			}
			addNode(mcNode)
			addEdge(prNode, mcNode, "request owns the ACM registration")
		} else if !apierrors.IsNotFound(err) {
			plan.CollectionErrors = append(plan.CollectionErrors, fmt.Sprintf("reading ManagedCluster %s: %v", plan.Cluster, err))
		}
	}

	cts, ctErr := listAll(ctx, dyn, kube.GVRClusterTemplate, "ClusterTemplates")
	if ctErr != nil {
		plan.CollectionErrors = append(plan.CollectionErrors, ctErr.Error())
	}
	ct, ctErr := FindTemplate(ctx, dyn, str(pr, "spec", "templateName"), str(pr, "spec", "templateVersion"))
	if ctErr != nil {
		plan.CollectionErrors = append(plan.CollectionErrors, ctErr.Error())
		ct = nil
	}
	if ct != nil {
		shared := templateUsedByOtherPR(prs, pr, ct)
		ctNode := TeardownNode{
			Kind: kindClusterTemplate, Namespace: ct.GetNamespace(), Name: ct.GetName(),
			Action: teardownDelete, Reason: "template used only by this request",
			Deleting: ct.GetDeletionTimestamp() != nil,
		}
		switch {
		case shared:
			ctNode.Action = teardownRetain
			ctNode.Shared = true
			ctNode.Reason = "used by another ProvisioningRequest"
		case len(bmhNodes) > 0:
			for _, bmh := range bmhNodes {
				addEdge(bmh, ctNode, "hosts are released before the template is removed")
			}
		default:
			addEdge(prNode, ctNode, "request is removed before its template")
		}
		addNode(ctNode)
		for _, key := range []string{"clusterInstanceDefaults", "policyTemplateDefaults"} {
			cmName := str(ct, "spec", "templateDefaults", key)
			if cmName == "" {
				continue
			}
			cm, err := dyn.Resource(kube.GVRConfigMap).Namespace(ct.GetNamespace()).Get(ctx, cmName, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				continue
			}
			if err != nil {
				plan.CollectionErrors = append(plan.CollectionErrors, fmt.Sprintf("reading ConfigMap %s/%s: %v", ct.GetNamespace(), cmName, err))
				continue
			}
			cmShared := ctErr != nil || configMapUsedByOtherTemplate(cts, ct, key, cmName)
			cmNode := TeardownNode{
				Kind: "ConfigMap", Namespace: cm.GetNamespace(), Name: cm.GetName(),
				Action: teardownDelete, Reason: "template defaults",
				Deleting: cm.GetDeletionTimestamp() != nil,
			}
			if shared || cmShared {
				cmNode.Action = teardownRetain
				cmNode.Shared = true
				cmNode.Reason = "used by another ClusterTemplate"
			} else {
				addEdge(ctNode, cmNode, "template is removed before its defaults")
			}
			addNode(cmNode)
		}
	}

	if plan.Cluster != "" && ct != nil {
		policyNS := profile.PolicyNamespacePrefix + ct.GetNamespace()
		policyCM := plan.Cluster + "-pg"
		if cm, err := dyn.Resource(kube.GVRConfigMap).Namespace(policyNS).Get(ctx, policyCM, metav1.GetOptions{}); err == nil {
			cmNode := TeardownNode{
				Kind: "ConfigMap", Namespace: cm.GetNamespace(), Name: cm.GetName(),
				Action: teardownDelete, Reason: "rendered policy defaults",
				Deleting: cm.GetDeletionTimestamp() != nil,
			}
			addNode(cmNode)
			addEdge(prNode, cmNode, "request owns its rendered policies")
		} else if !apierrors.IsNotFound(err) {
			plan.CollectionErrors = append(plan.CollectionErrors, fmt.Sprintf("reading ConfigMap %s/%s: %v", policyNS, policyCM, err))
		}
	}

	if plan.Cluster != "" {
		policies, err := dyn.Resource(kube.GVRPolicy).Namespace(plan.Cluster).List(ctx, metav1.ListOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			plan.CollectionErrors = append(plan.CollectionErrors, fmt.Sprintf("listing Policies: %v", err))
		} else if err == nil {
			for i := range policies.Items {
				policy := &policies.Items[i]
				policyNode := TeardownNode{
					Kind: "Policy", Namespace: policy.GetNamespace(), Name: policy.GetName(),
					Action: teardownDelete, Reason: "cluster policy",
					Deleting: policy.GetDeletionTimestamp() != nil,
				}
				addNode(policyNode)
				addEdge(prNode, policyNode, "request owns its policies")
			}
		}
	}

	var ciPullSecret string
	if ci != nil {
		ciPullSecret = str(ci, "spec", "pullSecretRef", "name")
	}
	if ciPullSecret != "" && plan.Cluster != "" {
		secret, err := dyn.Resource(kube.GVRSecret).Namespace(plan.Cluster).Get(ctx, ciPullSecret, metav1.GetOptions{})
		if err == nil {
			shared := secretUsedByOtherCI(ctx, dyn, plan.Cluster, ciPullSecret)
			secretNode := TeardownNode{
				Kind: kindSecret, Namespace: secret.GetNamespace(), Name: secret.GetName(),
				Action: teardownDelete, Reason: "cluster pull secret",
				Deleting: secret.GetDeletionTimestamp() != nil,
			}
			if shared {
				secretNode.Action = teardownRetain
				secretNode.Shared = true
				secretNode.Reason = "used by another ClusterInstance"
			} else if ci != nil {
				addEdge(TeardownNode{Kind: "ClusterInstance", Namespace: ci.GetNamespace(), Name: ci.GetName()}, secretNode,
					"ClusterInstance is removed before its pull secret")
			}
			addNode(secretNode)
		} else if !apierrors.IsNotFound(err) {
			plan.CollectionErrors = append(plan.CollectionErrors, fmt.Sprintf("reading Secret %s/%s: %v", plan.Cluster, ciPullSecret, err))
		}
	}

	plan.Nodes = make([]TeardownNode, 0, len(nodes))
	for _, node := range nodes {
		plan.Nodes = append(plan.Nodes, node)
	}
	sort.Slice(plan.Nodes, func(i, j int) bool { return plan.Nodes[i].Key() < plan.Nodes[j].Key() })
	plan.Edges = make([]TeardownEdge, 0, len(edges))
	for _, edge := range edges {
		plan.Edges = append(plan.Edges, edge)
	}
	sort.Slice(plan.Edges, func(i, j int) bool {
		if plan.Edges[i].Before != plan.Edges[j].Before {
			return plan.Edges[i].Before < plan.Edges[j].Before
		}
		return plan.Edges[i].After < plan.Edges[j].After
	})
	for _, node := range plan.Nodes {
		if node.Deleting && node.Action == teardownDelete {
			plan.Blockers = append(plan.Blockers, TeardownBlocker{
				Object: node.Key(), Reason: "already deleting; wait for finalizers before applying a new plan",
			})
		}
	}
	plan.Steps, plan.Blockers = buildTeardownSteps(plan.Nodes, plan.Edges, plan.Blockers)
	if opts.Orphans {
		plan.Orphans = findTeardownOrphans(ctx, dyn, prs)
	}
	return plan, nil
}

func resolveTeardownTarget(prs []unstructured.Unstructured, target string) (*unstructured.Unstructured, error) {
	if target == "" {
		if len(prs) != 1 {
			return nil, fmt.Errorf("the hub has %d ProvisioningRequests; name one (see `ocloud provision list`)", len(prs))
		}
		return &prs[0], nil
	}
	var clusterMatches []int
	for i := range prs {
		if prs[i].GetName() == target {
			return &prs[i], nil
		}
		if str(&prs[i], "spec", "name") == target {
			clusterMatches = append(clusterMatches, i)
		}
	}
	switch len(clusterMatches) {
	case 1:
		return &prs[clusterMatches[0]], nil
	case 0:
		return nil, fmt.Errorf("no ProvisioningRequest or cluster named %q", target)
	default:
		return nil, fmt.Errorf("cluster %q has %d ProvisioningRequests; use a UUID", target, len(clusterMatches))
	}
}

func templateUsedByOtherPR(prs []unstructured.Unstructured, current, ct *unstructured.Unstructured) bool {
	for i := range prs {
		if prs[i].GetName() == current.GetName() {
			continue
		}
		if prUsesTemplate(&prs[i], ct) {
			return true
		}
	}
	return false
}

func prUsesTemplate(pr, ct *unstructured.Unstructured) bool {
	name, version := str(pr, "spec", "templateName"), str(pr, "spec", "templateVersion")
	ns, base := SplitTemplateRef(name)
	if version != str(ct, "spec", "version") {
		return false
	}
	if base != str(ct, "spec", "name") && base != ct.GetName() {
		return false
	}
	return ns == "" || ns == ct.GetNamespace()
}

func configMapUsedByOtherTemplate(cts []unstructured.Unstructured, owner *unstructured.Unstructured, key, name string) bool {
	for i := range cts {
		ct := &cts[i]
		if ct.GetNamespace() == owner.GetNamespace() && ct.GetName() == owner.GetName() {
			continue
		}
		if ct.GetNamespace() == owner.GetNamespace() && str(ct, "spec", "templateDefaults", key) == name {
			return true
		}
	}
	return false
}

func secretUsedByOtherCI(ctx context.Context, dyn dynamic.Interface, namespace, name string) bool {
	list, err := dyn.Resource(kube.GVRClusterInstance).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		// Fail closed: an unreadable sharing check must not make a shared
		// Secret look safe to delete.
		return true
	}
	for i := range list.Items {
		ci := &list.Items[i]
		if ci.GetName() == namespace {
			continue
		}
		if str(ci, "spec", "pullSecretRef", "name") == name {
			return true
		}
	}
	return false
}

func buildTeardownSteps(nodes []TeardownNode, edges []TeardownEdge, blockers []TeardownBlocker) ([]TeardownStep, []TeardownBlocker) {
	stepNodes := map[string]TeardownNode{}
	for _, node := range nodes {
		if node.Action == teardownDelete || node.Action == teardownRelease {
			stepNodes[node.Key()] = node
		}
	}
	indegree := map[string]int{}
	adjacency := map[string][]string{}
	for key := range stepNodes {
		indegree[key] = 0
	}
	for _, edge := range edges {
		if _, ok := stepNodes[edge.Before]; !ok {
			continue
		}
		if _, ok := stepNodes[edge.After]; !ok {
			continue
		}
		adjacency[edge.Before] = append(adjacency[edge.Before], edge.After)
		indegree[edge.After]++
	}
	var ready []string
	for key, degree := range indegree {
		if degree == 0 {
			ready = append(ready, key)
		}
	}
	sort.Slice(ready, func(i, j int) bool { return stepLess(stepNodes[ready[i]], stepNodes[ready[j]]) })

	var ordered []string
	for len(ready) > 0 {
		key := ready[0]
		ready = ready[1:]
		ordered = append(ordered, key)
		for _, next := range adjacency[key] {
			indegree[next]--
			if indegree[next] == 0 {
				ready = append(ready, next)
				sort.Slice(ready, func(i, j int) bool { return stepLess(stepNodes[ready[i]], stepNodes[ready[j]]) })
			}
		}
	}
	if len(ordered) < len(stepNodes) {
		blockers = append(blockers, TeardownBlocker{Object: "graph", Reason: "dependency cycle detected; refusing to guess a deletion order"})
		var remaining []string
		for key := range stepNodes {
			if indegree[key] > 0 {
				remaining = append(remaining, key)
			}
		}
		sort.Slice(remaining, func(i, j int) bool { return stepLess(stepNodes[remaining[i]], stepNodes[remaining[j]]) })
		ordered = append(ordered, remaining...)
	}

	steps := make([]TeardownStep, 0, len(ordered))
	for i, key := range ordered {
		node := stepNodes[key]
		steps = append(steps, TeardownStep{
			Order: i + 1, Action: node.Action, Kind: node.Kind, Namespace: node.Namespace, Name: node.Name, Reason: node.Reason,
		})
	}
	return steps, blockers
}

func stepLess(a, b TeardownNode) bool {
	if teardownRank(a.Kind) != teardownRank(b.Kind) {
		return teardownRank(a.Kind) < teardownRank(b.Kind)
	}
	return a.Key() < b.Key()
}

func teardownRank(kind string) int {
	switch kind {
	case provisioningRequestKind:
		return 0
	case kindNodeAllocationRequest:
		return 1
	case kindAllocatedNode:
		return 2
	case "ClusterInstance":
		return 3
	case "AgentClusterInstall":
		return 4
	case "Agent":
		return 5
	case "ManagedCluster":
		return 6
	case "Policy":
		return 7
	case kindSecret:
		return 8
	case "ConfigMap":
		return 9
	case kindClusterTemplate:
		return 10
	case kindBareMetalHost:
		return 11
	}
	return 20
}

func findTeardownOrphans(ctx context.Context, dyn dynamic.Interface, prs []unstructured.Unstructured) []TeardownNode {
	var out []TeardownNode
	leftovers, err := FindLeftovers(ctx, dyn, "")
	if err == nil {
		for _, leftover := range leftovers {
			if leftover.Kind == provisioningRequestKind {
				continue
			}
			out = append(out, TeardownNode{
				Kind: leftover.Kind, Namespace: leftover.Namespace, Name: leftover.Name,
				Action: teardownDelete, Reason: leftover.Reason, Deleting: leftover.Deleting,
			})
		}
	}
	clusters := map[string]bool{}
	for i := range prs {
		clusters[prs[i].GetName()] = true
		if name := str(&prs[i], "spec", "name"); name != "" {
			clusters[name] = true
		}
	}
	cis, err := listAll(ctx, dyn, kube.GVRClusterInstance, "ClusterInstances")
	if err == nil {
		for i := range cis {
			if clusters[cis[i].GetNamespace()] || clusters[cis[i].GetName()] {
				continue
			}
			out = append(out, TeardownNode{
				Kind: "ClusterInstance", Namespace: cis[i].GetNamespace(), Name: cis[i].GetName(),
				Action: teardownDelete, Reason: "no ProvisioningRequest owns this ClusterInstance",
				Deleting: cis[i].GetDeletionTimestamp() != nil,
			})
		}
	}
	cts, err := listAll(ctx, dyn, kube.GVRClusterTemplate, "ClusterTemplates")
	if err == nil {
		for i := range cts {
			if templateReferencedByAnyPR(prs, &cts[i]) {
				continue
			}
			out = append(out, TeardownNode{
				Kind: kindClusterTemplate, Namespace: cts[i].GetNamespace(), Name: cts[i].GetName(),
				Action: teardownDelete, Reason: "no ProvisioningRequest references this ClusterTemplate",
				Deleting: cts[i].GetDeletionTimestamp() != nil,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key() < out[j].Key() })
	return out
}

func templateReferencedByAnyPR(prs []unstructured.Unstructured, ct *unstructured.Unstructured) bool {
	for i := range prs {
		if prUsesTemplate(&prs[i], ct) {
			return true
		}
	}
	return false
}

// ApplyTeardownPlan executes a reviewed plan. It refuses when blockers exist.
func ApplyTeardownPlan(ctx context.Context, dyn dynamic.Interface, plan *TeardownPlan, opts ApplyTeardownOptions) ([]Result, error) {
	if len(plan.Blockers) > 0 {
		return nil, fmt.Errorf("refusing to apply teardown: %s", plan.Blockers[0].Reason)
	}
	if opts.Report == nil {
		opts.Report = func(string) {}
	}
	if opts.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}
	var results []Result
	for _, step := range plan.Steps {
		switch step.Action {
		case teardownDelete:
			node := TeardownNode{Kind: step.Kind, Namespace: step.Namespace, Name: step.Name}
			if err := deleteTeardownResource(ctx, dyn, node); err != nil {
				return results, err
			}
			results = append(results, Result{
				Kind: step.Kind, Namespace: step.Namespace, Name: step.Name,
				Action: ActionDeleted, Detail: step.Reason,
			})
			if step.Kind == provisioningRequestKind {
				if err := waitGone(ctx, dyn, step.Name, opts.Interval, opts.Report); err != nil {
					return results, err
				}
			}
		case teardownRelease:
			ref := step.Name
			if step.Namespace != "" {
				ref = step.Namespace + "/" + step.Name
			}
			if err := waitAvailable(ctx, dyn, ref, opts.Interval, opts.Report); err != nil {
				return results, err
			}
			results = append(results, Result{
				Kind: step.Kind, Namespace: step.Namespace, Name: step.Name,
				Action: ActionReleased, Detail: "host is available",
			})
		}
	}
	if opts.Orphans {
		for _, orphan := range plan.Orphans {
			if err := deleteTeardownResource(ctx, dyn, orphan); err != nil {
				return results, err
			}
			results = append(results, Result{
				Kind: orphan.Kind, Namespace: orphan.Namespace, Name: orphan.Name,
				Action: ActionDeleted, Detail: orphan.Reason,
			})
		}
	}
	return results, nil
}

func deleteTeardownResource(ctx context.Context, dyn dynamic.Interface, node TeardownNode) error {
	gvr, err := teardownGVR(node.Kind)
	if err != nil {
		return err
	}
	if err := dyn.Resource(gvr).Namespace(node.Namespace).Delete(ctx, node.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting %s: %w", node.Key(), err)
	}
	return nil
}

func teardownGVR(kind string) (schema.GroupVersionResource, error) {
	switch kind {
	case provisioningRequestKind:
		return kube.GVRProvisioningRequest, nil
	case kindNodeAllocationRequest:
		return kube.GVRNodeAllocationRequest, nil
	case kindAllocatedNode:
		return kube.GVRAllocatedNode, nil
	case kindBareMetalHost:
		return kube.GVRBareMetalHost, nil
	case "ClusterInstance":
		return kube.GVRClusterInstance, nil
	case "AgentClusterInstall":
		return kube.GVRAgentClusterInstall, nil
	case "Agent":
		return kube.GVRAgent, nil
	case "ManagedCluster":
		return kube.GVRManagedCluster, nil
	case kindClusterTemplate:
		return kube.GVRClusterTemplate, nil
	case "ConfigMap":
		return kube.GVRConfigMap, nil
	case kindSecret:
		return kube.GVRSecret, nil
	case "Policy":
		return kube.GVRPolicy, nil
	}
	return schema.GroupVersionResource{}, fmt.Errorf("cannot delete a %s", kind)
}
