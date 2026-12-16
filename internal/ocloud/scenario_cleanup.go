package ocloud

import (
	"context"
	"fmt"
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

// Kinds `ocloud test cleanup` removes.
const (
	kindNodeAllocationRequest = "NodeAllocationRequest"
	kindAllocatedNode         = "AllocatedNode"
	kindClusterTemplate       = "ClusterTemplate"
)

// ActionDeleting reports an object whose deletion has already started.
const ActionDeleting Action = "already deleting"

// Leftover is one object `ocloud test cleanup` would delete, and why.
type Leftover struct {
	Kind      string `json:"kind" yaml:"kind"`
	Namespace string `json:"namespace,omitempty" yaml:"namespace,omitempty"`
	Name      string `json:"name" yaml:"name"`
	Reason    string `json:"reason" yaml:"reason"`
	// Deleting means the API server is already removing it.
	Deleting bool `json:"deleting,omitempty" yaml:"deleting,omitempty"`
}

// CleanupOptions configures CleanupScenarios.
type CleanupOptions struct {
	// Prefix also selects requests whose cluster name, and ClusterTemplates
	// whose name, starts with it. Empty selects only labeled requests.
	Prefix string
	DryRun bool
	// Wait waits for each deleted request to be gone and its hosts free.
	Wait     bool
	Interval time.Duration
	Timeout  time.Duration
}

// FindLeftovers lists what earlier test runs left on the hub:
//
//   - ProvisioningRequests labeled by `ocloud test run`, or whose cluster
//     name starts with prefix
//   - NodeAllocationRequests whose ProvisioningRequest is gone (they share
//     its name)
//   - AllocatedNodes whose NodeAllocationRequest is gone
//   - with a prefix, ClusterTemplates whose name starts with it and that no
//     request kept on the hub refers to
//
// The order is the order to delete them in.
func FindLeftovers(ctx context.Context, dyn dynamic.Interface, prefix string) ([]Leftover, error) {
	prs, err := listAll(ctx, dyn, kube.GVRProvisioningRequest, "ProvisioningRequests")
	if err != nil {
		return nil, err
	}
	var out []Leftover
	prNames := map[string]bool{}
	inUse := map[string]bool{} // templateName/version of the requests that stay
	for i := range prs {
		pr := &prs[i]
		prNames[pr.GetName()] = true
		cluster := str(pr, "spec", "name")
		var reason string
		switch {
		case pr.GetLabels()[ScenarioLabel] == "true":
			reason = "created by ocloud test run (cluster " + cluster + ")"
		case prefix != "" && strings.HasPrefix(cluster, prefix):
			reason = "cluster " + cluster + " matches --prefix"
		default:
			inUse[str(pr, "spec", "templateName")+"/"+str(pr, "spec", "templateVersion")] = true
			continue
		}
		out = append(out, leftover(pr, provisioningRequestKind, reason))
	}

	nars, err := listAll(ctx, dyn, kube.GVRNodeAllocationRequest, "NodeAllocationRequests")
	if err != nil {
		return nil, err
	}
	narNames := map[string]bool{}
	for i := range nars {
		narNames[nars[i].GetName()] = true
		if !prNames[nars[i].GetName()] {
			out = append(out, leftover(&nars[i], kindNodeAllocationRequest, "its ProvisioningRequest is gone"))
		}
	}

	nodes, err := listAll(ctx, dyn, kube.GVRAllocatedNode, "AllocatedNodes")
	if err != nil {
		return nil, err
	}
	for i := range nodes {
		nar := str(&nodes[i], "spec", "nodeAllocationRequest")
		if nar != "" && !narNames[nar] {
			out = append(out, leftover(&nodes[i], kindAllocatedNode, "its NodeAllocationRequest "+nar+" is gone"))
		}
	}

	if prefix == "" {
		return out, nil
	}
	cts, err := listAll(ctx, dyn, kube.GVRClusterTemplate, "ClusterTemplates")
	if err != nil {
		return nil, err
	}
	for i := range cts {
		ct := &cts[i]
		if !strings.HasPrefix(ct.GetName(), prefix) || inUse[str(ct, "spec", "name")+"/"+str(ct, "spec", "version")] {
			continue
		}
		out = append(out, leftover(ct, kindClusterTemplate, "name matches --prefix and no remaining request uses it"))
	}
	return out, nil
}

func leftover(u *unstructured.Unstructured, kind, reason string) Leftover {
	return Leftover{
		Kind: kind, Namespace: u.GetNamespace(), Name: u.GetName(), Reason: reason,
		Deleting: u.GetDeletionTimestamp() != nil,
	}
}

func listAll(ctx context.Context, dyn dynamic.Interface, gvr schema.GroupVersionResource, what string) ([]unstructured.Unstructured, error) {
	list, err := dyn.Resource(gvr).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing %s: %w", what, err)
	}
	items := list.Items
	sort.Slice(items, func(i, j int) bool {
		if items[i].GetNamespace() != items[j].GetNamespace() {
			return items[i].GetNamespace() < items[j].GetNamespace()
		}
		return items[i].GetName() < items[j].GetName()
	})
	return items, nil
}

// CleanupScenarios deletes what FindLeftovers finds. Requests go through
// DeleteProvision, so O-Cloud Manager tears their clusters down and nothing is
// forced; objects already being deleted are left alone. It stops at the first
// error and returns what it did so far.
func CleanupScenarios(ctx context.Context, dyn dynamic.Interface, p version.Profile, opts CleanupOptions, report func(string)) ([]Result, error) {
	leftovers, err := FindLeftovers(ctx, dyn, opts.Prefix)
	if err != nil {
		return nil, err
	}
	results := make([]Result, 0, len(leftovers))
	for _, l := range leftovers {
		res := Result{Kind: l.Kind, Namespace: l.Namespace, Name: l.Name, Detail: l.Reason}
		switch {
		case l.Deleting:
			res.Action = ActionDeleting
		case opts.DryRun:
			res.Action = ActionWouldDelete
		case l.Kind == provisioningRequestKind:
			sub, err := DeleteProvision(ctx, dyn, l.Name, p, DeleteOptions{
				Wait: opts.Wait, Interval: opts.Interval, Timeout: opts.Timeout,
			}, report)
			if err != nil {
				return append(results, sub...), err
			}
			// DeleteProvision's first result is the request; keep the reason.
			res.Action = ActionDeleted
			results = append(results, res)
			if len(sub) > 1 {
				results = append(results, sub[1:]...)
			}
			continue
		default:
			if err := deleteLeftover(ctx, dyn, l); err != nil {
				return results, err
			}
			res.Action = ActionDeleted
		}
		results = append(results, res)
	}
	return results, nil
}

func deleteLeftover(ctx context.Context, dyn dynamic.Interface, l Leftover) error {
	var gvr schema.GroupVersionResource
	switch l.Kind {
	case kindNodeAllocationRequest:
		gvr = kube.GVRNodeAllocationRequest
	case kindAllocatedNode:
		gvr = kube.GVRAllocatedNode
	case kindClusterTemplate:
		gvr = kube.GVRClusterTemplate
	default:
		return fmt.Errorf("cannot delete a %s", l.Kind)
	}
	err := dyn.Resource(gvr).Namespace(l.Namespace).Delete(ctx, l.Name, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("deleting %s %s/%s: %w", l.Kind, l.Namespace, l.Name, err)
	}
	return nil
}
