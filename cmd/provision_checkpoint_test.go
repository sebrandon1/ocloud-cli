package cmd

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func TestProvisionCheckpointCommands(t *testing.T) {
	useClients(t, day2Hub())
	dir := t.TempDir()

	out := mustRun(t, "provision", "checkpoint", testUUID, "--dir", dir, "--note", "before-upgrade")
	if !strings.Contains(out, "checkpoint written") {
		t.Fatalf("checkpoint output = %s", out)
	}

	list := mustRun(t, "provision", "checkpoint", "list", testUUID, "--dir", dir, "-o", "json")
	var summaries []ocloud.CheckpointSummary
	if err := json.Unmarshal([]byte(list), &summaries); err != nil {
		t.Fatalf("list json: %v\n%s", err, list)
	}
	if len(summaries) != 1 || summaries[0].Operation != "manual" || summaries[0].Note != "before-upgrade" {
		t.Fatalf("summaries = %+v", summaries)
	}

	show := mustRun(t, "provision", "checkpoint", "show", testUUID, "--dir", dir, "-o", "json")
	var cp ocloud.Checkpoint
	if err := json.Unmarshal([]byte(show), &cp); err != nil {
		t.Fatalf("show json: %v\n%s", err, show)
	}
	if cp.Schema != ocloud.CheckpointSchema || cp.ProvisioningRequest.Name != testUUID {
		t.Errorf("checkpoint = %+v", cp)
	}
}

func TestProvisionRollbackCommand(t *testing.T) {
	c := day2Hub()
	useClients(t, c)
	dir := t.TempDir()

	mustRun(t, "provision", "update", testUUID, "-f", writeParams(t), "--checkpoint-dir", dir)

	plan := mustRun(t, "provision", "rollback", testUUID, "--dir", dir, "--dry-run")
	if !strings.Contains(plan, "plan: rollback ProvisioningRequest "+testUUID) {
		t.Fatalf("rollback plan = %s", plan)
	}

	out := mustRun(t, "provision", "rollback", testUUID, "--dir", dir, "--confirm")
	if !strings.Contains(out, "restored from") {
		t.Fatalf("rollback output = %s", out)
	}
	pr, err := c.Dyn.Resource(kube.GVRProvisioningRequest).Get(context.Background(), testUUID, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	params, _, _ := unstructured.NestedMap(pr.Object, "spec", "templateParameters")
	if _, found := params["nodeClusterName"]; found {
		t.Errorf("rollback left the mutated parameters: %v", params)
	}
}

func TestCheckpointListEmptyAndShowText(t *testing.T) {
	useClients(t, day2Hub())
	dir := t.TempDir()
	out := mustRun(t, "provision", "checkpoint", "list", testUUID, "--dir", dir)
	if !strings.Contains(out, "(none)") {
		t.Errorf("empty list = %s", out)
	}
	mustRun(t, "provision", "checkpoint", testUUID, "--dir", dir)
	show := mustRun(t, "provision", "checkpoint", "show", testUUID, "--dir", dir)
	if !strings.Contains(show, "schema: ocloud.checkpoint/v1") {
		t.Errorf("show = %s", show)
	}
}

func TestRollbackStructuredOutput(t *testing.T) {
	c := day2Hub()
	useClients(t, c)
	dir := t.TempDir()
	mustRun(t, "provision", "update", testUUID, "-f", writeParams(t), "--checkpoint-dir", dir)

	out := mustRun(t, "provision", "rollback", testUUID, "--dir", dir, "--dry-run", "-o", "json")
	var result ocloud.RollbackResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("rollback json: %v\n%s", err, out)
	}
	if result.Action != "would rollback" || result.Plan == nil || !result.Plan.HasChanges() {
		t.Errorf("result = %+v", result)
	}
	if _, err := run(t, "provision", "rollback", testUUID, "--dir", dir); err == nil ||
		!strings.Contains(err.Error(), "--confirm") {
		t.Errorf("unconfirmed rollback err = %v", err)
	}
}

func TestRollbackDivergenceCommand(t *testing.T) {
	useClients(t, day2Hub())
	dir := t.TempDir()
	mustRun(t, "provision", "checkpoint", testUUID, "--dir", dir)
	mustRun(t, "provision", "update", testUUID, "-f", writeParams(t))
	if _, err := run(t, "provision", "rollback", testUUID, "--dir", dir, "--dry-run"); err == nil ||
		!strings.Contains(err.Error(), "diverged") {
		t.Errorf("err = %v", err)
	}
}

func TestDetectedOCMVersion(t *testing.T) {
	c := templateHub(true)
	useClients(t, c)
	if got := detectedOCMVersion(context.Background(), c.Dyn); got != "4.22" {
		t.Errorf("version = %q", got)
	}
}

func TestCheckpointCommandErrors(t *testing.T) {
	useClients(t, day2Hub())
	if _, err := run(t, "provision", "checkpoint", "../bad"); err == nil {
		t.Error("invalid checkpoint id accepted")
	}
	if _, err := run(t, "provision", "checkpoint", "list", "../bad"); err == nil {
		t.Error("invalid list id accepted")
	}
	if _, err := run(t, "provision", "checkpoint", "show", testUUID, "--dir", t.TempDir()); err == nil {
		t.Error("missing checkpoint show accepted")
	}
	if _, err := run(t, "provision", "rollback", testUUID, "--dir", t.TempDir(), "--dry-run"); err == nil {
		t.Error("missing rollback checkpoint accepted")
	}
}

func TestRollbackStructuredError(t *testing.T) {
	useClients(t, day2Hub())
	dir := t.TempDir()
	mustRun(t, "provision", "checkpoint", testUUID, "--dir", dir)
	mustRun(t, "provision", "update", testUUID, "-f", writeParams(t))
	out, errOut, err := runStreams(t, "provision", "rollback", testUUID, "--dir", dir, "--dry-run", "-o", "json")
	if err == nil || !strings.Contains(err.Error(), "diverged") {
		t.Fatalf("err = %v", err)
	}
	var result ocloud.RollbackResult
	if jerr := json.Unmarshal([]byte(out), &result); jerr != nil {
		t.Fatalf("structured report: %v\nstdout=%s\nstderr=%s", jerr, out, errOut)
	}
	if result.Plan == nil || !result.Plan.HasChanges() {
		t.Errorf("result = %+v", result)
	}
}

func TestDetectedOCMVersionFallback(t *testing.T) {
	c := day2Hub()
	useClients(t, c)
	if got := detectedOCMVersion(context.Background(), c.Dyn); got != "4.22" {
		t.Errorf("fallback version = %q", got)
	}
}
