package ocloud

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

// Labels and conditions the status view reads.
const (
	labelAgentClusterNamespace = "agent-install.openshift.io/clusterdeployment-namespace"
	conditionMCAvailable       = "ManagedClusterConditionAvailable"
	conditionMCJoined          = "ManagedClusterJoined"
	conditionMCImport          = "ManagedClusterImportSucceeded"
	conditionProvisioned       = "Provisioned"
)

// Condition is one status condition of any object. ObservedAt is kept out of
// the status document; diagnose and timeline use it for evidence ordering.
type Condition struct {
	Type       string    `json:"type" yaml:"type"`
	Status     string    `json:"status" yaml:"status"`
	Reason     string    `json:"reason,omitempty" yaml:"reason,omitempty"`
	Message    string    `json:"message,omitempty" yaml:"message,omitempty"`
	ObservedAt time.Time `json:"-" yaml:"-"`
}

// NodeStatus is one node allocated to a request.
type NodeStatus struct {
	Name        string `json:"name" yaml:"name"`
	Group       string `json:"group,omitempty" yaml:"group,omitempty"`
	BMH         string `json:"bmh,omitempty" yaml:"bmh,omitempty"`
	Hostname    string `json:"hostname,omitempty" yaml:"hostname,omitempty"`
	Phase       string `json:"phase,omitempty" yaml:"phase,omitempty"`
	Provisioned string `json:"provisioned,omitempty" yaml:"provisioned,omitempty"`
	Message     string `json:"message,omitempty" yaml:"message,omitempty"`
}

// InstallStatus is the AgentClusterInstall progress.
type InstallStatus struct {
	State     string `json:"state" yaml:"state"`
	StateInfo string `json:"stateInfo,omitempty" yaml:"stateInfo,omitempty"`
	Percent   int64  `json:"percent" yaml:"percent"`
}

// AgentStatus is one assisted-installer Agent.
type AgentStatus struct {
	Name     string `json:"name" yaml:"name"`
	Hostname string `json:"hostname,omitempty" yaml:"hostname,omitempty"`
	State    string `json:"state,omitempty" yaml:"state,omitempty"`
	Stage    string `json:"stage,omitempty" yaml:"stage,omitempty"`
}

// ManagedClusterStatus is the ACM import state.
type ManagedClusterStatus struct {
	Available       string `json:"available" yaml:"available"`
	Joined          string `json:"joined" yaml:"joined"`
	ImportSucceeded string `json:"importSucceeded,omitempty" yaml:"importSucceeded,omitempty"`
	ImportReason    string `json:"importReason,omitempty" yaml:"importReason,omitempty"`
	ImportMessage   string `json:"importMessage,omitempty" yaml:"importMessage,omitempty"`
	Guidance        string `json:"guidance,omitempty" yaml:"guidance,omitempty"`
	TemplateID      string `json:"templateId,omitempty" yaml:"templateId,omitempty"`
}

// reasonMCImportPending is the condition reason ACM sets while the import has
// simply not started yet. It reports the condition as False, but nothing has
// failed: the import waits for the spoke API to answer.
const reasonMCImportPending = "ManagedClusterWaitForImporting"

// ImportFailed reports whether ACM has failed to import the cluster, which
// leaves the ProvisioningRequest short of ConfigurationApplied. A condition
// that is False only because the import is still waiting is not a failure;
// during a normal install it stays that way for the whole installation.
func (m *ManagedClusterStatus) ImportFailed() bool {
	return m.ImportSucceeded == string(metav1.ConditionFalse) && m.ImportReason != reasonMCImportPending
}

// issue is the shortest useful reason the import is stuck.
func (m *ManagedClusterStatus) issue() string {
	if m.Guidance != "" {
		return m.Guidance
	}
	if m.ImportMessage != "" {
		return m.ImportMessage
	}
	return "the hub did not import the cluster"
}

// dialTarget picks the address out of a client-go dial error, such as
// "dial tcp 192.0.2.10:6443: i/o timeout".
var dialTarget = regexp.MustCompile(`dial tcp (\S+?): `)

// importGuidance turns a failed import into the next step. A dial timeout is
// the common case: the hub cannot reach the spoke API, usually because the API
// name or VIP does not answer on the node.
func importGuidance(message string) string {
	if strings.Contains(message, "no such host") {
		return "the spoke API name does not resolve; check DNS with `ocloud lab dns-check`"
	}
	if m := dialTarget.FindStringSubmatch(message); m != nil {
		return fmt.Sprintf("the hub cannot reach the spoke API at %s; check DNS and VIPs with `ocloud lab dns-check`", m[1])
	}
	return ""
}

// provisionRaw keeps the objects GetProvisionStatus already read so diagnose
// and timeline do not repeat the dependency-chain calls.
type provisionRaw struct {
	request             *unstructured.Unstructured
	nodeAllocation      *unstructured.Unstructured
	clusterInstance     *unstructured.Unstructured
	agentClusterInstall *unstructured.Unstructured
	agents              []unstructured.Unstructured
	managedCluster      *unstructured.Unstructured
}

// ProvisionStatus is everything `provision status` shows for one request.
type ProvisionStatus struct {
	ProvisionSummary `json:",inline" yaml:",inline"`
	ZTPStatus        string                `json:"ztpStatus,omitempty" yaml:"ztpStatus,omitempty"`
	NodeClusterID    string                `json:"nodeClusterId,omitempty" yaml:"nodeClusterId,omitempty"`
	Conditions       []Condition           `json:"conditions,omitempty" yaml:"conditions,omitempty"`
	Nodes            []NodeStatus          `json:"nodes,omitempty" yaml:"nodes,omitempty"`
	NodeAllocation   []Condition           `json:"nodeAllocation,omitempty" yaml:"nodeAllocation,omitempty"`
	ClusterInstance  []Condition           `json:"clusterInstance,omitempty" yaml:"clusterInstance,omitempty"`
	Install          *InstallStatus        `json:"install,omitempty" yaml:"install,omitempty"`
	Agents           []AgentStatus         `json:"agents,omitempty" yaml:"agents,omitempty"`
	ManagedCluster   *ManagedClusterStatus `json:"managedCluster,omitempty" yaml:"managedCluster,omitempty"`
	Warnings         []string              `json:"warnings,omitempty" yaml:"warnings,omitempty"`
	raw              *provisionRaw
}

// Progress is a one-line digest; the watch prints a line when it changes.
func (s *ProvisionStatus) Progress() string {
	line := fmt.Sprintf("%s: %s", s.Phase, s.Details)
	if s.Install != nil {
		line += fmt.Sprintf(" | install %s %d%%", s.Install.State, s.Install.Percent)
	}
	if s.ManagedCluster != nil {
		line += " | managed cluster available=" + s.ManagedCluster.Available
		if s.ManagedCluster.ImportFailed() {
			line += " | import failed: " + s.ManagedCluster.issue()
		}
	}
	return line
}

// ErrProvisionNotFound means there is no ProvisioningRequest by that name.
var ErrProvisionNotFound = errors.New("ProvisioningRequest not found")

// GetProvisionStatus gathers the request and the objects it created. Objects
// that do not exist yet are left out; read errors become warnings.
func GetProvisionStatus(ctx context.Context, dyn dynamic.Interface, id string, p version.Profile) (*ProvisionStatus, error) {
	pr, err := dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, id, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("%s: %w", id, ErrProvisionNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("reading ProvisioningRequest %s: %w", id, err)
	}
	s := &ProvisionStatus{
		ProvisionSummary: summarize(pr),
		ZTPStatus:        str(pr, "status", "extensions", "clusterDetails", "ztpStatus"),
		NodeClusterID:    str(pr, "status", "provisioningStatus", "provisionedResources", "oCloudNodeClusterId"),
		Conditions:       conditionsOf(pr),
		raw:              &provisionRaw{request: pr},
	}
	g := gatherer{ctx: ctx, dyn: dyn, status: s}
	s.Nodes = g.nodes(pr)
	if nar := g.get(kube.GVRNodeAllocationRequest, "", id, true); nar != nil {
		s.NodeAllocation = conditionsOf(nar)
		s.raw.nodeAllocation = nar
	}
	cluster := s.Cluster
	if cluster == "" {
		return s, nil
	}
	if ci := g.get(kube.GVRClusterInstance, cluster, cluster, false); ci != nil {
		s.ClusterInstance = conditionsOf(ci)
		s.raw.clusterInstance = ci
	}
	if aci := g.first(kube.GVRAgentClusterInstall, cluster, ""); aci != nil {
		s.raw.agentClusterInstall = aci
		pct, _, _ := unstructured.NestedInt64(aci.Object, "status", "progress", "totalPercentage")
		s.Install = &InstallStatus{
			State:     str(aci, "status", "debugInfo", "state"),
			StateInfo: str(aci, "status", "debugInfo", "stateInfo"),
			Percent:   pct,
		}
	}
	agents := g.list(kube.GVRAgent, "", labelAgentClusterNamespace+"="+cluster)
	s.raw.agents = agents
	for _, a := range agents {
		hostname := str(&a, "spec", "hostname")
		if hostname == "" {
			hostname = str(&a, "status", "inventory", "hostname")
		}
		s.Agents = append(s.Agents, AgentStatus{
			Name:     a.GetName(),
			Hostname: hostname,
			State:    str(&a, "status", "debugInfo", "state"),
			Stage:    str(&a, "status", "progress", "currentStage"),
		})
	}
	if mc := g.get(kube.GVRManagedCluster, "", cluster, false); mc != nil {
		s.raw.managedCluster = mc
		status := &ManagedClusterStatus{
			Available:  conditionStatus(mc, conditionMCAvailable),
			Joined:     conditionStatus(mc, conditionMCJoined),
			TemplateID: mc.GetLabels()[p.TemplateIDLabel],
		}
		if c := findCondition(mc, conditionMCImport); c != nil {
			status.ImportSucceeded, _ = c["status"].(string)
			status.ImportReason, _ = c["reason"].(string)
			status.ImportMessage, _ = c["message"].(string)
			if status.ImportFailed() {
				status.Guidance = importGuidance(status.ImportMessage)
			}
		}
		s.ManagedCluster = status
	}
	return s, nil
}

// gatherer reads optional objects, turning errors other than NotFound into
// warnings on the status.
type gatherer struct {
	ctx    context.Context
	dyn    dynamic.Interface
	status *ProvisionStatus
}

func (g gatherer) warn(what string, err error) {
	g.status.Warnings = append(g.status.Warnings, fmt.Sprintf("%s: %v", what, err))
}

// get reads one object. With anyNamespace it finds the object by name in
// every namespace (NodeAllocationRequests live in the operator namespace).
func (g gatherer) get(gvr schema.GroupVersionResource, ns, name string, anyNamespace bool) *unstructured.Unstructured {
	if anyNamespace {
		for _, u := range g.list(gvr, "", "") {
			if u.GetName() == name {
				return &u
			}
		}
		return nil
	}
	u, err := g.dyn.Resource(gvr).Namespace(ns).Get(g.ctx, name, metav1.GetOptions{})
	if err != nil {
		if !apierrors.IsNotFound(err) {
			g.warn(gvr.Resource+" "+name, err)
		}
		return nil
	}
	return u
}

func (g gatherer) first(gvr schema.GroupVersionResource, ns, selector string) *unstructured.Unstructured {
	if items := g.list(gvr, ns, selector); len(items) > 0 {
		return &items[0]
	}
	return nil
}

func (g gatherer) list(gvr schema.GroupVersionResource, ns, selector string) []unstructured.Unstructured {
	list, err := g.dyn.Resource(gvr).Namespace(ns).List(g.ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		// A CRD that is not installed is not a problem worth reporting.
		if !apierrors.IsNotFound(err) {
			g.warn(gvr.Resource, err)
		}
		return nil
	}
	items := list.Items
	sort.Slice(items, func(i, j int) bool { return items[i].GetName() < items[j].GetName() })
	return items
}

// nodes joins the AllocatedNodes of the request with the host map and
// resource phases in the request status.
func (g gatherer) nodes(pr *unstructured.Unstructured) []NodeStatus {
	hosts := allocatedNodeHosts(pr)
	phases := map[string]string{}
	resources, _, _ := unstructured.NestedSlice(pr.Object, "status", "extensions", "infrastructureResourceStatuses")
	for _, r := range resources {
		if m, ok := r.(map[string]any); ok {
			id, _ := m["resourceId"].(string)
			phases[id], _ = m["resourceProvisioningPhase"].(string)
		}
	}

	allocated, err := ListAllocatedNodes(g.ctx, g.dyn, pr.GetName())
	if err != nil {
		g.warn("allocatednodes", err)
	}
	var out []NodeStatus
	seen := map[string]bool{}
	for _, an := range allocated {
		name := an.Name
		seen[name] = true
		out = append(out, NodeStatus{
			Name:        name,
			Group:       an.Group,
			BMH:         an.BMH,
			Hostname:    hosts[name],
			Phase:       phases[name],
			Provisioned: an.Provisioned,
			Message:     an.Message,
		})
	}
	// Nodes the request knows of but whose AllocatedNode is gone or hidden.
	for name, host := range hosts {
		if !seen[name] {
			out = append(out, NodeStatus{Name: name, Hostname: host, Phase: phases[name]})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func conditionsOf(u *unstructured.Unstructured) []Condition {
	raw, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	out := make([]Condition, 0, len(raw))
	for _, r := range raw {
		m, ok := r.(map[string]any)
		if !ok {
			continue
		}
		c := Condition{}
		c.Type, _ = m["type"].(string)
		c.Status, _ = m["status"].(string)
		c.Reason, _ = m["reason"].(string)
		c.Message, _ = m["message"].(string)
		if ts, _ := m["lastTransitionTime"].(string); ts != "" {
			c.ObservedAt, _ = time.Parse(time.RFC3339, ts)
		}
		out = append(out, c)
	}
	return out
}

func conditionStatus(u *unstructured.Unstructured, condType string) string {
	if c := findCondition(u, condType); c != nil {
		if s, ok := c["status"].(string); ok {
			return s
		}
	}
	return string(metav1.ConditionUnknown)
}

// WatchOptions configures WatchProvision.
type WatchOptions struct {
	Interval time.Duration
	// Grace is how long a request may stay failed before the watch gives
	// up. O-Cloud Manager retries failed requests once the cause is fixed.
	Grace time.Duration
	// Timeout bounds the whole watch; zero means no limit.
	Timeout time.Duration
	// Warn receives the reads that failed and are being retried.
	Warn func(string)
	// Observe, when set, receives every status read, changed or not, so a
	// caller can time conditions that change without changing Progress.
	Observe func(*ProvisionStatus)
}

// WatchProvision polls a request until it is fulfilled, failed for longer
// than the grace period, deleted, or the timeout expires. report is called
// with every status whose Progress changed.
func WatchProvision(ctx context.Context, dyn dynamic.Interface, id string, p version.Profile, opts WatchOptions, report func(*ProvisionStatus)) (*ProvisionStatus, error) {
	if opts.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
	}
	var (
		w      watchState
		last   string
		failed failures
		seen   *ProvisionStatus // the latest status read
	)
	for {
		s, err := GetProvisionStatus(ctx, dyn, id, p)
		switch {
		case err == nil:
			failed.ok()
			seen = s
			if opts.Observe != nil {
				opts.Observe(s)
			}
			if p := s.Progress(); p != last {
				report(s)
				last = p
			}
			if done, err := w.step(s.Phase, time.Now(), opts.Grace); done {
				return s, err
			}
		case !failed.tolerate(ctx, err, opts.Warn):
			return seen, err
		}
		select {
		case <-ctx.Done():
			if seen == nil {
				return nil, fmt.Errorf("stopped watching %s: %w", id, ctx.Err())
			}
			return seen, fmt.Errorf("stopped watching %s in phase %s: %w", id, seen.Phase, ctx.Err())
		case <-time.After(opts.Interval):
		}
	}
}

// watchState decides when a watch ends. It only tracks how long the request
// has been failed.
type watchState struct {
	failedSince time.Time
}

func (w *watchState) step(phase Phase, now time.Time, grace time.Duration) (bool, error) {
	if phase != PhaseFailed {
		w.failedSince = time.Time{}
	}
	switch phase {
	case PhaseFulfilled:
		return true, nil
	case PhaseDeleting:
		return true, errors.New("the ProvisioningRequest is being deleted")
	case PhaseFailed:
		if w.failedSince.IsZero() {
			w.failedSince = now
		}
		if now.Sub(w.failedSince) >= grace {
			return true, fmt.Errorf("the ProvisioningRequest has been failed for %s", grace)
		}
	}
	return false, nil
}
