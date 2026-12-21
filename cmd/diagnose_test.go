package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func quietDiagnoseAlarms(t *testing.T) {
	t.Helper()
	prev := newDiagnoseAlarms
	newDiagnoseAlarms = func(context.Context, *options) (ocloud.AlarmLister, error) { return nil, nil }
	t.Cleanup(func() { newDiagnoseAlarms = prev })
}

func stalledBMH() runtime.Object {
	return kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "pool", "host-a", map[string]any{
		"status": map[string]any{
			"provisioning": map[string]any{"state": "provisioning"},
			"operationHistory": map[string]any{
				"provision": map[string]any{"start": time.Now().Add(-31 * time.Minute).Format(time.RFC3339)},
			},
			"conditions": []any{map[string]any{
				"type": "Ready", "status": "False", "reason": "Provisioning",
				"lastTransitionTime": time.Now().Add(-31 * time.Minute).Format(time.RFC3339),
			}},
		},
	})
}

func TestDiagnoseCommandTerminalBlocker(t *testing.T) {
	quietDiagnoseAlarms(t)
	objects := append(provisionedObjects("fulfilled"), stalledBMH())
	useClients(t, kubetest.Clients(nil, objects...))

	out, errOut, err := runStreams(t, "diagnose", testUUID, "--no-logs", "--timeline")
	if ExitCode(err) != 2 {
		t.Fatalf("exit = %d, err = %v", ExitCode(err), err)
	}
	if !strings.Contains(out, "FINDING BMH_PROVISIONING_STALLED") {
		t.Errorf("stdout = %s", out)
	}
	if strings.Contains(errOut, "terminal provisioning blocker") || strings.Contains(errOut, "Error:") {
		t.Errorf("stderr should not carry the exit-code signal: %s", errOut)
	}
}

func TestDiagnoseCommandJSONAndClusterName(t *testing.T) {
	quietDiagnoseAlarms(t)
	objects := append(provisionedObjects("fulfilled"), stalledBMH())
	useClients(t, kubetest.Clients(nil, objects...))

	out, err := run(t, "diagnose", "example", "--no-logs", "-o", "json")
	if ExitCode(err) != 2 {
		t.Fatalf("exit = %d, err = %v", ExitCode(err), err)
	}
	var result ocloud.Diagnosis
	if jerr := json.Unmarshal([]byte(out), &result); jerr != nil {
		t.Fatalf("json: %v\n%s", jerr, out)
	}
	if result.Schema != ocloud.DiagnoseSchema || result.UUID != testUUID || result.Cluster != "example" {
		t.Errorf("result = %+v", result)
	}
	if len(result.Findings) == 0 {
		t.Error("no findings in JSON")
	}
}

func TestProvisionTimelineCommand(t *testing.T) {
	quietDiagnoseAlarms(t)
	objects := append(provisionedObjects("fulfilled"), stalledBMH())
	useClients(t, kubetest.Clients(nil, objects...))

	out, err := run(t, "provision", "timeline", testUUID, "--no-logs", "-o", "json")
	if err != nil {
		t.Fatalf("timeline: %v\n%s", err, out)
	}
	var result ocloud.TimelineResult
	if jerr := json.Unmarshal([]byte(out), &result); jerr != nil {
		t.Fatalf("json: %v\n%s", jerr, out)
	}
	if result.Schema != ocloud.TimelineSchema || result.UUID != testUUID {
		t.Errorf("result = %+v", result)
	}
	if len(result.Entries) == 0 {
		t.Error("no timeline entries")
	}
}

func TestDiagnoseCommandSetupError(t *testing.T) {
	quietDiagnoseAlarms(t)
	useClients(t, kubetest.Clients(nil, provisionedObjects("fulfilled")...))
	_, err := run(t, "diagnose", "missing", "--no-logs")
	if ExitCode(err) != 1 {
		t.Fatalf("exit = %d, err = %v", ExitCode(err), err)
	}
}

func TestDiagnoseExitCodeMapping(t *testing.T) {
	if ExitCode(&exitError{code: 2, err: errTerminalBlocker}) != 2 {
		t.Error("terminal blocker did not map to exit 2")
	}
}

func TestDiagnoseHumanNoFindings(t *testing.T) {
	quietDiagnoseAlarms(t)
	useClients(t, kubetest.Clients(nil, provisionedObjects("fulfilled")...))
	out, err := run(t, "diagnose", testUUID, "--no-logs")
	if err != nil {
		t.Fatalf("diagnose: %v\n%s", err, out)
	}
	if !strings.Contains(out, "No findings.") {
		t.Errorf("stdout = %s", out)
	}

	out, err = run(t, "diagnose", "--no-logs")
	if err != nil {
		t.Fatalf("no target: %v\n%s", err, out)
	}
	out, err = run(t, "provision", "timeline", "--no-logs")
	if err != nil {
		t.Fatalf("timeline without target: %v\n%s", err, out)
	}
}

func TestExitErrorMessage(t *testing.T) {
	if got := (&exitError{code: 2, err: errors.New("boom")}).Error(); got != "boom" {
		t.Errorf("Error() = %q", got)
	}
}

func TestPrintDiagnosisWithoutCluster(t *testing.T) {
	var out, errOut bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	if err := printDiagnosis(cmd, &ocloud.Diagnosis{UUID: "id"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "ProvisioningRequest id\n") || !strings.Contains(out.String(), "No findings.") {
		t.Errorf("stdout = %s", out.String())
	}
}

func TestPrintTimelineResultWithoutCluster(t *testing.T) {
	var out, errOut bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	if err := printTimelineResult(cmd, &ocloud.TimelineResult{UUID: "id"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "No timeline entries.") {
		t.Errorf("stdout = %s", out.String())
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestPrintTimelineEntriesWriteError(t *testing.T) {
	cmd := &cobra.Command{}
	cmd.SetOut(failWriter{})
	if err := printTimelineEntries(cmd, []ocloud.TimelineEntry{{Message: "x"}}); err == nil {
		t.Error("expected a write error")
	}
}

func TestProvisionTimelineHuman(t *testing.T) {
	prev := newDiagnoseAlarms
	newDiagnoseAlarms = func(context.Context, *options) (ocloud.AlarmLister, error) {
		return nil, errors.New("no O2")
	}
	t.Cleanup(func() { newDiagnoseAlarms = prev })
	objects := append(provisionedObjects("fulfilled"), stalledBMH())
	useClients(t, kubetest.Clients(nil, objects...))

	out, errOut, err := runStreams(t, "provision", "timeline", testUUID, "--no-logs")
	if err != nil {
		t.Fatalf("timeline: %v\n%s", err, out)
	}
	if !strings.Contains(out, "ProvisioningRequest "+testUUID) || !strings.Contains(out, "bmhCondition") {
		t.Errorf("stdout = %s", out)
	}
	if !strings.Contains(errOut, "collection: alarms") {
		t.Errorf("stderr = %s", errOut)
	}
}

func TestDiagnoseAlarmFactoryError(t *testing.T) {
	prev := newDiagnoseAlarms
	newDiagnoseAlarms = func(context.Context, *options) (ocloud.AlarmLister, error) {
		return nil, errors.New("no O2")
	}
	t.Cleanup(func() { newDiagnoseAlarms = prev })
	objects := append(provisionedObjects("fulfilled"), stalledBMH())
	useClients(t, kubetest.Clients(nil, objects...))

	out, errOut, err := runStreams(t, "diagnose", testUUID, "--no-logs")
	if ExitCode(err) != 2 {
		t.Fatalf("exit = %d, err = %v", ExitCode(err), err)
	}
	if !strings.Contains(out, "FINDING BMH_PROVISIONING_STALLED") {
		t.Errorf("stdout = %s", out)
	}
	if !strings.Contains(errOut, "collection: alarms") {
		t.Errorf("stderr = %s", errOut)
	}
}

func TestProvisionTimelineHumanNoEntries(t *testing.T) {
	quietDiagnoseAlarms(t)
	useClients(t, kubetest.Clients(nil, provisionedObjects("fulfilled")...))
	out, err := run(t, "provision", "timeline", testUUID, "--no-logs")
	if err != nil {
		t.Fatalf("timeline: %v\n%s", err, out)
	}
	if !strings.Contains(out, "No timeline entries.") {
		t.Errorf("stdout = %s", out)
	}
}

func TestPrintCollectionErrorObject(t *testing.T) {
	var out, errOut bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	printCollectionErrors(cmd, []ocloud.CollectionError{{Source: "bmh", Object: "pool/host-a", Message: "denied"}})
	if !strings.Contains(errOut.String(), "collection: bmh pool/host-a: denied") {
		t.Errorf("stderr = %s", errOut.String())
	}
}

func TestDiagnoseCommandClientError(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no hub") }
	t.Cleanup(func() { newClients = prev })
	if _, err := run(t, "diagnose", testUUID, "--no-logs"); ExitCode(err) != 1 {
		t.Errorf("diagnose exit = %d, err = %v", ExitCode(err), err)
	}
	if _, err := run(t, "provision", "timeline", testUUID, "--no-logs"); ExitCode(err) != 1 {
		t.Errorf("timeline exit = %d, err = %v", ExitCode(err), err)
	}
}
