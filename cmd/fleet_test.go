package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/version"
	"k8s.io/client-go/discovery"
	fakediscovery "k8s.io/client-go/discovery/fake"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func writeFleet(t *testing.T, hubs ...ocloud.Hub) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fleet.yaml")
	if err := (&ocloud.Fleet{Hubs: hubs}).Save(path); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFleetAddListShowRemove(t *testing.T) {
	dir := t.TempDir()
	fleetPath := filepath.Join(dir, "fleet.yaml")
	kubeconfig := filepath.Join(dir, "config")
	if err := os.WriteFile(kubeconfig, []byte("apiVersion: v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out := mustRun(t, "fleet", "add", "hub-a", "--kubeconfig", kubeconfig,
		"--labels", "region=east,tier=prod", "--fleet-file", fleetPath)
	if !strings.Contains(out, "registered hub hub-a") {
		t.Errorf("add = %s", out)
	}
	if _, err := run(t, "fleet", "add", "hub-a", "--kubeconfig", kubeconfig, "--fleet-file", fleetPath); err == nil {
		t.Error("duplicate add: expected an error")
	}
	if _, err := run(t, "fleet", "add", "hub-b", "--kubeconfig", filepath.Join(dir, "missing"), "--fleet-file", fleetPath); err == nil {
		t.Error("missing kubeconfig: expected an error")
	}

	out = mustRun(t, "fleet", "list", "--fleet-file", fleetPath, "-o", "json")
	var hubs []ocloud.Hub
	if err := json.Unmarshal([]byte(out), &hubs); err != nil || len(hubs) != 1 || hubs[0].Name != "hub-a" {
		t.Fatalf("list = %s, %v", out, err)
	}
	if hubs[0].Labels["tier"] != "prod" {
		t.Errorf("labels = %v", hubs[0].Labels)
	}

	out = mustRun(t, "fleet", "show", "hub-a", "--fleet-file", fleetPath)
	if !strings.Contains(out, "kubeconfig: "+kubeconfig) || !strings.Contains(out, "labels: region=east,tier=prod") {
		t.Errorf("show = %s", out)
	}

	out = mustRun(t, "fleet", "remove", "hub-a", "--fleet-file", fleetPath)
	if !strings.Contains(out, "removed hub hub-a") {
		t.Errorf("remove = %s", out)
	}
	if _, err := run(t, "fleet", "show", "hub-a", "--fleet-file", fleetPath); err == nil {
		t.Error("show removed hub: expected an error")
	}
}

func TestFleetStatusFanout(t *testing.T) {
	path := writeFleet(t,
		ocloud.Hub{Name: "hub-a", Kubeconfig: "a", Labels: map[string]string{"tier": "prod"}},
		ocloud.Hub{Name: "hub-b", Kubeconfig: "b", Labels: map[string]string{"tier": "dev"}},
	)
	useClients(t, fakeHub(t))

	out := mustRun(t, "fleet", "status", "--fleet-file", path, "-o", "json")
	var report ocloud.FanoutResult
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
	if report.Summary.Total != 2 || report.Summary.Passed != 2 {
		t.Errorf("summary = %+v", report.Summary)
	}
	if report.Results["hub-a"].Status != ocloud.ResultPass || report.Results["hub-b"].Status != ocloud.ResultPass {
		t.Errorf("results = %+v", report.Results)
	}

	out = mustRun(t, "fleet", "status", "--fleet-file", path, "--selector", "tier=prod", "-o", "json")
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("selector json: %v\n%s", err, out)
	}
	if report.Summary.Total != 1 {
		t.Errorf("selector summary = %+v", report.Summary)
	}
	if _, ok := report.Results["hub-a"]; !ok {
		t.Errorf("selector results = %+v", report.Results)
	}
}

func TestFleetDefaultPath(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	out := mustRun(t, "fleet", "list")
	if !strings.Contains(out, "(none)") {
		t.Errorf("list = %s", out)
	}
}

func TestFleetCommandsReadErrors(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"fleet", "list"},
		{"fleet", "show", "hub-a"},
		{"fleet", "remove", "hub-a"},
	} {
		if _, err := run(t, append(args, "--fleet-file", dir)...); err == nil {
			t.Errorf("%v: expected a read error", args)
		}
	}
	kubeconfig := filepath.Join(dir, "config")
	if err := os.WriteFile(kubeconfig, []byte("apiVersion: v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "fleet", "add", "hub-a", "--kubeconfig", kubeconfig, "--fleet-file", dir); err == nil {
		t.Error("add with a directory registry: expected an error")
	}
}

func TestFleetEmptyFanoutCommands(t *testing.T) {
	path := writeFleet(t)
	if _, err := run(t, "fleet", "doctor", "--fleet-file", path); err == nil {
		t.Error("doctor with no hubs: expected an error")
	}
	if _, err := run(t, "fleet", "acm-health", "--fleet-file", path); err == nil {
		t.Error("acm-health with no hubs: expected an error")
	}
	if _, err := run(t, "fleet", "status", "--selector", "tier in (", "--fleet-file", path); err == nil {
		t.Error("bad selector: expected an error")
	}
}

func TestFleetListHumanAndEmpty(t *testing.T) {
	path := writeFleet(t, ocloud.Hub{Name: "hub-a", Kubeconfig: "a", Labels: map[string]string{"region": "east"}})
	out := mustRun(t, "fleet", "list", "--fleet-file", path)
	if !strings.Contains(out, "hub-a") || !strings.Contains(out, "region=east") {
		t.Errorf("list = %s", out)
	}
	empty := writeFleet(t)
	out = mustRun(t, "fleet", "list", "--fleet-file", empty)
	if !strings.Contains(out, "(none)") {
		t.Errorf("empty list = %s", out)
	}
}

func TestFleetShowJSONAndMissing(t *testing.T) {
	path := writeFleet(t, ocloud.Hub{Name: "hub-a", Kubeconfig: "a"})
	out := mustRun(t, "fleet", "show", "hub-a", "--fleet-file", path, "-o", "json")
	var hub ocloud.Hub
	if err := json.Unmarshal([]byte(out), &hub); err != nil || hub.Name != "hub-a" {
		t.Errorf("show = %s, %v", out, err)
	}
	if _, err := run(t, "fleet", "show", "missing", "--fleet-file", path); err == nil {
		t.Error("show missing: expected an error")
	}
}

func TestFleetRemoveMissing(t *testing.T) {
	path := writeFleet(t)
	if _, err := run(t, "fleet", "remove", "missing", "--fleet-file", path); err == nil {
		t.Error("remove missing: expected an error")
	}
}

func TestFleetAddErrors(t *testing.T) {
	path := writeFleet(t)
	if _, err := run(t, "fleet", "add", "hub-a", "--fleet-file", path); err == nil {
		t.Error("missing kubeconfig: expected an error")
	}
	if _, err := run(t, "fleet", "add", "hub-a", "--kubeconfig", "/tmp/x", "--labels", "bad", "--fleet-file", path); err == nil {
		t.Error("bad labels: expected an error")
	}
}

func TestFleetACMHealthFanout(t *testing.T) {
	path := writeFleet(t, ocloud.Hub{Name: "hub-a", Kubeconfig: "a"})
	useClients(t, doctorHub())
	out, _ := run(t, "fleet", "acm-health", "--fleet-file", path, "-o", "json")
	var report ocloud.FanoutResult
	if err := json.Unmarshal([]byte(out), &report); err != nil || report.Summary.Total != 1 {
		t.Fatalf("acm-health = %s, %v", out, err)
	}
}

func TestFleetStatusClientError(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no hub") }
	t.Cleanup(func() { newClients = prev })
	path := writeFleet(t, ocloud.Hub{Name: "hub-a", Kubeconfig: "a"})
	out, _, err := runStreams(t, "fleet", "status", "--fleet-file", path)
	if ExitCode(err) != 1 {
		t.Fatalf("exit = %d, err = %v", ExitCode(err), err)
	}
	if !strings.Contains(out, "no hub") {
		t.Errorf("stdout = %s", out)
	}
}

func TestFanoutExplicitHubs(t *testing.T) {
	path := writeFleet(t,
		ocloud.Hub{Name: "hub-a", Kubeconfig: "a", Labels: map[string]string{"tier": "prod"}},
		ocloud.Hub{Name: "hub-b", Kubeconfig: "b", Labels: map[string]string{"tier": "dev"}},
	)
	useClients(t, templateHub(true))
	out := mustRun(t, "fleet", "status", "--hub", "hub-a", "--fleet-file", path, "-o", "json")
	var report ocloud.FanoutResult
	if err := json.Unmarshal([]byte(out), &report); err != nil || report.Summary.Total != 1 {
		t.Fatalf("explicit hub = %s, %v", out, err)
	}
	if _, err := run(t, "fleet", "status", "--hub", "missing", "--fleet-file", path); err == nil {
		t.Error("missing hub: expected an error")
	}
	if _, err := run(t, "fleet", "status", "--hub", "hub-a", "--selector", "tier=dev", "--fleet-file", path); err == nil {
		t.Error("selector excluded hub: expected an error")
	}
}

func TestPrintFanoutEmpty(t *testing.T) {
	var out, errOut bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	if err := printFanout(cmd, ocloud.FanoutResult{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "(none)") || !strings.Contains(errOut.String(), "aggregate: 0 passed") {
		t.Errorf("out=%s err=%s", out.String(), errOut.String())
	}
}

type fleetFailWriter struct{}

func (fleetFailWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestFinishFanoutWriteError(t *testing.T) {
	cmd := &cobra.Command{}
	cmd.SetOut(fleetFailWriter{})
	if err := finishFanout(cmd, ocloud.FanoutResult{}); err == nil {
		t.Error("expected a write error")
	}
}

type failingDiscovery struct {
	discovery.DiscoveryInterface
}

func (failingDiscovery) ServerVersion() (*version.Info, error) {
	return nil, errors.New("no server")
}

func TestFleetStatusGatherError(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) {
		return &kube.Clients{Discovery: failingDiscovery{}}, nil
	}
	t.Cleanup(func() { newClients = prev })
	path := writeFleet(t, ocloud.Hub{Name: "hub-a", Kubeconfig: "a"})
	out, _, err := runStreams(t, "fleet", "status", "--fleet-file", path)
	if ExitCode(err) != 1 {
		t.Fatalf("exit = %d, err = %v", ExitCode(err), err)
	}
	if !strings.Contains(out, "no server") {
		t.Errorf("stdout = %s", out)
	}
}

func TestFleetDoctorFanout(t *testing.T) {
	path := writeFleet(t,
		ocloud.Hub{Name: "hub-a", Kubeconfig: "a"},
		ocloud.Hub{Name: "hub-b", Kubeconfig: "b"},
	)
	useClients(t, doctorHub())
	out := mustRun(t, "fleet", "doctor", "--fleet-file", path, "-o", "json")
	var report ocloud.FanoutResult
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
	if report.Summary.Total != 2 || report.Summary.Passed != 2 {
		t.Errorf("summary = %+v", report.Summary)
	}
	if len(report.Results["hub-a"].Checks) == 0 {
		t.Error("doctor checks were not attached")
	}
}

func TestFanoutGlobalCommands(t *testing.T) {
	path := writeFleet(t, ocloud.Hub{Name: "hub-a", Kubeconfig: "a"})
	useClients(t, doctorHub())

	out := mustRun(t, "hub", "doctor", "--all-hubs", "--fleet-file", path, "-o", "json")
	var report ocloud.FanoutResult
	if err := json.Unmarshal([]byte(out), &report); err != nil || report.Summary.Total != 1 {
		t.Fatalf("hub doctor fanout = %s, %v", out, err)
	}

	out = mustRun(t, "provision", "list", "--all-hubs", "--fleet-file", path, "-o", "json")
	if err := json.Unmarshal([]byte(out), &report); err != nil || report.Summary.Total != 1 {
		t.Fatalf("provision list fanout = %s, %v", out, err)
	}
	if report.Results["hub-a"].Detail != "0 requests" {
		t.Errorf("detail = %q", report.Results["hub-a"].Detail)
	}

	out, _ = run(t, "hub", "acm-health", "--all-hubs", "--fleet-file", path, "-o", "json")
	if err := json.Unmarshal([]byte(out), &report); err != nil || report.Summary.Total != 1 {
		t.Fatalf("acm-health fanout = %s, %v", out, err)
	}
}

func TestFleetDoctorFailureExit(t *testing.T) {
	path := writeFleet(t, ocloud.Hub{Name: "hub-a", Kubeconfig: "a"})
	broken := doctorHub()
	fd := broken.Discovery.(*fakediscovery.FakeDiscovery)
	fd.Resources = fd.Resources[1:]
	useClients(t, broken)
	_, err := run(t, "fleet", "doctor", "--fleet-file", path)
	if ExitCode(err) != 2 {
		t.Fatalf("exit = %d, err = %v", ExitCode(err), err)
	}
}

func TestFanoutNoHubs(t *testing.T) {
	path := writeFleet(t)
	if _, err := run(t, "fleet", "status", "--fleet-file", path); err == nil || !strings.Contains(err.Error(), "no hubs selected") {
		t.Errorf("err = %v", err)
	}
}

func TestFleetExitCodeMapping(t *testing.T) {
	if ExitCode(&exitError{code: 2, err: errFleetChecksFailed}) != 2 {
		t.Error("fleet check failure did not map to exit 2")
	}
	if ExitCode(errors.New("plain")) != 1 {
		t.Error("plain error did not map to exit 1")
	}
	if got := (&exitError{code: 2, err: errors.New("boom")}).Error(); got != "boom" {
		t.Errorf("Error() = %q", got)
	}
}
