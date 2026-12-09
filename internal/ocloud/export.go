package ocloud

import (
	"context"
	"fmt"
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

// ExportCredentialsPlaceholder is the credentialsFile an exported server
// gets: ocloud never exports BMC passwords, so the user points it at a
// username/password file before `server add`.
const ExportCredentialsPlaceholder = "bmc-%s.yaml"

// ExportLab reads one Location → OCloudSite → ResourcePool chain and its
// servers from the hub in the format `infra apply -f` and `server add -f`
// read. pool may be empty when the namespace holds a single ResourcePool.
// The notes say what the file still needs.
func ExportLab(ctx context.Context, dyn dynamic.Interface, namespace, pool string) (*LabConfig, []string, error) {
	pools, err := dyn.Resource(kube.GVRResourcePool).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("listing ResourcePools in %s: %w", namespace, err)
	}
	var names []string
	var chosen *unstructured.Unstructured
	for i := range pools.Items {
		names = append(names, pools.Items[i].GetName())
		if pools.Items[i].GetName() == pool || (pool == "" && len(pools.Items) == 1) {
			chosen = &pools.Items[i]
		}
	}
	sort.Strings(names)
	switch {
	case chosen == nil && pool != "":
		return nil, nil, fmt.Errorf("no ResourcePool %s in %s (found: %s)", pool, namespace, strings.Join(names, ", "))
	case chosen == nil && len(names) == 0:
		return nil, nil, fmt.Errorf("no ResourcePool in %s", namespace)
	case chosen == nil:
		return nil, nil, fmt.Errorf("%s holds several ResourcePools (%s): pass --pool", namespace, strings.Join(names, ", "))
	}

	cfg := &LabConfig{Namespace: namespace, Pool: PoolConfig{Name: chosen.GetName()}}
	cfg.Site.Name, _, _ = unstructured.NestedString(chosen.Object, "spec", "oCloudSiteName")
	cfg.Pool.Description, _, _ = unstructured.NestedString(chosen.Object, "spec", "description")
	site, err := dyn.Resource(kube.GVROCloudSite).Namespace(namespace).Get(ctx, cfg.Site.Name, metav1.GetOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("reading OCloudSite %s: %w", cfg.Site.Name, err)
	}
	cfg.Location.Name, _, _ = unstructured.NestedString(site.Object, "spec", "globalLocationName")
	cfg.Site.Description, _, _ = unstructured.NestedString(site.Object, "spec", "description")
	location, err := dyn.Resource(kube.GVRLocation).Namespace(namespace).Get(ctx, cfg.Location.Name, metav1.GetOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("reading Location %s: %w", cfg.Location.Name, err)
	}
	cfg.Location.Address, _, _ = unstructured.NestedString(location.Object, "spec", "address")
	cfg.Location.Description, _, _ = unstructured.NestedString(location.Object, "spec", "description")

	hosts, err := dyn.Resource(kube.GVRBareMetalHost).Namespace(cfg.Pool.Name).List(ctx, metav1.ListOptions{
		LabelSelector: labelResourcePool + "=" + cfg.Pool.Name,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("listing BareMetalHosts in %s: %w", cfg.Pool.Name, err)
	}
	var notes []string
	for i := range hosts.Items {
		s, note := exportServer(&hosts.Items[i])
		cfg.Servers = append(cfg.Servers, s)
		if note != "" {
			notes = append(notes, note)
		}
	}
	sort.Slice(cfg.Servers, func(i, j int) bool { return cfg.Servers[i].Name < cfg.Servers[j].Name })
	if len(cfg.Servers) > 0 {
		notes = append(notes, "each server's bmc.credentialsFile is a placeholder: ocloud never exports BMC passwords; "+
			"point it at a file with username and password before `server add`")
	}
	return cfg, notes, nil
}

// exportServer turns a BareMetalHost back into a ServerConfig.
func exportServer(bmh *unstructured.Unstructured) (ServerConfig, string) {
	labels, annotations := bmh.GetLabels(), bmh.GetAnnotations()
	name := labels[labelServerID]
	if name == "" {
		name = bmh.GetName()
	}
	s := ServerConfig{
		Name:          name,
		Description:   annotations[annoDescription],
		ServerType:    labels[labelServerType],
		BootInterface: labels[labelBootIface],
	}
	s.BootMACAddress, _, _ = unstructured.NestedString(bmh.Object, "spec", "bootMACAddress")
	s.BMC.Address, _, _ = unstructured.NestedString(bmh.Object, "spec", "bmc", "address")
	s.BMC.InsecureTLS, _, _ = unstructured.NestedBool(bmh.Object, "spec", "bmc", "disableCertificateVerification")
	s.BMC.CredentialsFile = fmt.Sprintf(ExportCredentialsPlaceholder, name)
	var note string
	if data, _, _ := unstructured.NestedString(bmh.Object, "spec", "preprovisioningNetworkDataName"); data != "" {
		note = fmt.Sprintf("server %s uses network data Secret %s/%s, which is not exported: add its network block by hand",
			name, bmh.GetNamespace(), data)
	}
	return s, note
}

// ExportHardwareProfile returns a profile as a manifest `hwprofile apply -f`
// reads: apiVersion, kind, name, namespace, labels, annotations and spec,
// without status or server-set metadata.
func ExportHardwareProfile(profile *unstructured.Unstructured) *unstructured.Unstructured {
	out := &unstructured.Unstructured{Object: map[string]any{}}
	out.SetAPIVersion(profile.GetAPIVersion())
	out.SetKind(profile.GetKind())
	out.SetName(profile.GetName())
	out.SetNamespace(profile.GetNamespace())
	if labels := profile.GetLabels(); len(labels) > 0 {
		out.SetLabels(labels)
	}
	annotations := profile.GetAnnotations()
	delete(annotations, "kubectl.kubernetes.io/last-applied-configuration")
	if len(annotations) > 0 {
		out.SetAnnotations(annotations)
	}
	if spec, ok := profile.Object["spec"]; ok {
		out.Object["spec"] = spec
	}
	return out
}
