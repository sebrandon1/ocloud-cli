package ocloud

import (
	"context"
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

// Defaults for hub install, matching the values O-Cloud Manager is published
// with on the Red Hat catalogs.
const (
	DefaultInstallChannel         = "stable"
	DefaultInstallSource          = "redhat-operators"
	DefaultInstallSourceNamespace = "openshift-marketplace"
	DefaultInstallApproval        = "Automatic"

	ocmPackage = "o-cloud-manager"
)

// InstallOptions configures InstallOCM.
type InstallOptions struct {
	Namespace       string
	Channel         string
	Source          string
	SourceNamespace string
	Approval        string
	DryRun          bool
}

// ApplyDefaults fills the catalog values the user did not set.
func (o *InstallOptions) ApplyDefaults() {
	if o.Channel == "" {
		o.Channel = DefaultInstallChannel
	}
	if o.Source == "" {
		o.Source = DefaultInstallSource
	}
	if o.SourceNamespace == "" {
		o.SourceNamespace = DefaultInstallSourceNamespace
	}
	if o.Approval == "" {
		o.Approval = DefaultInstallApproval
	}
}

// InstallOCM creates the Namespace, OperatorGroup and Subscription that let
// OLM install the O-Cloud Manager operator. It is idempotent: a rerun reports
// the objects unchanged, and DryRun writes nothing.
func InstallOCM(ctx context.Context, c *kube.Clients, opts InstallOptions) ([]Result, error) {
	opts.ApplyDefaults()
	if opts.Namespace == "" {
		return nil, fmt.Errorf("namespace is required")
	}
	if opts.Approval != "Automatic" && opts.Approval != "Manual" {
		return nil, fmt.Errorf("approval %q is not Automatic or Manual", opts.Approval)
	}

	var results []Result
	ns, err := ensureNamespace(ctx, c, opts.Namespace, opts.DryRun)
	results = append(results, ns)
	if err != nil {
		return results, err
	}

	// Only one OperatorGroup may exist in a namespace. Refuse to work around
	// one we do not manage rather than deleting or rewriting it.
	groups, err := c.Dyn.Resource(kube.GVROperatorGroup).Namespace(opts.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return results, fmt.Errorf("listing OperatorGroups in %s: %w", opts.Namespace, err)
	}
	for _, group := range groups.Items {
		if group.GetName() != opts.Namespace {
			return results, fmt.Errorf(
				"namespace %s already has OperatorGroup %s; refusing to change it", opts.Namespace, group.GetName())
		}
	}

	og, err := Upsert(ctx, c.Dyn, kube.GVROperatorGroup, operatorGroup(opts.Namespace), UpsertOptions{
		DryRun: opts.DryRun,
		Same:   sameOperatorGroup(opts.Namespace),
	})
	results = append(results, og)
	if err != nil {
		return results, err
	}

	sub, err := Upsert(ctx, c.Dyn, kube.GVRSubscription, subscription(opts), UpsertOptions{DryRun: opts.DryRun})
	results = append(results, sub)
	if err != nil {
		return results, err
	}
	return results, nil
}

// operatorGroup is the all-namespaces group OLM needs for this operator, which
// only supports the AllNamespaces install mode.
func operatorGroup(namespace string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "operators.coreos.com/v1",
		"kind":       "OperatorGroup",
		"metadata": map[string]any{
			"name":      namespace,
			"namespace": namespace,
		},
		"spec": map[string]any{},
	}}
}

// sameOperatorGroup reports the existing group as matching only when it also
// targets every namespace. An existing group with its own target namespaces is
// refused: changing it would alter what OLM watches for other operators.
func sameOperatorGroup(namespace string) func(existing, desired *unstructured.Unstructured) (bool, error) {
	return func(existing, _ *unstructured.Unstructured) (bool, error) {
		spec, _, _ := unstructured.NestedMap(existing.Object, "spec")
		if targets, ok := spec["targetNamespaces"].([]any); ok && len(targets) > 0 {
			return false, fmt.Errorf(
				"namespace %s already has an OperatorGroup that targets specific namespaces; refusing to change it",
				namespace)
		}
		return true, nil
	}
}

func subscription(opts InstallOptions) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "operators.coreos.com/v1alpha1",
		"kind":       "Subscription",
		"metadata": map[string]any{
			"name":      ocmPackage,
			"namespace": opts.Namespace,
		},
		"spec": map[string]any{
			"name":                ocmPackage,
			"channel":             opts.Channel,
			"source":              opts.Source,
			"sourceNamespace":     opts.SourceNamespace,
			"installPlanApproval": opts.Approval,
		},
	}}
}

// WaitForOCM follows the o-cloud-manager CSV to Succeeded and then the
// Inventory CR to Ready, reporting each phase change.
func WaitForOCM(ctx context.Context, dyn dynamic.Interface, namespace string, interval, timeout time.Duration, report func(string)) (*Component, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if interval <= 0 {
		interval = 5 * time.Second
	}
	if report == nil {
		report = func(string) {}
	}
	line := func(msg string) { report(msg) }

	last := ""
	var comp Component
	for {
		c, _ := DetectOCM(ctx, dyn)
		comp = c
		msg := "waiting for the o-cloud-manager CSV"
		if c.Found {
			msg = fmt.Sprintf("CSV %s %s", c.Version, c.Phase)
		}
		if msg != last {
			line(msg)
			last = msg
		}
		if c.Found && c.Phase == "Succeeded" {
			break
		}
		select {
		case <-ctx.Done():
			return &comp, fmt.Errorf("the O-Cloud Manager CSV did not reach Succeeded within %s", timeout)
		case <-time.After(interval):
		}
	}

	for {
		inventory, err := FindInventory(ctx, dyn, namespace, "")
		if err == nil {
			r := ReportInventory(inventory)
			if r.Reason != last {
				line(r.Reason)
				last = r.Reason
			}
			if r.Ready {
				return &comp, nil
			}
		}
		select {
		case <-ctx.Done():
			return &comp, fmt.Errorf("the Inventory did not become ready within %s", timeout)
		case <-time.After(interval):
		}
	}
}
