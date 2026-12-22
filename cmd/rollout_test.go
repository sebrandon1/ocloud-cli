package cmd

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func rolloutFleet(t *testing.T) string {
	t.Helper()
	return writeFleet(t, ocloud.Hub{
		Name: "hub-a", Kubeconfig: "a", Labels: map[string]string{"fleet": "prod"},
	})
}

func TestRolloutDryRun(t *testing.T) {
	useClients(t, day2Hub())
	fleet := rolloutFleet(t)
	out := mustRun(t, "rollout", "upgrade", "--fleet", "prod", "--template-version", "v1",
		"--waves", "1", "--dry-run", "--fleet-file", fleet)
	if !strings.Contains(out, "rollout") || !strings.Contains(out, "hub-a") {
		t.Fatalf("dry-run = %s", out)
	}

	jsonOut := mustRun(t, "rollout", "upgrade", "--fleet", "prod", "--template-version", "v1",
		"--waves", "1", "--dry-run", "--fleet-file", fleet, "-o", "json")
	var result ocloud.RolloutResult
	if err := json.Unmarshal([]byte(jsonOut), &result); err != nil {
		t.Fatalf("json: %v\n%s", err, jsonOut)
	}
	if !result.DryRun || result.Rollout.Targets["hub-a"].Plan == nil {
		t.Errorf("result = %+v", result)
	}
}

func TestRolloutRequiresConfirm(t *testing.T) {
	useClients(t, day2Hub())
	fleet := rolloutFleet(t)
	if _, err := run(t, "rollout", "upgrade", "--fleet", "prod", "--template-version", "v1",
		"--fleet-file", fleet); err == nil || !strings.Contains(err.Error(), "--confirm") {
		t.Fatalf("err = %v", err)
	}
}

func TestRolloutStatusAndAbort(t *testing.T) {
	dir := t.TempDir()
	rollout := &ocloud.Rollout{
		Schema:    ocloud.RolloutSchema,
		ID:        "r1",
		Operation: "upgrade",
		Status:    ocloud.RolloutStatusRunning,
		Waves:     []ocloud.RolloutWave{{Index: 1, Targets: []string{"hub-a"}, Status: ocloud.RolloutPending}},
		Targets: map[string]*ocloud.RolloutTarget{
			"hub-a": {Hub: "hub-a", Wave: 1, State: ocloud.RolloutPending},
		},
	}
	if err := ocloud.SaveRollout(dir, rollout); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, "rollout", "status", "r1", "--rollout-dir", dir)
	if !strings.Contains(out, "hub-a") || !strings.Contains(out, "pending") {
		t.Fatalf("status = %s", out)
	}
	out = mustRun(t, "rollout", "abort", "r1", "--rollout-dir", dir)
	if !strings.Contains(out, "aborted") {
		t.Fatalf("abort = %s", out)
	}
	loaded, err := ocloud.LoadRollout(dir, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != ocloud.RolloutStatusAborted || loaded.Targets["hub-a"].State != ocloud.RolloutAborted {
		t.Errorf("loaded = %+v", loaded)
	}
}

func TestRolloutResume(t *testing.T) {
	c := day2Hub()
	useClients(t, c)
	fleet := rolloutFleet(t)
	dir := t.TempDir()
	target, err := ocloud.PlanRolloutTarget(t.Context(), c.Dyn, "hub-a", ocloud.RolloutOptions{
		Operation: "upgrade", TemplateVersion: "v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	target.Wave = 1
	rollout := &ocloud.Rollout{
		Schema:          ocloud.RolloutSchema,
		ID:              "resume-me",
		Operation:       "upgrade",
		TemplateVersion: "v1",
		Status:          ocloud.RolloutStatusAborted,
		MaxFailures:     0,
		CreatedAt:       time.Now().UTC(),
		Waves:           []ocloud.RolloutWave{{Index: 1, Targets: []string{"hub-a"}, Status: ocloud.RolloutPending}},
		Targets:         map[string]*ocloud.RolloutTarget{"hub-a": target},
	}
	if err := ocloud.SaveRollout(dir, rollout); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, "rollout", "resume", "resume-me", "--confirm", "--rollout-dir", dir, "--fleet-file", fleet)
	if !strings.Contains(out, "completed") {
		t.Fatalf("resume = %s", out)
	}
	loaded, err := ocloud.LoadRollout(dir, "resume-me")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != ocloud.RolloutStatusCompleted {
		t.Errorf("status = %s", loaded.Status)
	}
}

func TestRolloutValidation(t *testing.T) {
	useClients(t, day2Hub())
	fleet := rolloutFleet(t)
	for _, args := range [][]string{
		{"rollout", "upgrade", "--fleet-file", fleet},
		{"rollout", "upgrade", "--template-version", "v1", "-f", "x", "--fleet-file", fleet},
		{"rollout", "upgrade", "--template-version", "v1", "--waves", "bad", "--dry-run", "--fleet-file", fleet},
		{"rollout", "status", "missing", "--rollout-dir", t.TempDir()},
		{"rollout", "resume", "missing", "--rollout-dir", t.TempDir()},
	} {
		if _, err := run(t, args...); err == nil {
			t.Errorf("%v: expected an error", args)
		}
	}
}

func TestRolloutFailureAccounting(t *testing.T) {
	rollout := &ocloud.Rollout{Targets: map[string]*ocloud.RolloutTarget{
		"a": {Hub: "a", State: ocloud.RolloutFailed},
		"b": {Hub: "b", State: ocloud.RolloutPending},
		"c": {Hub: "c", State: ocloud.RolloutPlanning},
		"d": {Hub: "d", State: ocloud.RolloutApplying},
	}}
	if got := rolloutFailures(rollout); got != 1 {
		t.Errorf("failures = %d", got)
	}
	abortPendingTargets(rollout)
	if rollout.Targets["b"].State != ocloud.RolloutAborted || rollout.Targets["c"].State != ocloud.RolloutAborted {
		t.Errorf("pending targets = %+v", rollout.Targets)
	}
	if rollout.Targets["d"].State != ocloud.RolloutApplying {
		t.Errorf("in-flight target was aborted: %+v", rollout.Targets["d"])
	}
}

func TestRolloutRun(t *testing.T) {
	useClients(t, day2Hub())
	fleet := rolloutFleet(t)
	dir := t.TempDir()
	out := mustRun(t, "rollout", "upgrade", "--fleet", "prod", "--template-version", "v1",
		"--waves", "1", "--confirm", "--id", "run1", "--rollout-dir", dir, "--fleet-file", fleet)
	if !strings.Contains(out, "completed") {
		t.Fatalf("run = %s", out)
	}
	loaded, err := ocloud.LoadRollout(dir, "run1")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Status != ocloud.RolloutStatusCompleted || loaded.Targets["hub-a"].State != ocloud.RolloutSkipped {
		t.Errorf("loaded = %+v", loaded)
	}
}

func TestRolloutLock(t *testing.T) {
	useClients(t, day2Hub())
	fleet := rolloutFleet(t)
	dir := t.TempDir()
	unlock, err := ocloud.LockRollout(dir, "locked")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	_, err = run(t, "rollout", "upgrade", "--fleet", "prod", "--template-version", "v1",
		"--waves", "1", "--confirm", "--id", "locked", "--rollout-dir", dir, "--fleet-file", fleet)
	if !errors.Is(err, ocloud.ErrRolloutLocked) {
		t.Fatalf("err = %v", err)
	}
}

func TestRolloutStatusEmpty(t *testing.T) {
	dir := t.TempDir()
	rollout := &ocloud.Rollout{
		Schema:    ocloud.RolloutSchema,
		ID:        "empty",
		Operation: "upgrade",
		Status:    ocloud.RolloutStatusCompleted,
		Targets:   map[string]*ocloud.RolloutTarget{},
	}
	if err := ocloud.SaveRollout(dir, rollout); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, "rollout", "status", "empty", "--rollout-dir", dir)
	if !strings.Contains(out, "(none)") {
		t.Errorf("status = %s", out)
	}
}

func TestRolloutDir(t *testing.T) {
	t.Setenv("OCLOUD_ROLLOUT_DIR", "")
	if got := rolloutDir(rolloutCLIOptions{}); got != ocloud.RolloutDir() {
		t.Errorf("rolloutDir = %q", got)
	}
	if got := rolloutDir(rolloutCLIOptions{dir: "/tmp/x"}); got != "/tmp/x" {
		t.Errorf("explicit rolloutDir = %q", got)
	}
}

func TestRolloutResumePlanMismatch(t *testing.T) {
	c := day2Hub()
	useClients(t, c)
	fleet := rolloutFleet(t)
	dir := t.TempDir()
	target, err := ocloud.PlanRolloutTarget(t.Context(), c.Dyn, "hub-a", ocloud.RolloutOptions{
		Operation: "upgrade", TemplateVersion: "v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	target.Wave = 1
	target.PlanHash = "stale"
	rollout := &ocloud.Rollout{
		Schema:          ocloud.RolloutSchema,
		ID:              "mismatch",
		Operation:       "upgrade",
		TemplateVersion: "v1",
		Status:          ocloud.RolloutStatusAborted,
		Waves:           []ocloud.RolloutWave{{Index: 1, Targets: []string{"hub-a"}, Status: ocloud.RolloutPending}},
		Targets:         map[string]*ocloud.RolloutTarget{"hub-a": target},
	}
	if err := ocloud.SaveRollout(dir, rollout); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, "rollout", "resume", "mismatch", "--confirm", "--rollout-dir", dir, "--fleet-file", fleet)
	if !strings.Contains(out, "failed") {
		t.Fatalf("resume = %s", out)
	}
	loaded, err := ocloud.LoadRollout(dir, "mismatch")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Targets["hub-a"].State != ocloud.RolloutFailed {
		t.Errorf("target = %+v", loaded.Targets["hub-a"])
	}
}

func TestRolloutPlanningError(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	fleet := rolloutFleet(t)
	dir := t.TempDir()
	rollout := &ocloud.Rollout{
		Schema:    ocloud.RolloutSchema,
		ID:        "plan-error",
		Operation: "upgrade",
		Status:    ocloud.RolloutStatusAborted,
		Waves:     []ocloud.RolloutWave{{Index: 1, Targets: []string{"hub-a"}, Status: ocloud.RolloutPending}},
		Targets: map[string]*ocloud.RolloutTarget{
			"hub-a": {Hub: "hub-a", Wave: 1, State: ocloud.RolloutPending},
		},
	}
	if err := ocloud.SaveRollout(dir, rollout); err != nil {
		t.Fatal(err)
	}
	_, err := run(t, "rollout", "resume", "plan-error", "--confirm", "--rollout-dir", dir, "--fleet-file", fleet)
	if err == nil || !strings.Contains(err.Error(), "could not be planned") {
		t.Fatalf("err = %v", err)
	}
}

func writeRolloutValues(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRolloutFailureBudget(t *testing.T) {
	values := writeRolloutValues(t, `templateParameters:
  nodeClusterName: changed
`)
	good := day2Hub()
	bad := day2Hub()
	fake := bad.Dyn.(*dynfake.FakeDynamicClient)
	fake.PrependReactor("patch", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("patch failed")
	})
	prev := newClients
	newClients = func(kubeconfig, _, _ string) (*kube.Clients, error) {
		if filepath.Base(kubeconfig) == "a" {
			return bad, nil
		}
		return good, nil
	}
	t.Cleanup(func() { newClients = prev })
	fleet := writeFleet(t,
		ocloud.Hub{Name: "hub-a", Kubeconfig: "a", Labels: map[string]string{"fleet": "prod"}},
		ocloud.Hub{Name: "hub-b", Kubeconfig: "b", Labels: map[string]string{"fleet": "prod"}},
	)
	dir := t.TempDir()
	rollout := &ocloud.Rollout{
		Schema:      ocloud.RolloutSchema,
		ID:          "budget",
		Operation:   "update",
		ValuesFile:  values,
		Status:      ocloud.RolloutStatusPending,
		MaxFailures: 0,
		Waves: []ocloud.RolloutWave{
			{Index: 1, Targets: []string{"hub-a"}, Status: ocloud.RolloutPending},
			{Index: 2, Targets: []string{"hub-b"}, Status: ocloud.RolloutPending},
		},
		Targets: map[string]*ocloud.RolloutTarget{
			"hub-a": {Hub: "hub-a", Wave: 1, State: ocloud.RolloutPending},
			"hub-b": {Hub: "hub-b", Wave: 2, State: ocloud.RolloutPending},
		},
	}
	if err := ocloud.SaveRollout(dir, rollout); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, "rollout", "resume", "budget", "--confirm", "--rollout-dir", dir, "--fleet-file", fleet)
	if !strings.Contains(out, "failed") {
		t.Fatalf("run = %s", out)
	}
	loaded, err := ocloud.LoadRollout(dir, "budget")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Targets["hub-a"].State != ocloud.RolloutFailed || loaded.Targets["hub-b"].State != ocloud.RolloutAborted {
		t.Errorf("targets = %+v", loaded.Targets)
	}
}

func TestRolloutDryRunPlanError(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	fleet := rolloutFleet(t)
	_, err := run(t, "rollout", "upgrade", "--fleet", "prod", "--template-version", "v1",
		"--dry-run", "--fleet-file", fleet)
	if err == nil || !strings.Contains(err.Error(), "could not be planned") {
		t.Fatalf("err = %v", err)
	}
}

func TestRolloutHubMissing(t *testing.T) {
	useClients(t, day2Hub())
	fleet := rolloutFleet(t)
	dir := t.TempDir()
	rollout := &ocloud.Rollout{
		Schema:    ocloud.RolloutSchema,
		ID:        "ghost",
		Operation: "upgrade",
		Status:    ocloud.RolloutStatusAborted,
		Waves:     []ocloud.RolloutWave{{Index: 1, Targets: []string{"ghost"}, Status: ocloud.RolloutPending}},
		Targets: map[string]*ocloud.RolloutTarget{
			"ghost": {Hub: "ghost", Wave: 1, State: ocloud.RolloutPending},
		},
	}
	if err := ocloud.SaveRollout(dir, rollout); err != nil {
		t.Fatal(err)
	}
	_, err := run(t, "rollout", "resume", "ghost", "--confirm", "--rollout-dir", dir, "--fleet-file", fleet)
	if err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("err = %v", err)
	}
}

func TestRolloutOperation(t *testing.T) {
	cases := []struct {
		ro      rolloutCLIOptions
		want    string
		wantErr bool
	}{
		{rolloutCLIOptions{templateVersion: "v1"}, "upgrade", false},
		{rolloutCLIOptions{valuesFile: "values.yaml"}, "update", false},
		{rolloutCLIOptions{templateVersion: "v1", valuesFile: "values.yaml"}, "", true},
		{rolloutCLIOptions{}, "", true},
	}
	for _, tc := range cases {
		got, err := rolloutOperation(tc.ro)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("rolloutOperation(%+v) = %q, %v", tc.ro, got, err)
		}
	}
}

func TestRolloutStateDirDefault(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("OCLOUD_ROLLOUT_DIR", dir)
	rollout := &ocloud.Rollout{
		Schema:    ocloud.RolloutSchema,
		ID:        "default-dir",
		Operation: "upgrade",
		Status:    ocloud.RolloutStatusCompleted,
		Targets:   map[string]*ocloud.RolloutTarget{},
	}
	if err := ocloud.SaveRollout(dir, rollout); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, "rollout", "status", "default-dir")
	if !strings.Contains(out, "default-dir") {
		t.Errorf("status = %s", out)
	}
	if got := rolloutStateDir(""); got != ocloud.RolloutDir() {
		t.Errorf("rolloutStateDir = %q", got)
	}
	if got := rolloutStateDir("/tmp/explicit"); got != "/tmp/explicit" {
		t.Errorf("explicit rolloutStateDir = %q", got)
	}
}

func TestRolloutResumeLock(t *testing.T) {
	useClients(t, day2Hub())
	fleet := rolloutFleet(t)
	dir := t.TempDir()
	rollout := &ocloud.Rollout{
		Schema:    ocloud.RolloutSchema,
		ID:        "locked-resume",
		Operation: "upgrade",
		Status:    ocloud.RolloutStatusAborted,
		Targets:   map[string]*ocloud.RolloutTarget{},
	}
	if err := ocloud.SaveRollout(dir, rollout); err != nil {
		t.Fatal(err)
	}
	unlock, err := ocloud.LockRollout(dir, "locked-resume")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	_, err = run(t, "rollout", "resume", "locked-resume", "--confirm", "--rollout-dir", dir, "--fleet-file", fleet)
	if !errors.Is(err, ocloud.ErrRolloutLocked) {
		t.Fatalf("err = %v", err)
	}
}

func TestPrintRolloutDryRunWithoutPlan(t *testing.T) {
	cmd := NewRootCommand("test")
	rollout := &ocloud.Rollout{
		Schema:    ocloud.RolloutSchema,
		ID:        "dry",
		Operation: "upgrade",
		Status:    ocloud.RolloutStatusPending,
		Targets: map[string]*ocloud.RolloutTarget{
			"hub-a": {Hub: "hub-a", Wave: 1, State: ocloud.RolloutPending},
		},
	}
	if err := printRollout(cmd, &ocloud.RolloutResult{Rollout: rollout, DryRun: true}); err != nil {
		t.Fatal(err)
	}
}

func TestRolloutAbortMissing(t *testing.T) {
	if _, err := run(t, "rollout", "abort", "missing", "--rollout-dir", t.TempDir()); err == nil {
		t.Error("missing rollout aborted")
	}
}
