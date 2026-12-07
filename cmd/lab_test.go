package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func stubDNS(t *testing.T) {
	t.Helper()
	prev := ocloud.LookupHost
	ocloud.LookupHost = func(string) ([]string, error) { return []string{"192.0.2.10"}, nil }
	t.Cleanup(func() { ocloud.LookupHost = prev })
}

func TestLabDNSCheck(t *testing.T) {
	stubDNS(t)
	out := mustRun(t, "lab", "dns-check", "--cluster", "spoke", "--domain", "example.com", "--node-ip", "192.0.2.10")
	if strings.Contains(out, "FAIL") || !strings.Contains(out, "api.spoke.example.com") {
		t.Errorf("dns-check:\n%s", out)
	}
	var checks []ocloud.Check
	if err := json.Unmarshal([]byte(mustRun(t, "lab", "dns-check", "--cluster", "spoke", "--domain", "example.com", "-o", "json")), &checks); err != nil || len(checks) != 3 {
		t.Errorf("json = %d, %v", len(checks), err)
	}
	if _, err := run(t, "lab", "dns-check", "--cluster", "spoke"); err == nil || !strings.Contains(err.Error(), "--domain") {
		t.Errorf("missing flags: %v", err)
	}
}

func TestLabExtraIPsRender(t *testing.T) {
	out := mustRun(t, "lab", "extra-ips", "--cluster", "spoke", "--ips", "192.0.2.10,192.0.2.11")
	for _, want := range []string{"kind: MachineConfig", "ip addr replace 192.0.2.10/32", "After=ovs-configuration.service"} {
		if !strings.Contains(out, want) {
			t.Errorf("render missing %q:\n%s", want, out)
		}
	}
	if _, err := run(t, "lab", "extra-ips", "--cluster", "spoke", "--ips", "nope"); err == nil {
		t.Error("bad IP: expected an error")
	}

	out = mustRun(t, "lab", "extra-ips", "--cluster", "spoke", "--ips", "192.0.2.10", "--day0")
	if !strings.Contains(out, "kind: ConfigMap") || !strings.Contains(out, "99-master-extra-ips.yaml") {
		t.Errorf("day0:\n%s", out)
	}
	var mc map[string]any
	if err := json.Unmarshal([]byte(mustRun(t, "lab", "extra-ips", "--cluster", "spoke", "--ips", "192.0.2.10", "-o", "json")), &mc); err != nil || mc["kind"] != "MachineConfig" {
		t.Errorf("json = %v, %v", mc, err)
	}
}

func TestLabExtraIPsApply(t *testing.T) {
	useClients(t, verifyHub("t"))
	// The spoke kubeconfig points at an unreachable API, so --apply fails
	// while building the client, not by changing anything.
	if _, err := run(t, "lab", "extra-ips", "--cluster", "spoke", "--ips", "192.0.2.10", "--apply"); err == nil {
		t.Error("apply with an unreachable spoke: expected an error")
	}
}

func TestLabExtraIPsApplyErrors(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no hub") }
	t.Cleanup(func() { newClients = prev })
	if _, err := run(t, "lab", "extra-ips", "--cluster", "spoke", "--ips", "192.0.2.10", "--apply"); err == nil ||
		!strings.Contains(err.Error(), "no hub") {
		t.Errorf("apply: %v", err)
	}
	if _, err := run(t, "lab", "extra-ips", "--cluster", "spoke"); err == nil || !strings.Contains(err.Error(), "--ips") {
		t.Errorf("missing ips: %v", err)
	}
}

func TestLabExtraIPsApplySuccess(t *testing.T) {
	useClients(t, verifyHub("t"))
	prev := spokeDynamic
	spoke := kubetest.Clients(nil)
	var gotCfg *rest.Config
	spokeDynamic = func(cfg *rest.Config) (dynamic.Interface, error) { gotCfg = cfg; return spoke.Dyn, nil }
	t.Cleanup(func() { spokeDynamic = prev })

	out := mustRun(t, "lab", "extra-ips", "--cluster", "spoke", "--ips", "192.0.2.10", "--apply")
	if gotCfg == nil || gotCfg.WrapTransport == nil {
		t.Error("the spoke client is not wrapped for tracing")
	}
	if !strings.Contains(out, "MachineConfig") {
		t.Errorf("apply:\n%s", out)
	}
	if _, err := spoke.Dyn.Resource(kube.GVRMachineConfig).Get(context.Background(), "99-master-extra-ips-spoke", metav1.GetOptions{}); err != nil {
		t.Errorf("MachineConfig not created: %v", err)
	}

	// A failing client builder surfaces its error.
	spokeDynamic = func(*rest.Config) (dynamic.Interface, error) { return nil, errors.New("bad kubeconfig") }
	if _, err := run(t, "lab", "extra-ips", "--cluster", "spoke", "--ips", "192.0.2.10", "--apply"); err == nil {
		t.Error("client error: expected an error")
	}
}

func TestLabExtraIPsDay0JSON(t *testing.T) {
	out := mustRun(t, "lab", "extra-ips", "--cluster", "spoke", "--ips", "192.0.2.10", "--day0", "-o", "json")
	var cm map[string]any
	if err := json.Unmarshal([]byte(out), &cm); err != nil || cm["kind"] != "ConfigMap" {
		t.Errorf("json = %v, %v", cm, err)
	}
}

func TestLabExtraIPsNoSpokeSecret(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	if _, err := run(t, "lab", "extra-ips", "--cluster", "spoke", "--ips", "192.0.2.10", "--apply"); err == nil {
		t.Error("missing spoke kubeconfig: expected an error")
	}
}
