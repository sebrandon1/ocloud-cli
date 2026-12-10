package ocloud

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"
	sigsyaml "sigs.k8s.io/yaml"

	"github.com/sebrandon1/go-toolbox/yamlx"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
	"github.com/sebrandon1/ocloud-cli/internal/redfish"
)

const (
	bmhAPIVersion = "metal3.io/v1alpha1"
	nmstateKey    = "nmstate"
	// networkDataKey is the key Metal3 reads from the Secret named by
	// preprovisioningNetworkDataName when it builds the inspection image.
	// nmstate is kept as well for consumers that use that name.
	networkDataKey = "networkData"

	labelResourcePool = version.LabelResourcePool
	labelServerID     = "resourceselector.clcm.openshift.io/server-id"
	labelServerType   = "resourceselector.clcm.openshift.io/server-type"
	labelBootIface    = version.LabelBootInterface
	annoDescription   = "resourceinfo.clcm.openshift.io/description"
	annoManageHost    = "bmac.agent-install.openshift.io/allow-provisioned-host-management"
)

// ServerConfig describes one bare-metal host in lab.yaml.
type ServerConfig struct {
	Name           string         `json:"name" yaml:"name"`
	Description    string         `json:"description,omitempty" yaml:"description,omitempty"`
	ServerType     string         `json:"serverType,omitempty" yaml:"serverType,omitempty"`
	BootMACAddress string         `json:"bootMACAddress,omitempty" yaml:"bootMACAddress,omitempty"`
	BootInterface  string         `json:"bootInterface,omitempty" yaml:"bootInterface,omitempty"`
	BMC            BMCConfig      `json:"bmc" yaml:"bmc"`
	Network        *NetworkConfig `json:"network,omitempty" yaml:"network,omitempty"`
}

// BMCConfig points at the BMC and the credentials file.
type BMCConfig struct {
	Address         string `json:"address" yaml:"address"`
	CredentialsFile string `json:"credentialsFile" yaml:"credentialsFile"`
	InsecureTLS     bool   `json:"insecureTLS,omitempty" yaml:"insecureTLS,omitempty"`
}

// NetworkConfig describes the static inspection network.
type NetworkConfig struct {
	NodeIP       string   `json:"nodeIP" yaml:"nodeIP"`
	PrefixLength int      `json:"prefixLength" yaml:"prefixLength"`
	Gateway      string   `json:"gateway" yaml:"gateway"`
	DNS          []string `json:"dns" yaml:"dns"`
}

// BMCCredentials is the content of the credentials file.
type BMCCredentials struct {
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

// Server is a row of `server list`.
type Server struct {
	Namespace string `json:"namespace" yaml:"namespace"`
	Name      string `json:"name" yaml:"name"`
	Pool      string `json:"pool,omitempty" yaml:"pool,omitempty"`
	Type      string `json:"type,omitempty" yaml:"type,omitempty"`
	State     string `json:"state,omitempty" yaml:"state,omitempty"`
	Online    bool   `json:"online" yaml:"online"`
	PoweredOn bool   `json:"poweredOn" yaml:"poweredOn"`
	Error     string `json:"error,omitempty" yaml:"error,omitempty"`
}

// Validate checks one server entry.
func (s *ServerConfig) Validate() error {
	if s.Name == "" {
		return fmt.Errorf("name is required")
	}
	if errs := validation.IsDNS1123Subdomain(s.Name); len(errs) > 0 {
		return fmt.Errorf("name %q is not valid: %s", s.Name, errs[0])
	}
	if s.BMC.Address == "" {
		return fmt.Errorf("name %q: bmc.address is required", s.Name)
	}
	if s.BMC.CredentialsFile == "" {
		return fmt.Errorf("name %q: bmc.credentialsFile is required", s.Name)
	}
	if s.BootMACAddress == "" && s.BootInterface == "" {
		return fmt.Errorf("name %q: one of bootMACAddress or bootInterface is required", s.Name)
	}
	if s.Network != nil {
		if s.BootInterface == "" {
			return fmt.Errorf("name %q: network requires bootInterface", s.Name)
		}
		if s.Network.NodeIP == "" || s.Network.PrefixLength <= 0 || s.Network.Gateway == "" {
			return fmt.Errorf("name %q: network needs nodeIP, prefixLength and gateway", s.Name)
		}
	}
	return nil
}

// loadCredentials reads the BMC credentials file.
func loadCredentials(path string) (BMCCredentials, error) {
	var creds BMCCredentials
	if err := yamlx.LoadFile(path, &creds); err != nil {
		return creds, fmt.Errorf("reading BMC credentials %s: %w", path, err)
	}
	if creds.Username == "" || creds.Password == "" {
		return creds, fmt.Errorf("BMC credentials %s need username and password", path)
	}
	return creds, nil
}

// nmstate builds the nmstate document for the inspection network.
func (n *NetworkConfig) nmstate(iface string) (string, error) {
	doc := map[string]any{
		"interfaces": []any{map[string]any{
			"name":  iface,
			"type":  "ethernet",
			"state": "up",
			"ipv4": map[string]any{
				"enabled": true,
				"dhcp":    false,
				"address": []any{map[string]any{
					"ip": n.NodeIP, "prefix-length": n.PrefixLength,
				}},
			},
			"ipv6": map[string]any{"enabled": false},
		}},
		"routes": map[string]any{"config": []any{map[string]any{
			"destination":        "0.0.0.0/0",
			"next-hop-address":   n.Gateway,
			"next-hop-interface": iface,
			"table-id":           254,
		}}},
	}
	if len(n.DNS) > 0 {
		doc["dns-resolver"] = map[string]any{"config": map[string]any{"server": n.DNS}}
	}
	out, err := yamlx.Marshal(doc)
	if err != nil {
		return "", fmt.Errorf("building nmstate: %w", err)
	}
	return string(out), nil
}

// desiredBMH builds the BareMetalHost for a server and pool.
func desiredBMH(s *ServerConfig, pool, networkData string) *unstructured.Unstructured {
	labels := map[string]any{
		labelResourcePool: pool,
		labelServerID:     s.Name,
	}
	if s.ServerType != "" {
		labels[labelServerType] = s.ServerType
	}
	if s.BootInterface != "" {
		labels[labelBootIface] = s.BootInterface
	}
	annotations := map[string]any{annoManageHost: ""}
	if s.Description != "" {
		annotations[annoDescription] = s.Description
	}

	spec := map[string]any{
		"online": false,
		"bmc": map[string]any{
			"address":                        s.BMC.Address,
			"credentialsName":                "bmc-secret-" + s.Name,
			"disableCertificateVerification": s.BMC.InsecureTLS,
		},
		"bootMode": "UEFI",
	}
	if s.BootMACAddress != "" {
		spec["bootMACAddress"] = s.BootMACAddress
	}
	if networkData != "" {
		spec["preprovisioningNetworkDataName"] = "network-data-" + s.Name
	}

	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": bmhAPIVersion,
		"kind":       "BareMetalHost",
		"metadata": map[string]any{
			"name":        s.Name,
			"namespace":   pool,
			"labels":      labels,
			"annotations": annotations,
		},
		"spec": spec,
	}}
}

// AddServers onboards servers from lab.yaml. Names that is empty selects all.
func AddServers(ctx context.Context, c *kube.Clients, cfg *LabConfig, names []string, dryRun bool) ([]Result, error) {
	selected, err := selectServers(cfg, names)
	if err != nil {
		return nil, err
	}
	var results []Result
	for i := range selected {
		s := &selected[i]
		creds, err := loadCredentials(cfg.resolvePath(s.BMC.CredentialsFile))
		if err != nil {
			return results, err
		}
		networkData := ""
		if s.Network != nil {
			networkData, err = s.Network.nmstate(s.BootInterface)
			if err != nil {
				return results, err
			}
		}
		res, err := upsertServer(ctx, c, s, cfg.Pool.Name, creds, networkData, dryRun)
		results = append(results, res...)
		if err != nil {
			return results, err
		}
	}
	return results, nil
}

func selectServers(cfg *LabConfig, names []string) ([]ServerConfig, error) {
	if len(names) == 0 {
		if len(cfg.Servers) == 0 {
			return nil, fmt.Errorf("no servers defined in the file")
		}
		return cfg.Servers, nil
	}
	var selected []ServerConfig
	for _, name := range names {
		found := false
		for _, s := range cfg.Servers {
			if s.Name == name {
				selected = append(selected, s)
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("server %q is not defined in the file", name)
		}
	}
	return selected, nil
}

// upsertServer ensures the namespace, secrets and BMH for one server.
func upsertServer(ctx context.Context, c *kube.Clients, s *ServerConfig, pool string, creds BMCCredentials, networkData string, dryRun bool) ([]Result, error) {
	var results []Result

	if err := checkBMCConflict(ctx, c.Dyn, s, pool); err != nil {
		return results, err
	}

	res, err := ensureNamespace(ctx, c, pool, dryRun)
	results = append(results, res)
	if err != nil {
		return results, err
	}

	res, err = upsertSecret(ctx, c, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "bmc-secret-" + s.Name, Namespace: pool},
		Data: map[string][]byte{
			"username": []byte(creds.Username),
			"password": []byte(creds.Password),
		},
	}, dryRun)
	results = append(results, res)
	if err != nil {
		return results, err
	}

	if networkData != "" {
		res, err = upsertSecret(ctx, c, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "network-data-" + s.Name, Namespace: pool},
			Data: map[string][]byte{
				nmstateKey:     []byte(networkData),
				networkDataKey: []byte(networkData),
			},
		}, dryRun)
		results = append(results, res)
		if err != nil {
			return results, err
		}
	}

	res, err = upsertBMH(ctx, c.Dyn, desiredBMH(s, pool, networkData), dryRun)
	results = append(results, res)
	return results, err
}

// checkBMCConflict refuses to onboard a server whose BMC already belongs to
// another BareMetalHost. Two hosts driving one machine fight over its power
// state; the usual case is a GitOps ZTP spoke that still owns the host.
func checkBMCConflict(ctx context.Context, dyn dynamic.Interface, s *ServerConfig, pool string) error {
	want, err := redfish.Identity(s.BMC.Address)
	if err != nil {
		return fmt.Errorf("server %s: %w", s.Name, err)
	}
	list, err := dyn.Resource(kube.GVRBareMetalHost).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("listing BareMetalHosts: %w", err)
	}
	for i := range list.Items {
		other := &list.Items[i]
		if other.GetNamespace() == pool && other.GetName() == s.Name {
			continue
		}
		address, _, _ := unstructured.NestedString(other.Object, "spec", "bmc", "address")
		if got, err := redfish.Identity(address); err == nil && got == want {
			return fmt.Errorf("server %s: BareMetalHost %s/%s already uses BMC %s; tear down or remove it first",
				s.Name, other.GetNamespace(), other.GetName(), s.BMC.Address)
		}
	}
	return nil
}

func ensureNamespace(ctx context.Context, c *kube.Clients, namespace string, dryRun bool) (Result, error) {
	res := Result{Kind: "Namespace", Name: namespace, Namespace: namespace}
	_, err := c.Kube.CoreV1().Namespaces().Get(ctx, namespace, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		if dryRun {
			res.Action = "would create"
			return res, nil
		}
		if _, err := c.Kube.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: namespace},
		}, metav1.CreateOptions{}); err != nil {
			return res, fmt.Errorf("creating namespace %s: %w", namespace, err)
		}
		res.Action = "created"
		return res, nil
	case err != nil:
		return res, fmt.Errorf("reading namespace %s: %w", namespace, err)
	}
	res.Action = "unchanged"
	return res, nil
}

func upsertSecret(ctx context.Context, c *kube.Clients, desired *corev1.Secret, dryRun bool) (Result, error) {
	res := Result{Kind: "Secret", Name: desired.Name, Namespace: desired.Namespace}
	existing, err := c.Kube.CoreV1().Secrets(desired.Namespace).Get(ctx, desired.Name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		if dryRun {
			res.Action = "would create"
			return res, nil
		}
		if _, err := c.Kube.CoreV1().Secrets(desired.Namespace).Create(ctx, desired, metav1.CreateOptions{}); err != nil {
			return res, fmt.Errorf("creating secret %s/%s: %w", desired.Namespace, desired.Name, err)
		}
		res.Action = "created"
		return res, nil
	case err != nil:
		return res, fmt.Errorf("reading secret %s/%s: %w", desired.Namespace, desired.Name, err)
	}
	if reflect.DeepEqual(existing.Data, desired.Data) || sameNMState(existing.Data, desired.Data) {
		res.Action = "unchanged"
		return res, nil
	}
	if dryRun {
		res.Action = "would update"
		return res, nil
	}
	existing.Data = desired.Data
	if _, err := c.Kube.CoreV1().Secrets(desired.Namespace).Update(ctx, existing, metav1.UpdateOptions{}); err != nil {
		return res, fmt.Errorf("updating secret %s/%s: %w", desired.Namespace, desired.Name, err)
	}
	res.Action = "updated"
	return res, nil
}

// sameNMState reports that two network data Secrets differ only in how the
// nmstate document is written. Rewriting such a Secret on a provisioned host
// leaves its PreprovisioningImage out of date, which stalls Metal3 servicing.
func sameNMState(a, b map[string][]byte) bool {
	// A Secret written by an older version has only nmstate. Treat that as
	// different so it gains networkData once, then compare the documents.
	if len(a) != len(b) || len(a) == 0 || len(a) > 2 {
		return false
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			return false
		}
	}
	xDoc, ok := nmstateDoc(a)
	if !ok {
		return false
	}
	yDoc, ok := nmstateDoc(b)
	if !ok {
		return false
	}
	var x, y any
	if sigsyaml.Unmarshal(xDoc, &x) != nil || sigsyaml.Unmarshal(yDoc, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// nmstateDoc returns the nmstate document from a network data Secret,
// preferring the key Metal3 reads.
func nmstateDoc(data map[string][]byte) ([]byte, bool) {
	if doc := data[networkDataKey]; doc != nil {
		return doc, true
	}
	doc := data[nmstateKey]
	return doc, doc != nil
}

// upsertBMH creates or updates a BareMetalHost, managing only the fields
// ocloud owns so operator-added spec fields survive.
func upsertBMH(ctx context.Context, dyn dynamic.Interface, desired *unstructured.Unstructured, dryRun bool) (Result, error) {
	namespace, name := desired.GetNamespace(), desired.GetName()
	res := Result{Kind: "BareMetalHost", Name: name, Namespace: namespace}
	client := dyn.Resource(kube.GVRBareMetalHost).Namespace(namespace)

	existing, err := client.Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		if dryRun {
			res.Action = "would create"
			return res, nil
		}
		if _, err := client.Create(ctx, desired, metav1.CreateOptions{}); err != nil {
			return res, fmt.Errorf("creating BareMetalHost %s/%s: %w", namespace, name, err)
		}
		res.Action = "created"
		return res, nil
	case err != nil:
		return res, fmt.Errorf("reading BareMetalHost %s/%s: %w", namespace, name, err)
	}

	updated := existing.DeepCopy()
	backup := existing.DeepCopy()

	desiredLabels, _, _ := unstructured.NestedStringMap(desired.Object, "metadata", "labels")
	for k, v := range desiredLabels {
		labels := updated.GetLabels()
		if labels == nil {
			labels = map[string]string{}
		}
		labels[k] = v
		updated.SetLabels(labels)
	}
	desiredAnnotations, _, _ := unstructured.NestedStringMap(desired.Object, "metadata", "annotations")
	for k, v := range desiredAnnotations {
		annotations := updated.GetAnnotations()
		if annotations == nil {
			annotations = map[string]string{}
		}
		annotations[k] = v
		updated.SetAnnotations(annotations)
	}
	desiredSpec, _, _ := unstructured.NestedMap(desired.Object, "spec")
	// Power belongs to whoever drives the host now: writing the create-time
	// value would shut down a provisioned node.
	delete(desiredSpec, "online")
	for k, v := range desiredSpec {
		_ = unstructured.SetNestedField(updated.Object, v, "spec", k)
	}

	if reflect.DeepEqual(backup.Object, updated.Object) {
		res.Action = "unchanged"
		return res, nil
	}
	if dryRun {
		res.Action = "would update"
		return res, nil
	}
	if _, err := client.Update(ctx, updated, metav1.UpdateOptions{}); err != nil {
		return res, fmt.Errorf("updating BareMetalHost %s/%s: %w", namespace, name, err)
	}
	res.Action = "updated"
	return res, nil
}

// ListServers lists BareMetalHosts across namespaces, optionally by pool.
func ListServers(ctx context.Context, dyn dynamic.Interface, pool string) ([]Server, error) {
	list, err := dyn.Resource(kube.GVRBareMetalHost).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing BareMetalHosts: %w", err)
	}
	servers := make([]Server, 0, len(list.Items))
	for i := range list.Items {
		s := serverFrom(&list.Items[i])
		if pool != "" && s.Pool != pool {
			continue
		}
		servers = append(servers, s)
	}
	sort.Slice(servers, func(i, j int) bool {
		if servers[i].Namespace != servers[j].Namespace {
			return servers[i].Namespace < servers[j].Namespace
		}
		return servers[i].Name < servers[j].Name
	})
	return servers, nil
}

func serverFrom(u *unstructured.Unstructured) Server {
	s := Server{
		Namespace: u.GetNamespace(),
		Name:      u.GetName(),
		Pool:      u.GetLabels()[labelResourcePool],
		Type:      u.GetLabels()[labelServerType],
	}
	s.State, _, _ = unstructured.NestedString(u.Object, "status", "provisioning", "state")
	s.Online, _, _ = unstructured.NestedBool(u.Object, "spec", "online")
	s.PoweredOn, _, _ = unstructured.NestedBool(u.Object, "status", "poweredOn")
	s.Error, _, _ = unstructured.NestedString(u.Object, "status", "errorMessage")
	return s
}

// GetServer finds one BareMetalHost. With an empty namespace, name is
// NAMESPACE/NAME or a NAME searched for in every namespace.
func GetServer(ctx context.Context, dyn dynamic.Interface, namespace, name string) (*unstructured.Unstructured, Server, error) {
	resource := dyn.Resource(kube.GVRBareMetalHost)
	if namespace != "" {
		u, err := resource.Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, Server{}, fmt.Errorf("reading BareMetalHost %s/%s: %w", namespace, name, err)
		}
		return u, serverFrom(u), nil
	}
	u, err := FindByRef(ctx, dyn, kube.GVRBareMetalHost, "BareMetalHost", name)
	if err != nil {
		return nil, Server{}, err
	}
	return u, serverFrom(u), nil
}

// removalBlockedStates are provisioning states where deleting the BMH would disrupt
// a cluster.
var removalBlockedStates = map[string]bool{
	"provisioning":           true,
	"provisioned":            true,
	"deprovisioning":         true,
	"externally provisioned": true,
}

// RemoveServers deletes the BMHs and their secrets. Names that is empty
// selects every server in the file.
func RemoveServers(ctx context.Context, c *kube.Clients, cfg *LabConfig, names []string, dryRun bool) ([]Result, error) {
	selected, err := selectServers(cfg, names)
	if err != nil {
		return nil, err
	}
	var results []Result
	for i := range selected {
		s := &selected[i]
		res, err := removeServer(ctx, c, s, cfg.Pool.Name, dryRun)
		results = append(results, res...)
		if err != nil {
			return results, err
		}
	}
	return results, nil
}

func removeServer(ctx context.Context, c *kube.Clients, s *ServerConfig, pool string, dryRun bool) ([]Result, error) {
	var results []Result
	_, server, err := GetServer(ctx, c.Dyn, pool, s.Name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return []Result{{Kind: "BareMetalHost", Name: s.Name, Namespace: pool, Action: "not found"}}, nil
		}
		return results, err
	}
	if removalBlockedStates[server.State] {
		return results, fmt.Errorf("server %s is %s; deprovision the cluster before removing it", s.Name, server.State)
	}

	bmhRes := Result{Kind: "BareMetalHost", Name: s.Name, Namespace: pool}
	if dryRun {
		bmhRes.Action = "would delete"
	} else {
		if err := c.Dyn.Resource(kube.GVRBareMetalHost).Namespace(pool).Delete(ctx, s.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return results, fmt.Errorf("deleting BareMetalHost %s/%s: %w", pool, s.Name, err)
		}
		bmhRes.Action = "deleted"
	}
	results = append(results, bmhRes)

	for _, name := range []string{"bmc-secret-" + s.Name, "network-data-" + s.Name} {
		secretRes := Result{Kind: "Secret", Name: name, Namespace: pool}
		if dryRun {
			secretRes.Action = "would delete"
			results = append(results, secretRes)
			continue
		}
		err := c.Kube.CoreV1().Secrets(pool).Delete(ctx, name, metav1.DeleteOptions{})
		switch {
		case err == nil:
			secretRes.Action = "deleted"
		case apierrors.IsNotFound(err):
			secretRes.Action = "not found"
		default:
			results = append(results, secretRes)
			return results, fmt.Errorf("deleting secret %s/%s: %w", pool, name, err)
		}
		results = append(results, secretRes)
	}
	return results, nil
}

// WaitForAvailable polls until the BMH is available and its hardware data
// exists, reporting state transitions through progress.
func WaitForAvailable(ctx context.Context, dyn dynamic.Interface, namespace, name string, timeout time.Duration, progress func(Server)) (Server, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	lastState := ""
	for {
		_, server, err := GetServer(ctx, dyn, namespace, name)
		if err != nil {
			return Server{}, err
		}
		if server.State != lastState && progress != nil {
			progress(server)
			lastState = server.State
		}
		if server.State == "available" {
			return server, nil
		}

		select {
		case <-ctx.Done():
			return server, fmt.Errorf("timed out waiting for %s to become available (last state %q)", name, server.State)
		case <-time.After(5 * time.Second):
		}
	}
}

// ImportOptions configures `server import`.
type ImportOptions struct {
	ClusterInstanceNamespace string
	ClusterInstanceName      string
	Pool                     string
	ServerType               string
	InsecureTLS              bool
	DryRun                   bool
}

// ImportFromClusterInstance onboards the nodes of an existing ClusterInstance
// as BareMetalHosts in the target pool.
func ImportFromClusterInstance(ctx context.Context, c *kube.Clients, opts ImportOptions) ([]Result, error) {
	ci, err := c.Dyn.Resource(kube.GVRClusterInstance).Namespace(opts.ClusterInstanceNamespace).
		Get(ctx, opts.ClusterInstanceName, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("reading ClusterInstance %s/%s: %w", opts.ClusterInstanceNamespace, opts.ClusterInstanceName, err)
	}
	return importNodes(ctx, c, ci, opts, func(node map[string]any) (BMCCredentials, error) {
		return credentialsFromNode(ctx, c, node, opts.ClusterInstanceNamespace)
	})
}

// ImportFromBackup is ImportFromClusterInstance for a spoke that has been torn
// down: it reads the ClusterInstance and BMC Secrets from a `ztp backup`
// directory. The ClusterInstance names in opts are taken from the backup.
func ImportFromBackup(ctx context.Context, c *kube.Clients, dir string, opts ImportOptions) ([]Result, error) {
	b, err := LoadBackup(dir)
	if err != nil {
		return nil, err
	}
	cis := b.ofKind(kindClusterInstance)
	if len(cis) != 1 {
		return nil, fmt.Errorf("%s holds %d ClusterInstances, want one; run `ocloud ztp backup` with a directory per cluster", dir, len(cis))
	}
	opts.ClusterInstanceNamespace, opts.ClusterInstanceName = cis[0].GetNamespace(), cis[0].GetName()
	return importNodes(ctx, c, cis[0], opts, func(node map[string]any) (BMCCredentials, error) {
		return b.credentials(opts.ClusterInstanceNamespace, node)
	})
}

func importNodes(ctx context.Context, c *kube.Clients, ci *unstructured.Unstructured, opts ImportOptions,
	credentials func(node map[string]any) (BMCCredentials, error)) ([]Result, error) {
	nodes, _, _ := unstructured.NestedSlice(ci.Object, "spec", "nodes")
	if len(nodes) == 0 {
		return nil, fmt.Errorf("ClusterInstance %s/%s has no spec.nodes", opts.ClusterInstanceNamespace, opts.ClusterInstanceName)
	}

	var results []Result
	for i, raw := range nodes {
		node, ok := raw.(map[string]any)
		if !ok {
			return results, fmt.Errorf("node %d is not an object", i)
		}
		server, networkData, err := serverFromNode(node, opts)
		if err != nil {
			return results, fmt.Errorf("node %d: %w", i, err)
		}
		creds, err := credentials(node)
		if err != nil {
			return results, fmt.Errorf("node %d: %w", i, err)
		}
		res, err := upsertServer(ctx, c, server, opts.Pool, creds, networkData, opts.DryRun)
		results = append(results, res...)
		if err != nil {
			return results, err
		}
	}
	return results, nil
}

func serverFromNode(node map[string]any, opts ImportOptions) (*ServerConfig, string, error) {
	hostName, _, _ := unstructured.NestedString(node, "hostName")
	if hostName == "" {
		return nil, "", fmt.Errorf("hostName is missing")
	}
	bmcAddress, _, _ := unstructured.NestedString(node, "bmcAddress")
	if bmcAddress == "" {
		return nil, "", fmt.Errorf("hostName %q: bmcAddress is missing", hostName)
	}
	bootMAC, _, _ := unstructured.NestedString(node, "bootMACAddress")

	server := &ServerConfig{
		Name:           hostName,
		ServerType:     opts.ServerType,
		BootMACAddress: bootMAC,
		BMC:            BMCConfig{Address: bmcAddress, InsecureTLS: opts.InsecureTLS},
	}
	server.Description = fmt.Sprintf("imported from %s/%s", opts.ClusterInstanceNamespace, opts.ClusterInstanceName)

	networkData, err := nodeNMState(node)
	if err != nil {
		return nil, "", fmt.Errorf("hostName %q: %w", hostName, err)
	}
	interfaces, _, _ := unstructured.NestedSlice(node, "nodeNetwork", "interfaces")
	for _, raw := range interfaces {
		iface, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		mac, _, _ := unstructured.NestedString(iface, "macAddress")
		if mac != "" && strings.EqualFold(mac, bootMAC) {
			server.BootInterface, _, _ = unstructured.NestedString(iface, "name")
		}
	}
	return server, networkData, nil
}

// nodeNMState returns a node's nmstate document. nodeNetwork.config is an
// object in a ClusterInstance; a string is taken as the document itself.
func nodeNMState(node map[string]any) (string, error) {
	config, _, _ := unstructured.NestedFieldNoCopy(node, "nodeNetwork", "config")
	switch v := config.(type) {
	case nil:
		return "", nil
	case string:
		return v, nil
	}
	body, err := yamlx.Marshal(config)
	if err != nil {
		return "", fmt.Errorf("encoding nodeNetwork.config: %w", err)
	}
	return string(body), nil
}

func credentialsFromNode(ctx context.Context, c *kube.Clients, node map[string]any, namespace string) (BMCCredentials, error) {
	name, _, _ := unstructured.NestedString(node, "bmcCredentialsName", "name")
	if name == "" {
		return BMCCredentials{}, fmt.Errorf("bmcCredentialsName.name is missing")
	}
	secret, err := c.Kube.CoreV1().Secrets(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return BMCCredentials{}, fmt.Errorf("reading BMC secret %s/%s: %w", namespace, name, err)
	}
	creds := BMCCredentials{
		Username: string(secret.Data["username"]),
		Password: string(secret.Data["password"]),
	}
	if creds.Username == "" || creds.Password == "" {
		return creds, fmt.Errorf("BMC secret %s/%s lacks username or password", namespace, name)
	}
	return creds, nil
}
