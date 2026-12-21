package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

const onboardCmdYAML = `pool: pool-a
servers:
  - name: server-a
    bootMACAddress: 02:00:00:00:00:01
    bmc:
      address: redfish-virtualmedia+https://192.0.2.10/redfish/v1/Systems/1
      credentialsFile: creds.yaml
      insecureTLS: true
`

func writeOnboardCmdFile(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "servers.yaml")
	if err := os.WriteFile(path, []byte(onboardCmdYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "creds.yaml"), []byte("username: admin\npassword: hunter2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestServerOnboardDryRun(t *testing.T) {
	path := writeOnboardCmdFile(t)
	useClients(t, kubetest.Clients(nil))
	out := mustRun(t, "server", "onboard", "-f", path, "--dry-run", "--state-dir", t.TempDir())
	if !strings.Contains(out, "server-a") || !strings.Contains(out, "SKIP") {
		t.Errorf("dry run:\n%s", out)
	}
}

func TestServerOnboardAdd(t *testing.T) {
	path := writeOnboardCmdFile(t)
	clients := kubetest.Clients(nil)
	useClients(t, clients)
	stateDir := t.TempDir()
	out := mustRun(t, "server", "onboard", "-f", path, "--pipeline", "add", "--state-dir", stateDir)
	if !strings.Contains(out, "PASS") || !strings.Contains(out, "created") {
		t.Errorf("add:\n%s", out)
	}
	if _, _, err := ocloud.GetServer(context.Background(), clients.Dyn, "pool-a", "server-a"); err != nil {
		t.Errorf("BareMetalHost was not created: %v", err)
	}
}

func TestServerOnboardJSONAndEvidence(t *testing.T) {
	path := writeOnboardCmdFile(t)
	useClients(t, kubetest.Clients(nil))
	evidence := t.TempDir()
	out := mustRun(t, "server", "onboard", "--hosts-file", path, "--pipeline", "add",
		"--state-dir", t.TempDir(), "--evidence", evidence, "-o", "json")
	var report ocloud.OnboardReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
	if report.RunID == "" || len(report.Results) != 1 || report.Results[0].Result != ocloud.StepPass {
		t.Errorf("report = %+v", report)
	}
	if _, err := os.Stat(filepath.Join(evidence, "server-a", "add.json")); err != nil {
		t.Errorf("evidence: %v", err)
	}
}

func TestServerOnboardFailure(t *testing.T) {
	path := writeOnboardCmdFile(t)
	useClients(t, kubetest.Clients(nil))
	_, err := run(t, "server", "onboard", "-f", path, "--pipeline", "onboard", "--state-dir", t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "failed") {
		t.Errorf("err = %v", err)
	}
}

func TestServerOnboardValidation(t *testing.T) {
	path := writeOnboardCmdFile(t)
	for _, args := range [][]string{
		{"server", "onboard"},
		{"server", "onboard", "-f", path, "--hosts-file", "other.yaml"},
		{"server", "onboard", "-f", path, "--pipeline", "bogus", "--state-dir", t.TempDir()},
		{"server", "onboard", "-f", path, "--pipeline", " ", "--state-dir", t.TempDir()},
		{"server", "onboard", "-f", path, "--pipeline", "add,", "--state-dir", t.TempDir()},
	} {
		if _, err := run(t, args...); err == nil {
			t.Errorf("%v: expected an error", args)
		}
	}
}

func TestServerOnboardClientError(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no hub") }
	t.Cleanup(func() { newClients = prev })
	path := writeOnboardCmdFile(t)
	if _, err := run(t, "server", "onboard", "-f", path, "--state-dir", t.TempDir()); err == nil {
		t.Error("expected a client error")
	}
}

func TestServerOnboardMissingFile(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	if _, err := run(t, "server", "onboard", "-f", filepath.Join(t.TempDir(), "missing"), "--state-dir", t.TempDir()); err == nil {
		t.Error("expected a file error")
	}
}

func TestServerOnboardPrintError(t *testing.T) {
	path := writeOnboardCmdFile(t)
	useClients(t, kubetest.Clients(nil))
	cmd := newServerOnboardCommand(&options{})
	cmd.SetOut(&failingWriter{})
	cmd.SetErr(&failingWriter{})
	cmd.SetArgs([]string{"-f", path, "--pipeline", "add", "--state-dir", t.TempDir()})
	if err := cmd.Execute(); err == nil {
		t.Fatal("expected a report write error")
	}
}

func TestPrintOnboardReportEmpty(t *testing.T) {
	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	if err := printOnboardReport(cmd, &ocloud.OnboardReport{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "(none)") {
		t.Errorf("output = %s", out.String())
	}
}

func TestParsePipeline(t *testing.T) {
	stages, err := parsePipeline("add, inspect,onboard")
	if err != nil || len(stages) != 3 || stages[1] != "inspect" {
		t.Errorf("stages = %v, %v", stages, err)
	}
	for _, bad := range []string{"", "add,", ",inspect"} {
		if _, err := parsePipeline(bad); err == nil {
			t.Errorf("%q: expected an error", bad)
		}
	}
}
