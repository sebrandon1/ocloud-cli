package ocloud

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

// SpokeSummary is one spoke as the hub knows it. Template and TemplateID are
// set only when O-Cloud Manager provisioned the cluster through a
// ClusterTemplate. Template is the template's NAMESPACE/NAME, or the ID when
// no ClusterTemplate on the hub has it any more.
type SpokeSummary struct {
	Name       string `json:"name" yaml:"name"`
	Template   string `json:"template,omitempty" yaml:"template,omitempty"`
	TemplateID string `json:"templateId,omitempty" yaml:"templateId,omitempty"`
	Available  string `json:"available" yaml:"available"`
	Joined     string `json:"joined" yaml:"joined"`
}

// localClusterName is the ManagedCluster ACM creates for the hub itself. It
// is not a spoke, so it is left out of the list.
const localClusterName = "local-cluster"

// ListSpokes lists the hub's ManagedClusters, the ones O-Cloud Manager owns
// first. A hub that also runs plain ZTP then answers "what does O-Cloud
// Manager own" without the reader scanning the TEMPLATE column.
func ListSpokes(ctx context.Context, c *kube.Clients) ([]SpokeSummary, error) {
	list, err := c.Dyn.Resource(kube.GVRManagedCluster).List(ctx, metav1.ListOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			// No ACM on this hub: there are no spokes to report, and that is
			// not worth a warning.
			return []SpokeSummary{}, nil
		}
		return nil, fmt.Errorf("listing ManagedClusters: %w", err)
	}
	var templates map[string]string // read on the first spoke that has a template
	spokes := make([]SpokeSummary, 0, len(list.Items))
	for i := range list.Items {
		mc := &list.Items[i]
		if mc.GetName() == localClusterName {
			continue
		}
		id := mc.GetLabels()[version.LabelTemplateID]
		if id != "" && templates == nil {
			templates = templateNamesByID(ctx, c)
		}
		template := templates[id]
		if template == "" {
			template = id
		}
		spokes = append(spokes, SpokeSummary{
			Name:       mc.GetName(),
			Template:   template,
			TemplateID: id,
			Available:  conditionStatus(mc, conditionMCAvailable),
			Joined:     conditionStatus(mc, conditionMCJoined),
		})
	}
	sort.Slice(spokes, func(i, j int) bool {
		managed, other := spokes[i].Template != "", spokes[j].Template != ""
		if managed != other {
			return managed
		}
		return spokes[i].Name < spokes[j].Name
	})
	return spokes, nil
}

// templateNamesByID maps each ClusterTemplate's spec.templateId to its
// NAMESPACE/NAME. A hub without ClusterTemplates, or one the caller cannot
// list them on, gives an empty map, and spokes show the ID instead.
func templateNamesByID(ctx context.Context, c *kube.Clients) map[string]string {
	names := map[string]string{}
	list, err := c.Dyn.Resource(kube.GVRClusterTemplate).List(ctx, metav1.ListOptions{})
	if err != nil {
		return names
	}
	for i := range list.Items {
		ct := &list.Items[i]
		if id, _, _ := unstructured.NestedString(ct.Object, "spec", "templateId"); id != "" {
			names[id] = ct.GetNamespace() + "/" + ct.GetName()
		}
	}
	return names
}

// SpokeKubeconfig reads a spoke's admin kubeconfig, which the hub keeps in
// the cluster's namespace.
func SpokeKubeconfig(ctx context.Context, k kubernetes.Interface, cluster string) ([]byte, error) {
	name := cluster + "-admin-kubeconfig"
	secret, err := k.CoreV1().Secrets(cluster).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("reading Secret %s/%s: %w", cluster, name, err)
	}
	data, ok := secret.Data["kubeconfig"]
	if !ok || len(data) == 0 {
		return nil, fmt.Errorf("secret %s/%s has no kubeconfig key", cluster, name)
	}
	return data, nil
}

// RewriteServer points a kubeconfig at one node's IP instead of the API DNS
// name, keeping tls-server-name set to the DNS name. The certificate is
// still checked against that name, so a stale VIP cannot pass for the new
// cluster.
func RewriteServer(data []byte, ip string) ([]byte, error) {
	if net.ParseIP(ip) == nil {
		return nil, fmt.Errorf("%q is not an IP address", ip)
	}
	cfg, err := clientcmd.Load(data)
	if err != nil {
		return nil, fmt.Errorf("parsing kubeconfig: %w", err)
	}
	rewritten := 0
	for _, cluster := range cfg.Clusters {
		if cluster.Server == "" {
			continue
		}
		if cluster.TLSServerName == "" {
			cluster.TLSServerName = serverHost(cluster.Server)
		}
		cluster.Server = "https://" + net.JoinHostPort(ip, "6443")
		rewritten++
	}
	if rewritten == 0 {
		return nil, fmt.Errorf("the kubeconfig has no server to rewrite")
	}
	return clientcmd.Write(*cfg)
}

// serverHost returns the host of an https:// server URL.
func serverHost(server string) string {
	h := strings.TrimPrefix(server, "https://")
	h = strings.TrimPrefix(h, "http://")
	if i := strings.Index(h, "/"); i >= 0 {
		h = h[:i]
	}
	if host, _, err := net.SplitHostPort(h); err == nil {
		return host
	}
	return h
}
