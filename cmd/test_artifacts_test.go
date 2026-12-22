package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func TestTestRunJUnitAndEvidence(t *testing.T) {
	scenarioHub(t)
	junit := filepath.Join(t.TempDir(), "report.xml")
	evidence := filepath.Join(t.TempDir(), "evidence")
	out, errOut, err := runStreams(t, "test", "run", "-f", scenarioValuesFile(t), "--skip-o2",
		"--interval", "1ms", "--junit", junit, "--evidence", evidence)
	if !errors.Is(err, errScenarioFailed) {
		t.Fatalf("err = %v\n%s\n%s", err, out, errOut)
	}
	if !strings.Contains(errOut, "wrote JUnit report") || !strings.Contains(errOut, "wrote evidence") {
		t.Errorf("stderr = %s", errOut)
	}
	if _, err := os.Stat(junit); err != nil {
		t.Errorf("junit: %v", err)
	}
	for _, name := range []string{"scenario.json", "timeline.json", "values.yaml", "manifest.json"} {
		if _, err := os.Stat(filepath.Join(evidence, name)); err != nil {
			t.Errorf("evidence %s: %v", name, err)
		}
	}
}

func TestTestRunArtifactErrors(t *testing.T) {
	scenarioHub(t)
	if _, err := run(t, "test", "run", "-f", scenarioValuesFile(t), "--skip-o2",
		"--interval", "1ms", "--junit", t.TempDir()); !errors.Is(err, errArtifact) {
		t.Errorf("junit error = %v", err)
	}
	nonEmpty := t.TempDir()
	if err := os.WriteFile(filepath.Join(nonEmpty, "existing"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "test", "run", "-f", scenarioValuesFile(t), "--skip-o2",
		"--interval", "1ms", "--evidence", nonEmpty); !errors.Is(err, errArtifact) {
		t.Errorf("evidence error = %v", err)
	}
	_ = ocloud.EvidenceSchema
}

func TestTestRunClientError(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no hub") }
	t.Cleanup(func() { newClients = prev })
	if _, err := run(t, "test", "run", "-f", scenarioValuesFile(t), "--skip-o2"); err == nil ||
		!strings.Contains(err.Error(), "no hub") {
		t.Fatalf("err = %v", err)
	}
}

func TestTestRunSmokeHookSetup(t *testing.T) {
	scenarioHub(t)
	out, err := run(t, "test", "run", "-f", scenarioValuesFile(t), "--o2-token", "token", "--interval", "1ms")
	if !errors.Is(err, errScenarioFailed) {
		t.Fatalf("err = %v\n%s", err, out)
	}
}

func runWithFailingOutput(t *testing.T, args ...string) error {
	t.Helper()
	t.Setenv("OCLOUD_CHECKPOINT_DIR", t.TempDir())
	root := NewRootCommand("test")
	root.SetOut(&failingWriter{})
	root.SetErr(&failingWriter{})
	root.SetArgs(args)
	return root.ExecuteContext(context.Background())
}

func TestTestRunOutputAndSaveErrors(t *testing.T) {
	scenarioHub(t)
	if err := runWithFailingOutput(t, "test", "run", "-f", scenarioValuesFile(t), "--skip-o2", "--interval", "1ms"); err == nil {
		t.Error("output failure accepted")
	}
	if _, err := run(t, "test", "run", "-f", scenarioValuesFile(t), "--skip-o2",
		"--interval", "1ms", "--save", t.TempDir()); err == nil {
		t.Error("save write failure accepted")
	}
}

func TestTestCleanupClientError(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no hub") }
	t.Cleanup(func() { newClients = prev })
	if _, err := run(t, "test", "cleanup", "--dry-run"); err == nil || !strings.Contains(err.Error(), "no hub") {
		t.Fatalf("err = %v", err)
	}
}

func TestTestCleanupOutputError(t *testing.T) {
	scenarioHub(t)
	if err := runWithFailingOutput(t, "test", "cleanup", "--dry-run"); err == nil {
		t.Error("cleanup output failure accepted")
	}
}

func TestArtifactExitCodes(t *testing.T) {
	if got := ExitCode(fmt.Errorf("%w: %w", errScenarioFailed, errors.New("step"))); got != ExitCheckFailed {
		t.Errorf("scenario exit = %d", got)
	}
	if got := ExitCode(fmt.Errorf("%w: %w", errConformanceFailed, errors.New("check"))); got != ExitCheckFailed {
		t.Errorf("conformance exit = %d", got)
	}
	if got := ExitCode(fmt.Errorf("%w: %w", errArtifact, errors.New("disk"))); got != ExitUsage {
		t.Errorf("artifact exit = %d", got)
	}
	if code := ErrorCodeOf(fmt.Errorf("%w: %w", errArtifact, errors.New("disk"))); code != string(CodeArtifact) {
		t.Errorf("artifact code = %s", code)
	}
}

func TestTestRunEvidenceCollectionError(t *testing.T) {
	scenarioHub(t)
	prev := writeEvidence
	writeEvidence = func(context.Context, ocloud.EvidenceOptions) (*ocloud.EvidenceManifest, error) {
		return nil, &ocloud.EvidenceCollectionError{Err: errors.New("collector unavailable")}
	}
	t.Cleanup(func() { writeEvidence = prev })
	_, err := run(t, "test", "run", "-f", scenarioValuesFile(t), "--skip-o2", "--interval", "1ms", "--evidence", t.TempDir())
	if err == nil || errors.Is(err, errArtifact) || !strings.Contains(err.Error(), "evidence collection failed") {
		t.Fatalf("err = %v", err)
	}
}

func TestTestRunEvidenceWriteError(t *testing.T) {
	scenarioHub(t)
	prev := writeEvidence
	writeEvidence = func(context.Context, ocloud.EvidenceOptions) (*ocloud.EvidenceManifest, error) {
		return nil, errors.New("disk full")
	}
	t.Cleanup(func() { writeEvidence = prev })
	_, err := run(t, "test", "run", "-f", scenarioValuesFile(t), "--skip-o2", "--interval", "1ms", "--evidence", t.TempDir())
	if !errors.Is(err, errArtifact) {
		t.Fatalf("err = %v", err)
	}
}
