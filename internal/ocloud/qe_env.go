package ocloud

import (
	"context"
	"fmt"
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

// QESpoke is the spoke the suite runs against and the ProvisioningRequest it
// was provisioned from.
type QESpoke struct {
	Cluster string
	// Request is the ProvisioningRequest reduced to what the suite reads:
	// apiVersion, kind, metadata.name and spec.
	Request *unstructured.Unstructured
}

// QEFindSpoke finds the ProvisioningRequest the suite uses as its template:
// the one named request, or else the only one whose templateName is
// templateName (any, when templateName is empty). Its cluster is the
// clusterInstanceParameters clusterName, unless cluster is given.
func QEFindSpoke(ctx context.Context, c *kube.Clients, request, templateName, cluster string) (QESpoke, error) {
	var pr *unstructured.Unstructured
	if request != "" {
		got, err := c.Dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, request, metav1.GetOptions{})
		if err != nil {
			return QESpoke{}, fmt.Errorf("reading ProvisioningRequest %s: %w", request, err)
		}
		pr = got
	} else {
		list, err := c.Dyn.Resource(kube.GVRProvisioningRequest).List(ctx, metav1.ListOptions{})
		if err != nil {
			return QESpoke{}, fmt.Errorf("listing ProvisioningRequests: %w", err)
		}
		var matches []*unstructured.Unstructured
		for i := range list.Items {
			if _, base := SplitTemplateRef(str(&list.Items[i], "spec", "templateName")); templateName == "" || base == templateName {
				matches = append(matches, &list.Items[i])
			}
		}
		switch len(matches) {
		case 0:
			return QESpoke{}, fmt.Errorf("no ProvisioningRequest for template %q: provision a spoke first, or pass --provisioning-request", templateName)
		case 1:
			pr = matches[0]
		default:
			names := make([]string, 0, len(matches))
			for _, m := range matches {
				names = append(names, m.GetName()+" ("+str(m, "spec", "name")+")")
			}
			sort.Strings(names)
			return QESpoke{}, fmt.Errorf("several ProvisioningRequests (%s): pass --provisioning-request", strings.Join(names, ", "))
		}
	}
	if cluster == "" {
		cluster = str(pr, "spec", "templateParameters", "clusterInstanceParameters", "clusterName")
	}
	if cluster == "" {
		return QESpoke{}, fmt.Errorf("ProvisioningRequest %s has no clusterInstanceParameters.clusterName: pass --spoke", pr.GetName())
	}
	spec, _, _ := unstructured.NestedMap(pr.Object, "spec")
	return QESpoke{Cluster: cluster, Request: &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": pr.GetAPIVersion(),
		"kind":       pr.GetKind(),
		"metadata":   map[string]any{"name": pr.GetName()},
		"spec":       spec,
	}}}, nil
}
