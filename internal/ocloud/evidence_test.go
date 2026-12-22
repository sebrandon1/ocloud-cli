package ocloud

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

func TestWriteEvidence(t *testing.T) {
	ctx := context.Background()
	report := &ScenarioReport{
		Cluster: "example",
		UUID:    prUUID,
		Steps: []ScenarioStep{
			{Name: "create", Result: StepPass, Elapsed: "1s"},
			{Name: "verify cluster", Result: StepFail, Elapsed: "2s", Detail: "token=abc"},
		},
	}
	values := &ProvisionValues{
		Name: "example", TemplateName: "example", TemplateVersion: "v1",
		TemplateParameters: map[string]any{"nodeClusterName": "example", "pullSecretFile": "/secret/path"},
	}
	dir := t.TempDir()
	manifest, err := WriteEvidence(ctx, EvidenceOptions{
		Dir: dir, Report: report, Values: values, Now: time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Schema != EvidenceSchema || !manifest.Complete {
		t.Fatalf("manifest = %+v", manifest)
	}
	for _, name := range []string{"scenario.json", "timeline.json", "values.yaml", "manifest.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("missing %s: %v", name, err)
		}
	}
	scenario, err := os.ReadFile(filepath.Join(dir, "scenario.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(scenario), "token=abc") || !strings.Contains(string(scenario), "redacted") {
		t.Errorf("scenario redaction = %s", scenario)
	}
	valuesRaw, err := os.ReadFile(filepath.Join(dir, "values.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(valuesRaw), "/secret/path") {
		t.Errorf("values were not redacted: %s", valuesRaw)
	}
	onDisk, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(onDisk), "manifest.json") {
		t.Error("manifest hashes itself")
	}

	bundleDir := t.TempDir()
	withBundle, err := WriteEvidence(ctx, EvidenceOptions{
		Dir:           bundleDir,
		Report:        report,
		Clients:       mustGatherHub(t),
		IncludeBundle: true,
		Profile:       version.Profiles["4.22"],
	})
	if err != nil {
		t.Fatal(err)
	}
	if withBundle.MustGather == "" {
		t.Error("must-gather directory not recorded")
	}
	if _, err := os.Stat(filepath.Join(bundleDir, withBundle.MustGather)); err != nil {
		t.Errorf("must-gather directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(bundleDir, withBundle.MustGather+".tar.gz")); err != nil {
		t.Errorf("must-gather archive: %v", err)
	}
}

func TestWriteEvidenceErrors(t *testing.T) {
	ctx := context.Background()
	if _, err := WriteEvidence(ctx, EvidenceOptions{}); err == nil {
		t.Error("empty evidence dir accepted")
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteEvidence(ctx, EvidenceOptions{Dir: file}); err == nil {
		t.Error("file evidence path accepted")
	}
	nonEmpty := t.TempDir()
	if err := os.WriteFile(filepath.Join(nonEmpty, "existing"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteEvidence(ctx, EvidenceOptions{Dir: nonEmpty}); err == nil {
		t.Error("non-empty evidence dir accepted")
	}
	if err := writeMustGatherFile(t.TempDir(), "../escape", []byte("x"), map[string]string{}); err == nil {
		t.Error("unsafe evidence path accepted")
	}
	if err := hashEvidenceFile(t.TempDir(), "missing", map[string]string{}); err == nil {
		t.Error("missing evidence file hashed")
	}
}
