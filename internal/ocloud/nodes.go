package ocloud

import (
	"context"
	"fmt"
	"slices"
	"sort"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

// NARInfo summarises a NodeAllocationRequest.
type NARInfo struct {
	Name        string      `json:"name" yaml:"name"`
	Namespace   string      `json:"namespace" yaml:"namespace"`
	ClusterID   string      `json:"clusterId,omitempty" yaml:"clusterId,omitempty"`
	Site        string      `json:"site,omitempty" yaml:"site,omitempty"`
	Provisioned string      `json:"provisioned" yaml:"provisioned"`
	Reason      string      `json:"reason,omitempty" yaml:"reason,omitempty"`
	Nodes       []string    `json:"nodes,omitempty" yaml:"nodes,omitempty"`
	Conditions  []Condition `json:"-" yaml:"-"`
}

// AllocatedNodeInfo summarises an AllocatedNode.
type AllocatedNodeInfo struct {
	Name        string `json:"name" yaml:"name"`
	Namespace   string `json:"namespace" yaml:"namespace"`
	NAR         string `json:"nodeAllocationRequest" yaml:"nodeAllocationRequest"`
	Group       string `json:"group,omitempty" yaml:"group,omitempty"`
	BMH         string `json:"bmh,omitempty" yaml:"bmh,omitempty"`
	Hostname    string `json:"hostname,omitempty" yaml:"hostname,omitempty"`
	HwProfile   string `json:"hwProfile,omitempty" yaml:"hwProfile,omitempty"`
	Provisioned string `json:"provisioned" yaml:"provisioned"`
	Message     string `json:"message,omitempty" yaml:"message,omitempty"`
	BMCAddress  string `json:"bmcAddress,omitempty" yaml:"bmcAddress,omitempty"`
}

// ListNARs lists NodeAllocationRequests with the nodes allocated to each.
func ListNARs(ctx context.Context, dyn dynamic.Interface) ([]NARInfo, error) {
	nars, err := dyn.Resource(kube.GVRNodeAllocationRequest).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing NodeAllocationRequests: %w", err)
	}
	nodes, err := ListAllocatedNodes(ctx, dyn, "")
	if err != nil {
		return nil, err
	}
	out := make([]NARInfo, 0, len(nars.Items))
	for i := range nars.Items {
		out = append(out, narInfo(&nars.Items[i], nodes))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// GetNAR reads one NodeAllocationRequest, in any namespace.
func GetNAR(ctx context.Context, dyn dynamic.Interface, name string) (*NARInfo, error) {
	list, err := dyn.Resource(kube.GVRNodeAllocationRequest).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing NodeAllocationRequests: %w", err)
	}
	nodes, err := ListAllocatedNodes(ctx, dyn, "")
	if err != nil {
		return nil, err
	}
	for i := range list.Items {
		if list.Items[i].GetName() == name {
			info := narInfo(&list.Items[i], nodes)
			info.Conditions = conditionsOf(&list.Items[i])
			return &info, nil
		}
	}
	return nil, fmt.Errorf("no NodeAllocationRequest %s on the hub", name)
}

func narInfo(u *unstructured.Unstructured, nodes []AllocatedNodeInfo) NARInfo {
	info := NARInfo{
		Name:      u.GetName(),
		Namespace: u.GetNamespace(),
		ClusterID: str(u, "spec", "clusterId"),
		Site:      str(u, "spec", "site"),
	}
	if names, _, _ := unstructured.NestedStringSlice(u.Object, "status", "properties", "nodeNames"); len(names) > 0 {
		info.Nodes = names
	}
	if c := findCondition(u, conditionProvisioned); c != nil {
		info.Provisioned, _ = c["status"].(string)
		info.Reason, _ = c["reason"].(string)
	}
	if len(info.Nodes) == 0 {
		for _, n := range nodes {
			if n.NAR == info.Name {
				info.Nodes = append(info.Nodes, n.Name)
			}
		}
		sort.Strings(info.Nodes)
	}
	return info
}

// ListAllocatedNodes lists AllocatedNodes, or only those of one request.
func ListAllocatedNodes(ctx context.Context, dyn dynamic.Interface, nar string) ([]AllocatedNodeInfo, error) {
	list, err := dyn.Resource(kube.GVRAllocatedNode).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing AllocatedNodes: %w", err)
	}
	out := make([]AllocatedNodeInfo, 0, len(list.Items))
	for i := range list.Items {
		info := allocatedNodeInfo(&list.Items[i])
		if nar != "" && info.NAR != nar {
			continue
		}
		out = append(out, info)
	}
	fillHostnames(ctx, dyn, out)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// fillHostnames takes missing hostnames from the ProvisioningRequests: a day-0
// install leaves AllocatedNode status.hostname empty, and the request, named
// like the node's NodeAllocationRequest, maps node names to hostnames. It is
// best effort, so a user who may not list requests still gets the nodes.
func fillHostnames(ctx context.Context, dyn dynamic.Interface, nodes []AllocatedNodeInfo) {
	if !slices.ContainsFunc(nodes, func(n AllocatedNodeInfo) bool { return n.Hostname == "" }) {
		return
	}
	prs, err := dyn.Resource(kube.GVRProvisioningRequest).List(ctx, metav1.ListOptions{})
	if err != nil {
		return
	}
	hosts := map[string]map[string]string{}
	for i := range prs.Items {
		hosts[prs.Items[i].GetName()] = allocatedNodeHosts(&prs.Items[i])
	}
	for i := range nodes {
		if nodes[i].Hostname == "" {
			nodes[i].Hostname = hosts[nodes[i].NAR][nodes[i].Name]
		}
	}
}

// allocatedNodeHosts maps a request's AllocatedNode names to hostnames.
func allocatedNodeHosts(pr *unstructured.Unstructured) map[string]string {
	hosts, _, _ := unstructured.NestedStringMap(pr.Object, "status", "extensions", "allocatedNodeHostMap")
	return hosts
}

// GetAllocatedNode reads one AllocatedNode, with its conditions.
func GetAllocatedNode(ctx context.Context, dyn dynamic.Interface, name string) (*AllocatedNodeInfo, []Condition, error) {
	list, err := dyn.Resource(kube.GVRAllocatedNode).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("listing AllocatedNodes: %w", err)
	}
	for i := range list.Items {
		if list.Items[i].GetName() == name {
			info := []AllocatedNodeInfo{allocatedNodeInfo(&list.Items[i])}
			fillHostnames(ctx, dyn, info)
			return &info[0], conditionsOf(&list.Items[i]), nil
		}
	}
	return nil, nil, fmt.Errorf("no AllocatedNode %s on the hub", name)
}

func allocatedNodeInfo(u *unstructured.Unstructured) AllocatedNodeInfo {
	info := AllocatedNodeInfo{
		Name:      u.GetName(),
		Namespace: u.GetNamespace(),
		NAR:       str(u, "spec", "nodeAllocationRequest"),
		Group:     str(u, "spec", "groupName"),
		Hostname:  str(u, "status", "hostname"),
		HwProfile: str(u, "status", "hwProfile"),
	}
	if ns, id := str(u, "spec", "hwMgrNodeNs"), str(u, "spec", "hwMgrNodeId"); ns != "" && id != "" {
		info.BMH = ns + "/" + id
	}
	info.BMCAddress = str(u, "status", "bmc", "address")
	if c := findCondition(u, conditionProvisioned); c != nil {
		info.Provisioned, _ = c["status"].(string)
		info.Message, _ = c["message"].(string)
	}
	return info
}
