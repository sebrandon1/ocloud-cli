package ocloud

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func TestExpandWaves(t *testing.T) {
	targets := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"}
	waves, err := ExpandWaves("3,20%,100%", targets)
	if err != nil {
		t.Fatal(err)
	}
	if len(waves) != 3 {
		t.Fatalf("waves = %d", len(waves))
	}
	if len(waves[0].Targets) != 3 || len(waves[1].Targets) != 2 || len(waves[2].Targets) != 5 {
		t.Errorf("sizes = %d,%d,%d", len(waves[0].Targets), len(waves[1].Targets), len(waves[2].Targets))
	}
	if waves[2].Targets[4] != "j" {
		t.Errorf("last wave = %v", waves[2].Targets)
	}
	if _, err := ExpandWaves("3,20%", targets); err == nil {
		t.Error("unscheduled targets accepted")
	}
	if _, err := ExpandWaves("0", targets); err == nil {
		t.Error("zero count accepted")
	}
	if _, err := ExpandWaves("101%", targets); err == nil {
		t.Error("over-100 percent accepted")
	}
	if _, err := ExpandWaves("1,,2", targets); err == nil {
		t.Error("empty wave accepted")
	}
	if _, err := ExpandWaves("1", nil); err == nil {
		t.Error("no targets accepted")
	}
	// Counts are capped at the remaining targets.
	waves, err = ExpandWaves("20,100%", targets)
	if err != nil {
		t.Fatal(err)
	}
	if len(waves) != 1 || len(waves[0].Targets) != len(targets) {
		t.Errorf("capped waves = %+v", waves)
	}
}

func TestSelectRolloutTargets(t *testing.T) {
	fleet := &Fleet{Hubs: []Hub{
		{Name: "hub-b", Kubeconfig: "b", Labels: map[string]string{"fleet": "prod", "tier": "gold"}},
		{Name: "hub-a", Kubeconfig: "a", Labels: map[string]string{"fleet": "prod", "tier": "silver"}},
		{Name: "hub-c", Kubeconfig: "c", Labels: map[string]string{"fleet": "dev"}},
	}}
	names, err := SelectRolloutTargets(fleet, "", "prod", "")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(names, ",") != "hub-a,hub-b" {
		t.Errorf("names = %v", names)
	}
	path := filepath.Join(t.TempDir(), "targets")
	if err := os.WriteFile(path, []byte("hub-b\nhub-a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	names, err = SelectRolloutTargets(fleet, "", "", path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(names, ",") != "hub-b,hub-a" {
		t.Errorf("ordered names = %v", names)
	}
	if _, err := SelectRolloutTargets(fleet, "", "", filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("missing targets file accepted")
	}
	bad := filepath.Join(t.TempDir(), "bad")
	if err := os.WriteFile(bad, []byte("hub-c\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SelectRolloutTargets(fleet, "fleet=prod", "", bad); err == nil {
		t.Error("unselected target accepted")
	}
}

func TestRolloutStateRoundTripAndLock(t *testing.T) {
	dir := t.TempDir()
	rollout := &Rollout{
		Schema:    RolloutSchema,
		ID:        "r1",
		Operation: "upgrade",
		Status:    RolloutStatusPending,
		Waves:     []RolloutWave{{Index: 1, Targets: []string{"hub-a"}, Status: RolloutPending}},
		Targets: map[string]*RolloutTarget{
			"hub-a": {Hub: "hub-a", Wave: 1, State: RolloutPending},
		},
	}
	if err := SaveRollout(dir, rollout); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "r1", "rollout.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o", info.Mode().Perm())
	}
	loaded, err := LoadRollout(dir, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ID != "r1" || loaded.Targets["hub-a"].State != RolloutPending {
		t.Errorf("loaded = %+v", loaded)
	}
	if _, err := LoadRollout(dir, "../bad"); err == nil {
		t.Error("invalid id accepted")
	}

	unlock, err := LockRollout(dir, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LockRollout(dir, "r1"); !errors.Is(err, ErrRolloutLocked) {
		t.Errorf("second lock err = %v", err)
	}
	unlock()
	unlock, err = LockRollout(dir, "r1")
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	unlock()
}

func TestPlanAndApplyRolloutTarget(t *testing.T) {
	ctx := context.Background()
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	ct := provisionTemplate("True")
	clients := kubetest.Clients(nil, pr, ct)
	opts := RolloutOptions{Operation: "upgrade", TemplateVersion: "v1"}
	target, err := PlanRolloutTarget(ctx, clients.Dyn, "hub-a", opts)
	if err != nil {
		t.Fatal(err)
	}
	if target.Plan == nil || target.PlanHash == "" || target.PlanHash != PlanHash(target.Plan) {
		t.Fatalf("target = %+v", target)
	}
	// The target is already at v1, so applying is a no-op.
	if err := ApplyRolloutTarget(ctx, clients.Dyn, target, opts); err != nil {
		t.Fatal(err)
	}
	if target.State != RolloutSkipped {
		t.Errorf("state = %q", target.State)
	}

	target.PlanHash = "stale"
	if err := ApplyRolloutTarget(ctx, clients.Dyn, target, opts); err == nil ||
		!strings.Contains(err.Error(), "no longer matches") {
		t.Fatalf("stale plan err = %v", err)
	}
}

func TestRolloutUpdatePlan(t *testing.T) {
	ctx := context.Background()
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	ct := provisionTemplate("True")
	clients := kubetest.Clients(nil, pr, ct)
	values := filepath.Join(t.TempDir(), "params.yaml")
	if err := os.WriteFile(values, []byte("templateParameters:\n  nodeClusterName: changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	target, err := PlanRolloutTarget(ctx, clients.Dyn, "hub-a", RolloutOptions{Operation: "update", ValuesFile: values})
	if err != nil {
		t.Fatal(err)
	}
	if !target.Plan.HasChanges() {
		t.Errorf("plan = %+v", target.Plan)
	}
	if err := ApplyRolloutTarget(ctx, clients.Dyn, target, RolloutOptions{Operation: "update", ValuesFile: values}); err != nil {
		t.Fatal(err)
	}
	if target.State != RolloutPassed {
		t.Errorf("state = %q", target.State)
	}
}

func TestRolloutRedactionAndOrder(t *testing.T) {
	if got := RedactRolloutError(errors.New("token expired")); got != "<redacted>" {
		t.Errorf("redacted = %q", got)
	}
	if got := RedactRolloutError(errors.New("connection refused")); got != "connection refused" {
		t.Errorf("plain = %q", got)
	}
	if got := RedactRolloutError(nil); got != "" {
		t.Errorf("nil = %q", got)
	}
	rollout := &Rollout{Targets: map[string]*RolloutTarget{
		"b": {Hub: "b", Wave: 2},
		"a": {Hub: "a", Wave: 2},
		"c": {Hub: "c", Wave: 1},
	}}
	order := RolloutTargetOrder(rollout)
	if strings.Join(order, ",") != "c,a,b" {
		t.Errorf("order = %v", order)
	}
}

func TestRolloutLoadErrors(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadRollout(dir, "missing"); err == nil {
		t.Error("missing rollout loaded")
	}
	if err := os.MkdirAll(filepath.Join(dir, "bad"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bad", "rollout.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRollout(dir, "bad"); err == nil {
		t.Error("corrupt rollout loaded")
	}
}

func TestRolloutDirAndStateErrors(t *testing.T) {
	t.Setenv("OCLOUD_ROLLOUT_DIR", "/tmp/rollouts-env")
	if got := RolloutDir(); got != "/tmp/rollouts-env" {
		t.Errorf("RolloutDir = %q", got)
	}
	t.Setenv("OCLOUD_ROLLOUT_DIR", "")
	if got := RolloutDir(); got != filepath.Join(".ocloud", "rollouts") {
		t.Errorf("default RolloutDir = %q", got)
	}
	if err := SaveRollout(t.TempDir(), nil); err == nil {
		t.Error("nil rollout saved")
	}
	dir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(dir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SaveRollout(dir, &Rollout{ID: "r"}); err == nil {
		t.Error("rollout saved over a file")
	}
}

func TestSingleProvisionID(t *testing.T) {
	ctx := context.Background()
	if _, err := singleProvisionID(ctx, kubetest.Clients(nil).Dyn); err == nil {
		t.Error("no requests accepted")
	}
	pr1 := provisioningRequest(prUUID, PhaseFulfilled)
	pr2 := provisioningRequest(otherUUID, PhaseFulfilled)
	clients := kubetest.Clients(nil, pr1, pr2)
	if _, err := singleProvisionID(ctx, clients.Dyn); err == nil {
		t.Error("multiple requests accepted")
	}
}

func TestRolloutPlanErrors(t *testing.T) {
	ctx := context.Background()
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	ct := provisionTemplate("True")
	clients := kubetest.Clients(nil, pr, ct)
	if _, err := PlanRolloutTarget(ctx, clients.Dyn, "hub-a", RolloutOptions{Operation: "bogus"}); err == nil {
		t.Error("unknown operation accepted")
	}
	if err := ApplyRolloutTarget(ctx, clients.Dyn, &RolloutTarget{Hub: "hub-a"}, RolloutOptions{Operation: "bogus"}); err == nil {
		t.Error("unknown apply operation accepted")
	}
	if _, err := loadRolloutParameters(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("missing values file accepted")
	}
	empty := filepath.Join(t.TempDir(), "empty.yaml")
	if err := os.WriteFile(empty, []byte("name: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadRolloutParameters(empty); err == nil {
		t.Error("empty templateParameters accepted")
	}
	if got := rolloutProfile(ctx, kubetest.Clients(nil).Dyn); got.Release != "4.22" {
		t.Errorf("fallback profile = %q", got.Release)
	}
	plan := &Plan{Entries: []PlanEntry{{Before: func() {}}}}
	if PlanHash(plan) != "" {
		t.Error("unmarshalable plan hashed")
	}
}

func TestExpandWavesDefaults(t *testing.T) {
	waves, err := ExpandWaves("", []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if len(waves) != 1 || len(waves[0].Targets) != 2 {
		t.Errorf("waves = %+v", waves)
	}
	waves, err = ExpandWaves("33%,100%", []string{"a", "b", "c"})
	if err != nil {
		t.Fatal(err)
	}
	if len(waves) != 2 || len(waves[0].Targets) != 1 || len(waves[1].Targets) != 2 {
		t.Errorf("rounded waves = %+v", waves)
	}
}

func TestSelectRolloutTargetsEdgeCases(t *testing.T) {
	fleet := &Fleet{Hubs: []Hub{
		{Name: "hub-a", Kubeconfig: "a"},
		{Name: "hub-b", Kubeconfig: "b"},
	}}
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SelectRolloutTargets(fleet, "", "", empty); err == nil {
		t.Error("empty targets file accepted")
	}
	dup := filepath.Join(t.TempDir(), "dup")
	if err := os.WriteFile(dup, []byte("hub-a\nhub-a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := SelectRolloutTargets(fleet, "", "", dup); err == nil {
		t.Error("duplicate target accepted")
	}
}

func TestRolloutInvalidIDs(t *testing.T) {
	dir := t.TempDir()
	if err := SaveRollout(dir, &Rollout{ID: "../escape"}); err == nil {
		t.Error("path traversal rollout id accepted")
	}
	if _, err := LockRollout(dir, "../escape"); err == nil {
		t.Error("path traversal lock id accepted")
	}
}

func TestRolloutProfileAndOperationErrors(t *testing.T) {
	ctx := context.Background()
	csv := kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "oran-o2ims", "o-cloud-manager.v5.1.0", map[string]any{
		"spec":   map[string]any{"version": "5.1.0"},
		"status": map[string]any{"phase": "Succeeded"},
	})
	clients := kubetest.Clients(nil, csv)
	if got := rolloutProfile(ctx, clients.Dyn); got.Release != "5.1" {
		t.Errorf("profile = %q", got.Release)
	}
	if _, err := applyRolloutOperation(ctx, clients.Dyn, prUUID, RolloutOptions{Operation: "bogus"}); err == nil {
		t.Error("unknown operation accepted")
	}
	if _, err := applyRolloutOperation(ctx, clients.Dyn, prUUID, RolloutOptions{
		Operation: "update", ValuesFile: filepath.Join(t.TempDir(), "missing"),
	}); err == nil {
		t.Error("missing update values accepted")
	}
	if _, err := PlanRolloutTarget(ctx, clients.Dyn, "hub-a", RolloutOptions{
		Operation: "update", ValuesFile: filepath.Join(t.TempDir(), "missing"),
	}); err == nil {
		t.Error("missing plan values accepted")
	}
}

func TestParsePositiveAndLockErrors(t *testing.T) {
	for _, text := range []string{"", "abc", "0", "-1"} {
		if _, err := parsePositive(text); err == nil {
			t.Errorf("parsePositive(%q) accepted", text)
		}
	}
	if got, err := parsePositive("12"); err != nil || got != 12 {
		t.Errorf("parsePositive(12) = %d, %v", got, err)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LockRollout(file, "id"); err == nil {
		t.Error("lock under a file accepted")
	}
}

func TestSingleProvisionIDListError(t *testing.T) {
	ctx := context.Background()
	clients := kubetest.Clients(nil)
	fake := clients.Dyn.(*dynfake.FakeDynamicClient)
	fake.PrependReactor("list", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("list failed")
	})
	if _, err := singleProvisionID(ctx, clients.Dyn); err == nil {
		t.Error("list error accepted")
	}
}

func TestLockRolloutOpenError(t *testing.T) {
	dir := t.TempDir()
	idDir := filepath.Join(dir, "id")
	if err := os.MkdirAll(filepath.Join(idDir, ".lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := LockRollout(dir, "id"); err == nil {
		t.Error("lock path that is a directory accepted")
	}
}
