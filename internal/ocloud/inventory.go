package ocloud

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

// ServerConfigNames are the per-server settings of the Inventory.
var ServerConfigNames = []string{"resourceServerConfig", "clusterServerConfig", "alarmServerConfig",
	"artifactsServerConfig", "provisioningServerConfig"}

// InventoryReport is the readable view of the Inventory CR.
type InventoryReport struct {
	Name              string      `json:"name" yaml:"name"`
	Namespace         string      `json:"namespace" yaml:"namespace"`
	CloudID           string      `json:"cloudID,omitempty" yaml:"cloudID,omitempty"`
	SMOURL            string      `json:"smoURL,omitempty" yaml:"smoURL,omitempty"`
	OAuthURL          string      `json:"oauthURL,omitempty" yaml:"oauthURL,omitempty"`
	OAuthClientSecret string      `json:"oauthClientSecretName,omitempty" yaml:"oauthClientSecretName,omitempty"`
	IngressHost       string      `json:"ingressHost,omitempty" yaml:"ingressHost,omitempty"`
	CABundleName      string      `json:"caBundleName,omitempty" yaml:"caBundleName,omitempty"`
	Servers           []string    `json:"serverConfigs,omitempty" yaml:"serverConfigs,omitempty"`
	Ready             bool        `json:"ready" yaml:"ready"`
	Reason            string      `json:"reason,omitempty" yaml:"reason,omitempty"`
	Conditions        []Condition `json:"conditions,omitempty" yaml:"conditions,omitempty"`
	Spec              any         `json:"spec,omitempty" yaml:"spec,omitempty"`
}

// FindInventory returns the Inventory CR in namespace, defaulting to the
// first one found there.
func FindInventory(ctx context.Context, dyn dynamic.Interface, namespace, name string) (*unstructured.Unstructured, error) {
	if name != "" {
		inventory, err := dyn.Resource(kube.GVRInventory).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) && namespace != "" {
			inventory, err = dyn.Resource(kube.GVRInventory).Get(ctx, name, metav1.GetOptions{})
		}
		if err != nil {
			return nil, fmt.Errorf("reading Inventory %s: %w", name, err)
		}
		return inventory, nil
	}
	list, err := dyn.Resource(kube.GVRInventory).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing Inventories: %w", err)
	}
	if len(list.Items) == 0 {
		return nil, fmt.Errorf("no Inventory in %s; is O-Cloud Manager installed?", namespace)
	}
	if len(list.Items) > 1 {
		sort.Slice(list.Items, func(i, j int) bool { return list.Items[i].GetName() < list.Items[j].GetName() })
	}
	return &list.Items[0], nil
}

// ReportInventory summarises an Inventory CR.
func ReportInventory(inventory *unstructured.Unstructured) InventoryReport {
	report := InventoryReport{
		Name:              inventory.GetName(),
		Namespace:         inventory.GetNamespace(),
		CloudID:           str(inventory, "spec", "cloudID"),
		SMOURL:            str(inventory, "spec", "smo", "url"),
		OAuthURL:          str(inventory, "spec", "smo", "oauth", "url"),
		OAuthClientSecret: str(inventory, "spec", "smo", "oauth", "clientSecretName"),
		IngressHost:       str(inventory, "spec", "ingress", "ingressHost"),
		CABundleName:      str(inventory, "spec", "caBundleName"),
		Spec:              inventory.Object["spec"],
		Conditions:        conditionsOf(inventory),
	}
	for _, name := range ServerConfigNames {
		if _, set, _ := unstructured.NestedFieldNoCopy(inventory.Object, "spec", name); set {
			report.Servers = append(report.Servers, name)
		}
	}
	report.Ready, report.Reason = inventoryReadiness(inventoryConditions(inventory))
	return report
}

func inventoryConditions(u *unstructured.Unstructured) []metav1.Condition {
	raw, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	out := make([]metav1.Condition, 0, len(raw))
	for _, r := range raw {
		m, ok := r.(map[string]any)
		if !ok {
			continue
		}
		c := metav1.Condition{}
		c.Type, _ = m["type"].(string)
		status, _ := m["status"].(string)
		c.Status = metav1.ConditionStatus(status)
		c.Reason, _ = m["reason"].(string)
		c.Message, _ = m["message"].(string)
		out = append(out, c)
	}
	return out
}

// InventoryChanges are the fields `hub inventory set` can change.
type InventoryChanges struct {
	CloudID           *string
	SMOURL            *string
	OAuthClientSecret *string
	CABundleName      *string
	IngressHost       *string
}

// IsEmpty reports whether no change was requested.
func (c InventoryChanges) IsEmpty() bool {
	return c.CloudID == nil && c.SMOURL == nil && c.OAuthClientSecret == nil && c.CABundleName == nil && c.IngressHost == nil
}

// patch is the JSON merge patch for the changes.
func (c InventoryChanges) patch() map[string]any {
	smo := map[string]any{}
	oauth := map[string]any{}
	if c.SMOURL != nil {
		smo["url"] = *c.SMOURL
	}
	if c.OAuthClientSecret != nil {
		oauth["clientSecretName"] = *c.OAuthClientSecret
	}
	if len(oauth) > 0 {
		smo["oauth"] = oauth
	}
	spec := map[string]any{}
	if c.CloudID != nil {
		spec["cloudID"] = *c.CloudID
	}
	if len(smo) > 0 {
		spec["smo"] = smo
	}
	if c.CABundleName != nil {
		spec["caBundleName"] = *c.CABundleName
	}
	if c.IngressHost != nil {
		spec["ingress"] = map[string]any{"ingressHost": *c.IngressHost}
	}
	return map[string]any{"spec": spec}
}

// DiffChanges lists the field changes that a patch would make.
func DiffChanges(inventory *unstructured.Unstructured, c InventoryChanges) []string {
	var diff []string
	add := func(path, current, next string) {
		switch current {
		case next:
		case "":
			diff = append(diff, fmt.Sprintf("+ set %s: %s", path, next))
		default:
			diff = append(diff, fmt.Sprintf("~ change %s: %s -> %s", path, current, next))
		}
	}
	if c.CloudID != nil {
		add("spec.cloudID", str(inventory, "spec", "cloudID"), *c.CloudID)
	}
	if c.SMOURL != nil {
		add("spec.smo.url", str(inventory, "spec", "smo", "url"), *c.SMOURL)
	}
	if c.OAuthClientSecret != nil {
		add("spec.smo.oauth.clientSecretName", str(inventory, "spec", "smo", "oauth", "clientSecretName"), *c.OAuthClientSecret)
	}
	if c.CABundleName != nil {
		add("spec.caBundleName", str(inventory, "spec", "caBundleName"), *c.CABundleName)
	}
	if c.IngressHost != nil {
		add("spec.ingress.ingressHost", str(inventory, "spec", "ingress", "ingressHost"), *c.IngressHost)
	}
	return diff
}

// SetInventory patches only the given fields. It returns the diff, and
// "dry run" when nothing was written.
func SetInventory(ctx context.Context, dyn dynamic.Interface, inventory *unstructured.Unstructured, c InventoryChanges, dryRun bool) ([]string, Action, error) {
	if c.IsEmpty() {
		return nil, "", fmt.Errorf("no changes given; use --smo-url, --oauth-client-secret, --ca-bundle-configmap or --ingress-host")
	}
	diff := DiffChanges(inventory, c)
	if len(diff) == 0 {
		return nil, ActionUnchanged, nil
	}
	if dryRun {
		return diff, ActionWouldUpdate, nil
	}
	body, err := json.Marshal(c.patch())
	if err != nil {
		return diff, "", err
	}
	client := dyn.Resource(kube.GVRInventory)
	_, err = client.Namespace(inventory.GetNamespace()).Patch(ctx, inventory.GetName(), types.MergePatchType, body, metav1.PatchOptions{})
	if apierrors.IsNotFound(err) && inventory.GetNamespace() != "" {
		_, err = client.Patch(ctx, inventory.GetName(), types.MergePatchType, body, metav1.PatchOptions{})
	}
	if err != nil {
		return diff, "", fmt.Errorf("patching Inventory %s: %w", inventory.GetName(), err)
	}
	return diff, ActionUpdated, nil
}

// WaitInventoryReady polls until the Inventory reports ready.
func WaitInventoryReady(ctx context.Context, dyn dynamic.Interface, namespace, name string, interval, timeout time.Duration, report func(string)) (*InventoryReport, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	last := ""
	for {
		inventory, err := FindInventory(ctx, dyn, namespace, name)
		if err != nil {
			return nil, err
		}
		r := ReportInventory(inventory)
		if line := r.Reason; line != last {
			report(line)
			last = line
		}
		if r.Ready {
			return &r, nil
		}
		select {
		case <-ctx.Done():
			return &r, fmt.Errorf("inventory %s not ready after %s: %s", r.Name, timeout, r.Reason)
		case <-time.After(interval):
		}
	}
}
