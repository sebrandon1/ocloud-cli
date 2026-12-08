package ocloud

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
	sigsyaml "sigs.k8s.io/yaml"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func stubLookup(t *testing.T, answers map[string][]string, errs map[string]error) {
	t.Helper()
	prev := LookupHost
	LookupHost = func(host string) ([]string, error) {
		if err, ok := errs[host]; ok {
			return nil, err
		}
		if a, ok := answers[host]; ok {
			return a, nil
		}
		return nil, &netError{"no such host"}
	}
	t.Cleanup(func() { LookupHost = prev })
}

type netError struct{ msg string }

func (e *netError) Error() string { return e.msg }

const labDomain = "example.com"

func TestClusterNames(t *testing.T) {
	names := ClusterNames("spoke", labDomain)
	want := "api.spoke.example.com,api-int.spoke.example.com,console-openshift-console.apps.spoke.example.com"
	if strings.Join(names, ",") != want {
		t.Errorf("names = %v", names)
	}
}

func TestDNSCheckSNO(t *testing.T) {
	ctx := context.Background()
	stubLookup(t, map[string][]string{
		"api.spoke.example.com":                            {"192.0.2.10"},
		"api-int.spoke.example.com":                        {"192.0.2.10"},
		"console-openshift-console.apps.spoke.example.com": {"192.0.2.10"},
	}, nil)
	probe := func(context.Context, string, string) (CertInfo, error) {
		return CertInfo{NotBefore: time.Unix(1, 0), Issuer: "CN=x"}, nil
	}
	checks := DNSCheck(ctx, "spoke", labDomain, "192.0.2.10", probe)
	// Every name points at the node, so there is nothing stale to compare.
	if AnyFailed(checks) || len(checks) != 3 {
		t.Errorf("checks = %+v", checks)
	}
}

func TestDNSCheckStale(t *testing.T) {
	ctx := context.Background()
	stubLookup(t, map[string][]string{
		"api.spoke.example.com":                            {"192.0.2.99"},
		"api-int.spoke.example.com":                        {"192.0.2.99"},
		"console-openshift-console.apps.spoke.example.com": {"192.0.2.99"},
	}, nil)
	// The name serves an old certificate; the node a new one.
	probe := func(_ context.Context, addr, _ string) (CertInfo, error) {
		if strings.HasPrefix(addr, "192.0.2.99") {
			return CertInfo{NotBefore: time.Unix(1, 0), Issuer: "CN=old"}, nil
		}
		return CertInfo{NotBefore: time.Unix(2, 0), Issuer: "CN=new"}, nil
	}
	checks := DNSCheck(ctx, "spoke", labDomain, "192.0.2.10", probe)
	if got := statuses(checks); strings.Count(got, "=FAIL") != 4 || !strings.Contains(got, "api certificate=FAIL") {
		t.Errorf("checks = %s", got)
	}
}

func TestDNSCheckMultiNode(t *testing.T) {
	ctx := context.Background()
	stubLookup(t, map[string][]string{
		"api.spoke.example.com":     {"192.0.2.50"},
		"api-int.spoke.example.com": {"192.0.2.51"},
	}, nil)
	checks := DNSCheck(ctx, "spoke", labDomain, "", nil)
	if len(checks) != 3 || checks[0].Status != CheckOK || checks[1].Status != CheckOK {
		t.Errorf("checks = %+v", checks)
	}
	if checks[2].Status != CheckFail || !strings.Contains(checks[2].Detail, "does not resolve") {
		t.Errorf("missing name = %+v", checks[2])
	}
}

func TestDNSCheckErrors(t *testing.T) {
	ctx := context.Background()
	stubLookup(t, map[string][]string{"api.spoke.example.com": {}}, map[string]error{
		"api-int.spoke.example.com": errors.New("servfail"),
	})
	checks := DNSCheck(ctx, "spoke", labDomain, "", nil)
	if checks[0].Status != CheckFail || !strings.Contains(checks[0].Detail, "resolves to no address") {
		t.Errorf("empty = %+v", checks[0])
	}
	if checks[1].Status != CheckFail || !strings.Contains(checks[1].Detail, "servfail") {
		t.Errorf("error = %+v", checks[1])
	}
}

func TestStaleCertificateProbeErrors(t *testing.T) {
	ctx := context.Background()
	stubLookup(t, map[string][]string{"api.spoke.example.com": {"192.0.2.99"}}, nil)
	probe := func(context.Context, string, string) (CertInfo, error) { return CertInfo{}, errors.New("refused") }
	checks := staleCertificate(ctx, "spoke", labDomain, "192.0.2.10", probe)
	if len(checks) != 1 || checks[0].Status != CheckWarn {
		t.Errorf("checks = %+v", checks)
	}
	stubLookup(t, map[string][]string{}, nil)
	if checks := staleCertificate(ctx, "spoke", labDomain, "192.0.2.10", probe); checks != nil {
		t.Errorf("no answer = %+v", checks)
	}
}

func TestExtraIPMachineConfig(t *testing.T) {
	mc, err := ExtraIPMachineConfig("spoke", []string{"192.0.2.11", "192.0.2.10", "192.0.2.10"})
	if err != nil {
		t.Fatal(err)
	}
	if mc.GetName() != "99-master-extra-ips" ||
		mc.GetLabels()["machineconfiguration.openshift.io/role"] != "master" {
		t.Errorf("metadata = %v", mc.Object["metadata"])
	}
	// The day-0 and day-2 forms must agree on the name, or applying the day-2
	// form to a cluster provisioned with --from-dns adds a second
	// MachineConfig that declares the same unit.
	cm, err := ExtraIPsConfigMap("spoke-extra-ips", "ns", []string{"192.0.2.10"})
	if err != nil {
		t.Fatal(err)
	}
	body, _, _ := unstructured.NestedString(cm.Object, "data", "99-master-extra-ips.yaml")
	var day0 map[string]any
	if err := sigsyaml.Unmarshal([]byte(body), &day0); err != nil {
		t.Fatal(err)
	}
	if name, _, _ := unstructured.NestedString(day0, "metadata", "name"); name != mc.GetName() {
		t.Errorf("day-0 name %q != day-2 name %q", name, mc.GetName())
	}
	units, _, _ := unstructured.NestedSlice(mc.Object, "spec", "config", "systemd", "units")
	if len(units) != 1 {
		t.Fatalf("units = %v", units)
	}
	u, _ := units[0].(map[string]any)
	contents, _ := u["contents"].(string)
	for _, want := range []string{
		"After=ovs-configuration.service",
		"Before=kubelet.service",
		"TimeoutStartSec=30",
		"ip addr replace 192.0.2.10/32 dev br-ex",
		"arping -U -c 1 -w 2 -I br-ex 192.0.2.11",
	} {
		if !strings.Contains(contents, want) {
			t.Errorf("unit missing %q:\n%s", want, contents)
		}
	}
	// arping without a count never exits, and this unit runs before kubelet,
	// so an unbounded arping leaves the node without a kubelet.
	if strings.Contains(contents, "arping -U -I br-ex") {
		t.Errorf("arping without -c hangs the unit and blocks kubelet:\n%s", contents)
	}
	// Duplicates appear once.
	if strings.Count(contents, "192.0.2.10/32") != 1 {
		t.Errorf("duplicate addresses:\n%s", contents)
	}

	for _, bad := range [][]string{{"not-an-ip"}, {"192.0.2.10", "300.1.1.1"}, {}, {" "}} {
		if _, err := ExtraIPMachineConfig("spoke", bad); err == nil {
			t.Errorf("%v: expected an error", bad)
		}
	}
}

func TestExtraManifestConfigMap(t *testing.T) {
	mc, err := ExtraIPMachineConfig("spoke", []string{"192.0.2.10"})
	if err != nil {
		t.Fatal(err)
	}
	cm, err := ExtraManifestConfigMap("spoke", mc)
	if err != nil || cm.GetNamespace() != "spoke" || cm.GetName() != "extra-ips" {
		t.Fatalf("cm = %v, %v", cm, err)
	}
	data, _, _ := unstructured.NestedStringMap(cm.Object, "data")
	if !strings.Contains(data["99-master-extra-ips.yaml"], "kind: MachineConfig") {
		t.Errorf("data = %v", data)
	}
}

func TestExtraIPsFromDNS(t *testing.T) {
	stubLookup(t, map[string][]string{
		"api.spoke.example.com":                            {"192.0.2.16", "192.0.2.32"},
		"api-int.spoke.example.com":                        {"192.0.2.32"},
		"console-openshift-console.apps.spoke.example.com": {"192.0.2.48"},
	}, nil)
	ips, warnings := ExtraIPsFromDNS("spoke", labDomain, "192.0.2.16")
	if strings.Join(ips, ",") != "192.0.2.32,192.0.2.48" || len(warnings) != 0 {
		t.Errorf("ips = %v, warnings = %v", ips, warnings)
	}

	// A name that does not resolve is a warning; the rest still render.
	stubLookup(t, map[string][]string{"api.spoke.example.com": {"192.0.2.32"}}, nil)
	ips, warnings = ExtraIPsFromDNS("spoke", labDomain, "192.0.2.16")
	joined := strings.Join(warnings, "; ")
	if strings.Join(ips, ",") != "192.0.2.32" || len(warnings) != 2 ||
		!strings.Contains(joined, "console-openshift-console") || !strings.Contains(joined, "does not resolve") {
		t.Errorf("partial: ips = %v, warnings = %v", ips, warnings)
	}
}

func TestExtraIPsConfigMap(t *testing.T) {
	cm, err := ExtraIPsConfigMap("spoke-extra-ips", "oran-o2ims", []string{"192.0.2.32", "192.0.2.10", "192.0.2.32"})
	if err != nil {
		t.Fatal(err)
	}
	if cm.GetKind() != "ConfigMap" || cm.GetName() != "spoke-extra-ips" || cm.GetNamespace() != "oran-o2ims" {
		t.Errorf("configmap = %s/%s (%s)", cm.GetNamespace(), cm.GetName(), cm.GetKind())
	}
	data, _, _ := unstructured.NestedStringMap(cm.Object, "data")
	body := data[extraIPManifestsKey]
	for _, want := range []string{
		"name: 99-master-extra-ips\n",
		"ip addr replace 192.0.2.10/32",
		"ip addr replace 192.0.2.32/32",
		"After=ovs-configuration.service",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("manifest missing %q:\n%s", want, body)
		}
	}
	if _, err := ExtraIPsConfigMap("x", "ns", []string{"nope"}); err == nil {
		t.Error("invalid address: expected an error")
	}
}

func TestApplyExtraIPs(t *testing.T) {
	ctx := context.Background()
	mc, err := ExtraIPMachineConfig("spoke", []string{"192.0.2.10"})
	if err != nil {
		t.Fatal(err)
	}
	c := kubetest.Clients(nil)
	res, err := ApplyExtraIPs(ctx, c.Dyn, mc, false, time.Millisecond, time.Second, func(string) {})
	if err != nil || res.Action != "created" {
		t.Fatalf("create = %+v, %v", res, err)
	}
	if res, err := ApplyExtraIPs(ctx, c.Dyn, mc, false, time.Millisecond, time.Second, func(string) {}); err != nil || res.Action != "unchanged" {
		t.Errorf("unchanged = %+v, %v", res, err)
	}
	changed, _ := ExtraIPMachineConfig("spoke", []string{"192.0.2.11"})
	if res, err := ApplyExtraIPs(ctx, c.Dyn, changed, false, time.Millisecond, time.Second, func(string) {}); err != nil || res.Action != "updated" {
		t.Errorf("update = %+v, %v", res, err)
	}

	deny := kubetest.Clients(nil)
	d, ok := deny.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("create", "machineconfigs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("denied")
	})
	if _, err := ApplyExtraIPs(ctx, deny.Dyn, mc, false, time.Millisecond, time.Second, func(string) {}); err == nil {
		t.Error("create error: expected an error")
	}
}

// mcpObj is a master pool running rendered, built from the given sources.
func mcpObj(updated, updating, rendered string, sources ...string) *unstructured.Unstructured {
	list := []any{}
	for _, s := range sources {
		list = append(list, map[string]any{"name": s})
	}
	return kubetest.Obj("machineconfiguration.openshift.io/v1", "MachineConfigPool", "", "master", map[string]any{
		"status": map[string]any{
			"configuration": map[string]any{"name": rendered, "source": list},
			"conditions": []any{
				map[string]any{"type": "Updated", "status": updated},
				map[string]any{"type": "Updating", "status": updating},
			},
		},
	})
}

func TestWaitMasterPool(t *testing.T) {
	ctx := context.Background()
	wait := func(pool *unstructured.Unstructured, previous string) error {
		return waitMasterPool(ctx, kubetest.Clients(nil, pool).Dyn, extraIPMachineConfigName, previous,
			time.Millisecond, 20*time.Millisecond, func(string) {})
	}
	done := mcpObj("True", "False", "rendered-2", extraIPMachineConfigName)
	if err := wait(done, "rendered-1"); err != nil {
		t.Errorf("done: %v", err)
	}
	for name, err := range map[string]error{
		"not updated":          wait(mcpObj("False", "False", "rendered-2", extraIPMachineConfigName), ""),
		"still updating":       wait(mcpObj("True", "True", "rendered-2", extraIPMachineConfigName), ""),
		"change not picked up": wait(mcpObj("True", "False", "rendered-1", extraIPMachineConfigName), "rendered-1"),
		"not rendered in":      wait(mcpObj("True", "False", "rendered-1", "00-master"), ""),
	} {
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if err := waitMasterPool(ctx, kubetest.Clients(nil).Dyn, "mc", "", time.Millisecond, time.Second, func(string) {}); err == nil {
		t.Error("absent pool: expected an error")
	}
}

func TestWaitMasterPoolReadErrors(t *testing.T) {
	ctx := context.Background()
	// The API goes away during the reboot and comes back.
	c := kubetest.Clients(nil, mcpObj("True", "False", "rendered-2", extraIPMachineConfigName))
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	failures := 2
	d.PrependReactor("get", "machineconfigpools", func(k8stesting.Action) (bool, runtime.Object, error) {
		if failures == 0 {
			return false, nil, nil
		}
		failures--
		return true, nil, errors.New("connection refused")
	})
	var lines []string
	if err := waitMasterPool(ctx, c.Dyn, extraIPMachineConfigName, "", time.Millisecond, time.Second,
		func(l string) { lines = append(lines, l) }); err != nil || len(lines) != 2 || !strings.Contains(lines[0], "connection refused") {
		t.Errorf("err = %v, lines = %v", err, lines)
	}

	d.PrependReactor("get", "machineconfigpools", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewUnauthorized("expired")
	})
	if err := waitMasterPool(ctx, c.Dyn, extraIPMachineConfigName, "", time.Millisecond, time.Minute, func(string) {}); !apierrors.IsUnauthorized(err) {
		t.Errorf("unauthorized: %v", err)
	}
}

func TestApplyExtraIPsWaitsForTheChange(t *testing.T) {
	ctx := context.Background()
	mc, _ := ExtraIPMachineConfig("spoke", []string{"192.0.2.10"})
	c := kubetest.Clients(nil, mcpObj("True", "False", "rendered-1", extraIPMachineConfigName))
	// Created: the pool already lists the name in this fake, so it is done.
	if _, err := ApplyExtraIPs(ctx, c.Dyn, mc, true, time.Millisecond, time.Second, func(string) {}); err != nil {
		t.Errorf("create: %v", err)
	}
	// Updated: a pool still on the old rendered config is not done.
	changed, _ := ExtraIPMachineConfig("spoke", []string{"192.0.2.11"})
	res, err := ApplyExtraIPs(ctx, c.Dyn, changed, true, time.Millisecond, 20*time.Millisecond, func(string) {})
	if res.Action != ActionUpdated || err == nil {
		t.Errorf("stale pool: %+v, %v", res, err)
	}
	// Unchanged: nothing to render.
	if _, err := ApplyExtraIPs(ctx, c.Dyn, changed, true, time.Millisecond, time.Second, func(string) {}); err != nil {
		t.Errorf("unchanged: %v", err)
	}
}

func TestStaleCertificateSame(t *testing.T) {
	// The name resolves to another address, but that address serves the
	// node's certificate (a keepalived VIP on the node): not stale.
	ctx := context.Background()
	stubLookup(t, map[string][]string{"api.spoke.example.com": {"192.0.2.51"}}, nil)
	probe := func(context.Context, string, string) (CertInfo, error) {
		return CertInfo{NotBefore: time.Unix(5, 0), Issuer: "CN=x"}, nil
	}
	checks := staleCertificate(ctx, "spoke", labDomain, "192.0.2.10", probe)
	if len(checks) != 1 || checks[0].Status != CheckOK {
		t.Errorf("checks = %+v", checks)
	}
}

func TestApplyExtraIPsWaitError(t *testing.T) {
	mc, err := ExtraIPMachineConfig("spoke", []string{"192.0.2.10"})
	if err != nil {
		t.Fatal(err)
	}
	// No MachineConfigPool on the hub: the create works, the wait does not.
	if _, err := ApplyExtraIPs(context.Background(), kubetest.Clients(nil).Dyn, mc, true,
		time.Millisecond, time.Second, func(string) {}); err == nil {
		t.Error("wait: expected an error")
	}
}

func TestApplyExtraIPsReadError(t *testing.T) {
	mc, _ := ExtraIPMachineConfig("spoke", []string{"192.0.2.10"})
	c := kubetest.Clients(nil)
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("get", "machineconfigs", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom")
	})
	if _, err := ApplyExtraIPs(context.Background(), c.Dyn, mc, false, time.Millisecond, time.Second, func(string) {}); err == nil {
		t.Error("read error: expected an error")
	}
}
