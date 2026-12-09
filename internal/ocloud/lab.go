package ocloud

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"sort"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/go-toolbox/yamlx"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

// LookupHost resolves a name; tests replace it.
var LookupHost = net.LookupHost

// ClusterNames are the names a cluster must serve, in check order.
func ClusterNames(cluster, baseDomain string) []string {
	fqdn := clusterFQDN(cluster, baseDomain)
	return []string{
		"api." + fqdn,
		"api-int." + fqdn,
		"console-openshift-console.apps." + fqdn,
	}
}

// DNSCheck resolves the cluster's names and judges them. On an SNO
// (nodeIP given) every name must resolve to the node's address: an SNO has
// no VIPs, so a record still pointing at an old multi-node install sends
// clients to the wrong cluster. Without nodeIP (multi-node) any answer is
// accepted, since the API and ingress VIPs front the nodes.
func DNSCheck(ctx context.Context, cluster, baseDomain, nodeIP string, probe TLSProbe) []Check {
	if probe == nil {
		probe = DefaultTLSProbe
	}
	var checks []Check
	stale := 0
	for _, name := range ClusterNames(cluster, baseDomain) {
		addrs, err := LookupHost(name)
		switch {
		case err != nil:
			checks = append(checks, fail(name, "does not resolve: "+err.Error()))
			continue
		case len(addrs) == 0:
			checks = append(checks, fail(name, "resolves to no address"))
			continue
		}
		sort.Strings(addrs)
		detail := "resolves to " + strings.Join(addrs, ", ")
		if nodeIP == "" {
			checks = append(checks, ok(name, detail+" (multi-node: VIP expected)"))
			continue
		}
		if !contains(addrs, nodeIP) {
			stale++
			checks = append(checks, fail(name, detail+", but this is an SNO at "+nodeIP+"; fix the DNS record rather than pointing it at an old install"))
			continue
		}
		checks = append(checks, ok(name, detail+" (the node)"))
	}
	if nodeIP != "" && stale > 0 && baseDomain != "" {
		checks = append(checks, staleCertificate(ctx, cluster, baseDomain, nodeIP, probe)...)
	}
	return checks
}

// staleCertificate compares the certificate served on the name with the
// node's, which catches an old cluster's load balancer still answering.
func staleCertificate(ctx context.Context, cluster, baseDomain, nodeIP string, probe TLSProbe) []Check {
	apiHost := "api." + clusterFQDN(cluster, baseDomain)
	var resolved []string
	if addrs, err := LookupHost(apiHost); err == nil {
		resolved = addrs
	}
	if len(resolved) == 0 {
		return nil
	}
	viaName, errName := probe(ctx, net.JoinHostPort(resolved[0], "6443"), apiHost)
	viaNode, errNode := probe(ctx, net.JoinHostPort(nodeIP, "6443"), apiHost)
	if errName != nil || errNode != nil {
		return []Check{warn("api certificate", fmt.Sprintf("could not compare: %v / %v", errName, errNode))}
	}
	if !viaName.NotBefore.Equal(viaNode.NotBefore) || viaName.Issuer != viaNode.Issuer {
		return []Check{fail("api certificate", fmt.Sprintf(
			"%s serves notBefore=%s issuer=%q, the node at %s serves notBefore=%s issuer=%q: the name likely points at another cluster",
			resolved[0], viaName.NotBefore.UTC().Format(time.RFC3339), viaName.Issuer,
			nodeIP, viaNode.NotBefore.UTC().Format(time.RFC3339), viaNode.Issuer))}
	}
	return []Check{ok("api certificate", "the resolved address serves the node's certificate")}
}

func contains(items []string, want string) bool { return slices.Contains(items, want) }

// ExtraIPMachineConfig renders the master MachineConfig that re-adds the
// extra /32 addresses on br-ex after OVN-Kubernetes rebuilds the bridge,
// and ARPs for them so the network forgets the old MAC.
//
// The name matches the one the day-0 ConfigMap form uses, so applying this to
// a cluster provisioned with --from-dns updates that MachineConfig instead of
// adding a second one that declares the same unit.
func ExtraIPMachineConfig(cluster string, ips []string) (*unstructured.Unstructured, error) {
	return extraIPMachineConfig(extraIPMachineConfigName, cluster, ips)
}

// extraIPMachineConfigName is the MachineConfig both forms render.
const extraIPMachineConfigName = "99-master-extra-ips"

// extraIPManifestsKey is the key the MachineConfig is expected under in an
// extra-manifests ConfigMap.
const extraIPManifestsKey = "99-master-extra-ips.yaml"

// ExtraIPsConfigMap is the day-0 form of ExtraIPMachineConfig: a ConfigMap
// named cmName in the ClusterTemplate's namespace, referenced by the
// template's extraManifestsRefs. The operator copies it into the cluster
// before install, so the addresses answer before ACM imports the cluster and
// no second reboot is needed.
func ExtraIPsConfigMap(cmName, namespace string, ips []string) (*unstructured.Unstructured, error) {
	mc, err := extraIPMachineConfig(extraIPMachineConfigName, cmName, ips)
	if err != nil {
		return nil, err
	}
	body, err := yamlx.Marshal(mc.Object)
	if err != nil {
		return nil, err
	}
	return configMapObject(namespace, cmName, map[string]string{extraIPManifestsKey: string(body)}), nil
}

// ExtraIPsFromDNS resolves the names the cluster must serve and returns the
// addresses that are not the node's: on an SNO those are the API and ingress
// VIPs a multi-node DNS record still points at, which the node has to keep
// answering on. Lookup failures are warnings, so an offline render still
// works.
func ExtraIPsFromDNS(cluster, baseDomain, nodeIP string) ([]string, []string) {
	seen := map[string]bool{nodeIP: true}
	var ips, warnings []string
	for _, name := range ClusterNames(cluster, baseDomain) {
		addrs, err := LookupHost(name)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("%s does not resolve: %v", name, err))
			continue
		}
		for _, addr := range addrs {
			if !seen[addr] {
				seen[addr] = true
				ips = append(ips, addr)
			}
		}
	}
	sort.Strings(ips)
	return ips, warnings
}

func extraIPMachineConfig(mcName, desc string, ips []string) (*unstructured.Unstructured, error) {
	clean, err := validateIPs(ips)
	if err != nil {
		return nil, err
	}
	commands := make([]string, 0, len(clean))
	for _, ip := range clean {
		// arping without a count sends unsolicited ARPs forever, because
		// nothing answers for the node's own address. The unit is ordered
		// before kubelet, so a hung arping stops kubelet from ever starting.
		// The address is configured either way, so a failed gratuitous ARP
		// must not fail the unit.
		commands = append(commands, fmt.Sprintf(
			"ip addr replace %s/32 dev br-ex; arping -U -c 1 -w 2 -I br-ex %s || true", ip, ip))
	}
	unit := fmt.Sprintf(`[Unit]
Description=Extra IP addresses on br-ex for %s
After=ovs-configuration.service
Before=kubelet.service

[Service]
Type=oneshot
RemainAfterExit=yes
TimeoutStartSec=30
ExecStart=/bin/bash -c '%s'

[Install]
WantedBy=multi-user.target
`, desc, strings.Join(commands, "; "))
	mc := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "machineconfiguration.openshift.io/v1",
		"kind":       "MachineConfig",
		"metadata": map[string]any{
			"name":   mcName,
			"labels": map[string]any{"machineconfiguration.openshift.io/role": "master"},
		},
		"spec": map[string]any{
			"config": map[string]any{
				"ignition": map[string]any{"version": "3.2.0"},
				"systemd": map[string]any{
					"units": []any{map[string]any{
						"name": "extra-ips.service", "enabled": true, "contents": unit,
					}},
				},
			},
		},
	}}
	return mc, nil
}

// validateIPs parses, de-duplicates and sorts the addresses.
func validateIPs(ips []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, raw := range ips {
		ip := strings.TrimSpace(raw)
		if ip == "" {
			continue
		}
		if net.ParseIP(ip) == nil {
			return nil, fmt.Errorf("%q is not an IP address", ip)
		}
		if !seen[ip] {
			seen[ip] = true
			out = append(out, ip)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no IP addresses given")
	}
	sort.Strings(out)
	return out, nil
}

// ExtraManifestConfigMap wraps the MachineConfig for a ClusterTemplate's
// extraManifestsRefs, a day-0 change with no reboot.
func ExtraManifestConfigMap(cluster string, mc *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	body, err := yamlx.Marshal(mc.Object)
	if err != nil {
		return nil, err
	}
	return configMapObject(cluster, "extra-ips", map[string]string{"99-master-extra-ips.yaml": string(body)}), nil
}

// ApplyExtraIPs creates the MachineConfig on the spoke and waits for the
// master MachineConfigPool to finish rolling it out.
func ApplyExtraIPs(ctx context.Context, dyn dynamic.Interface, mc *unstructured.Unstructured, wait bool, interval, timeout time.Duration, report func(string)) (Result, error) {
	// The pool still says Updated until the operator notices the change, so
	// remember what it runs now. A failed read only matters if we wait.
	var before string
	if wait {
		pool, err := masterPool(ctx, dyn)
		if err != nil {
			return Result{Kind: "MachineConfig", Name: mc.GetName()}, err
		}
		before = str(pool, "status", "configuration", "name")
	}
	res, err := Upsert(ctx, dyn, kube.GVRMachineConfig, mc, UpsertOptions{DryRun: false})
	if err != nil {
		return Result{Kind: "MachineConfig", Name: mc.GetName()}, err
	}
	if !wait {
		return res, nil
	}
	// A changed MachineConfig keeps its name, so only a new rendered config
	// shows the pool has it.
	if res.Action != ActionUpdated {
		before = ""
	}
	return res, waitMasterPool(ctx, dyn, mc.GetName(), before, interval, timeout, report)
}

func masterPool(ctx context.Context, dyn dynamic.Interface) (*unstructured.Unstructured, error) {
	pool, err := dyn.Resource(kube.GVRMachineConfigPool).Get(ctx, "master", metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("reading MachineConfigPool master: %w", err)
	}
	return pool, nil
}

// waitMasterPool waits until the master pool runs a rendered config that
// includes mcName and, when previous is set, differs from it. The rollout
// reboots the node, on a single node the API too, so read errors are reported
// and retried until the timeout.
func waitMasterPool(ctx context.Context, dyn dynamic.Interface, mcName, previous string, interval, timeout time.Duration, report func(string)) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	last := ""
	say := func(line string) {
		if line != last {
			report(line)
			last = line
		}
	}
	check := func() (bool, error) {
		mcp, err := masterPool(ctx, dyn)
		if apierrors.IsNotFound(err) || apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
			return false, err
		}
		if err != nil {
			say(err.Error())
			return false, nil
		}
		updated := conditionStatus(mcp, "Updated")
		updating := conditionStatus(mcp, "Updating")
		rendered := str(mcp, "status", "configuration", "name")
		included := poolRuns(mcp, mcName) && (previous == "" || rendered != previous)
		say(fmt.Sprintf("Updated=%s Updating=%s applied=%t", updated, updating, included))
		return included && updated == string(metav1.ConditionTrue) && updating != string(metav1.ConditionTrue), nil
	}
	return poll(ctx, interval, "the master MachineConfigPool", check)
}

// poolRuns reports whether the config the pool's machines run was rendered
// from the named MachineConfig.
func poolRuns(mcp *unstructured.Unstructured, mcName string) bool {
	sources, _, _ := unstructured.NestedSlice(mcp.Object, "status", "configuration", "source")
	return slices.ContainsFunc(sources, func(s any) bool {
		m, ok := s.(map[string]any)
		return ok && m["name"] == mcName
	})
}
