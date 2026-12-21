package ocloud

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func TestFleetSaveLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fleet.yaml")
	fleet := &Fleet{Hubs: []Hub{
		{Name: "hub-b", Kubeconfig: "b", Labels: map[string]string{"tier": "prod"}},
		{Name: "hub-a", Kubeconfig: "a", Context: "ctx", CAFile: "ca.pem"},
	}}
	if err := fleet.Save(path); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, %v", info.Mode(), err)
	}
	loaded, err := LoadFleet(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Hubs) != 2 || loaded.Hubs[0].Name != "hub-b" || loaded.Hubs[1].Context != "ctx" {
		t.Errorf("loaded = %+v", loaded)
	}
	empty, err := LoadFleet(filepath.Join(t.TempDir(), "missing.yaml"))
	if err != nil || len(empty.Hubs) != 0 {
		t.Errorf("missing = %+v, %v", empty, err)
	}
}

func TestFleetSelect(t *testing.T) {
	fleet := &Fleet{Hubs: []Hub{
		{Name: "b", Kubeconfig: "b", Labels: map[string]string{"tier": "prod"}},
		{Name: "a", Kubeconfig: "a", Labels: map[string]string{"tier": "dev"}},
		{Name: "c", Kubeconfig: "c", Labels: map[string]string{"tier": "prod"}},
	}}
	hubs, err := fleet.Select("tier=prod")
	if err != nil || len(hubs) != 2 || hubs[0].Name != "b" || hubs[1].Name != "c" {
		t.Errorf("select = %+v, %v", hubs, err)
	}
	hubs, err = fleet.Select("tier=missing")
	if err != nil || len(hubs) != 0 {
		t.Errorf("empty select = %+v, %v", hubs, err)
	}
	if _, err := fleet.Select("tier in ("); err == nil {
		t.Error("bad selector: expected an error")
	}
}

func TestFleetLoadEmptyAndRenameError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fleet.yaml")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fleet, err := LoadFleet(path)
	if err != nil || len(fleet.Hubs) != 0 {
		t.Errorf("empty file = %+v, %v", fleet, err)
	}

	dir := t.TempDir()
	target := filepath.Join(dir, "dest")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := (&Fleet{}).Save(target); err == nil {
		t.Error("rename over a directory: expected an error")
	}
}

func TestFanoutErrorWithoutMessage(t *testing.T) {
	result := Fanout(context.Background(), []Hub{{Name: "a"}}, FanoutOptions{}, func(context.Context, Hub) (*kube.Clients, error) {
		return kubetest.Clients(nil), nil
	}, func(context.Context, Hub, *kube.Clients) TargetResult {
		return TargetResult{Status: ResultError, Err: apierrors.NewServiceUnavailable("busy")}
	})
	if result.Results["a"].Error == "" {
		t.Errorf("error was not populated: %+v", result.Results["a"])
	}
}

func TestFleetLoadAndSaveErrors(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(bad, []byte("hubs: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFleet(bad); err == nil {
		t.Error("malformed fleet: expected an error")
	}
	duplicate := filepath.Join(dir, "duplicate.yaml")
	if err := os.WriteFile(duplicate, []byte("hubs:\n  - name: a\n    kubeconfig: a\n  - name: a\n    kubeconfig: b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFleet(duplicate); err == nil {
		t.Error("duplicate fleet: expected an error")
	}
	if err := (&Fleet{Hubs: []Hub{{Name: ""}}}).Save(filepath.Join(dir, "invalid.yaml")); err == nil {
		t.Error("invalid save: expected an error")
	}
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (&Fleet{}).Save(filepath.Join(blocker, "fleet.yaml")); err == nil {
		t.Error("save under a file: expected an error")
	}
}

func TestDefaultFleetPathHome(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "")
	home, _ := os.UserHomeDir()
	if got := DefaultFleetPath(); got != filepath.Join(home, ".config", "ocloud", "fleet.yaml") {
		t.Errorf("path = %q", got)
	}
}

func TestSelectorEdges(t *testing.T) {
	labels := map[string]string{"tier": "prod"}
	for _, text := range []string{"tier notin ()", "tier in (prod,)", "tier in prod", "tier in (prod", "tier)"} {
		if _, err := ParseSelector(text); err == nil {
			t.Errorf("%q: expected an error", text)
		}
	}
	selector, err := ParseSelector("missing!=prod")
	if err != nil || !selector.Matches(labels) {
		t.Errorf("missing != value: %v %v", selector, err)
	}
	selector, err = ParseSelector("tier=")
	if err != nil || selector.Matches(labels) {
		t.Errorf("empty value: %v %v", selector, err)
	}
}

func TestFanoutDefaultsAndErrors(t *testing.T) {
	hubs := []Hub{{Name: "a"}}
	factory := func(context.Context, Hub) (*kube.Clients, error) { return kubetest.Clients(nil), nil }
	result := Fanout(context.Background(), hubs, FanoutOptions{MaxParallel: 0, Retries: -1}, factory,
		func(context.Context, Hub, *kube.Clients) TargetResult {
			return TargetResult{Status: ResultError, Error: "boom"}
		})
	if result.Summary.Errors != 1 || result.Results["a"].Error != "boom" {
		t.Errorf("result = %+v", result)
	}
	attempts := 0
	Fanout(context.Background(), hubs, FanoutOptions{Retries: 2}, factory,
		func(context.Context, Hub, *kube.Clients) TargetResult {
			attempts++
			return TargetResult{Status: ResultError, Error: "permanent"}
		})
	if attempts != 1 {
		t.Errorf("fallback error attempts = %d", attempts)
	}
}

func TestRetryTransientContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := retryTransient(ctx, 2, func() error { return apierrors.NewServiceUnavailable("busy") })
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestFleetPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fleet.yaml")
	if err := os.WriteFile(path, []byte("hubs: []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFleet(path); err == nil || !strings.Contains(err.Error(), "permissions") {
		t.Errorf("err = %v", err)
	}
}

func TestFleetValidationAndMutation(t *testing.T) {
	fleet := &Fleet{}
	if err := fleet.Add(Hub{Name: "a", Kubeconfig: "a"}); err != nil {
		t.Fatal(err)
	}
	if err := fleet.Add(Hub{Name: "a", Kubeconfig: "b"}); err == nil {
		t.Error("duplicate add: expected an error")
	}
	if err := fleet.Add(Hub{Name: "b"}); err == nil {
		t.Error("missing kubeconfig: expected an error")
	}
	if _, ok := fleet.Get("a"); !ok {
		t.Error("hub a not found")
	}
	if _, ok := fleet.Get("missing"); ok {
		t.Error("unexpected hub")
	}
	if err := fleet.Remove("missing"); err == nil {
		t.Error("remove missing: expected an error")
	}
	if err := fleet.Remove("a"); err != nil || len(fleet.Hubs) != 0 {
		t.Errorf("remove = %v, %+v", err, fleet)
	}
	bad := &Fleet{Hubs: []Hub{{Name: "a", Kubeconfig: "a"}, {Name: "a", Kubeconfig: "b"}}}
	if err := bad.Validate(); err == nil {
		t.Error("duplicate validation: expected an error")
	}
}

func TestSelector(t *testing.T) {
	labels := map[string]string{"tier": "prod", "region": "east"}
	cases := []struct {
		selector string
		want     bool
		wantErr  bool
	}{
		{"", true, false},
		{"tier=prod", true, false},
		{"tier==prod", true, false},
		{"tier!=prod", false, false},
		{"tier!=dev", true, false},
		{"tier in (prod,stage)", true, false},
		{"tier in (dev,stage)", false, false},
		{"tier notin (dev,stage)", true, false},
		{"tier notin (prod)", false, false},
		{"tier", true, false},
		{"!tier", false, false},
		{"!missing", true, false},
		{"region=east,tier=prod", true, false},
		{"tier in (", false, true},
		{"tier in ()", false, true},
	}
	for _, tc := range cases {
		selector, err := ParseSelector(tc.selector)
		if (err != nil) != tc.wantErr {
			t.Errorf("%q: err = %v", tc.selector, err)
			continue
		}
		if err == nil && selector.Matches(labels) != tc.want {
			t.Errorf("%q: match = %v", tc.selector, selector.Matches(labels))
		}
	}
}

func TestParseLabels(t *testing.T) {
	labels, err := ParseLabels("region=east, tier=prod")
	if err != nil || labels["region"] != "east" || labels["tier"] != "prod" {
		t.Errorf("labels = %v, %v", labels, err)
	}
	if labels, err := ParseLabels(""); err != nil || labels != nil {
		t.Errorf("empty = %v, %v", labels, err)
	}
	if _, err := ParseLabels("novalue"); err == nil {
		t.Error("invalid label: expected an error")
	}
}

func TestResolveHubPath(t *testing.T) {
	fleetPath := filepath.Join(string(os.PathSeparator), "tmp", "fleet", "fleet.yaml")
	if got := ResolveHubPath(fleetPath, "kubeconfig"); got != filepath.Join(string(os.PathSeparator), "tmp", "fleet", "kubeconfig") {
		t.Errorf("relative = %q", got)
	}
	if got := ResolveHubPath(fleetPath, "/absolute"); got != "/absolute" {
		t.Errorf("absolute = %q", got)
	}
	if got := ResolveHubPath(fleetPath, ""); got != "" {
		t.Errorf("empty = %q", got)
	}
	home, _ := os.UserHomeDir()
	if got := ResolveHubPath(fleetPath, "~/kube"); got != filepath.Join(home, "kube") {
		t.Errorf("home = %q", got)
	}
}

func TestDefaultFleetPath(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/tmp/xdg")
	if got := DefaultFleetPath(); got != filepath.Join("/tmp/xdg", "ocloud", "fleet.yaml") {
		t.Errorf("path = %q", got)
	}
}

func TestFanoutResultsAndExit(t *testing.T) {
	hubs := []Hub{{Name: "pass"}, {Name: "fail"}, {Name: "error"}}
	factory := func(context.Context, Hub) (*kube.Clients, error) { return kubetest.Clients(nil), nil }
	result := Fanout(context.Background(), hubs, FanoutOptions{MaxParallel: 2}, factory,
		func(_ context.Context, hub Hub, _ *kube.Clients) TargetResult {
			switch hub.Name {
			case "pass":
				return TargetResult{Status: ResultPass}
			case "fail":
				return TargetResult{Status: ResultFail}
			default:
				return TargetResult{Status: ResultError, Error: "boom", Err: errors.New("boom")}
			}
		})
	if result.Summary.Total != 3 || result.Summary.Passed != 1 || result.Summary.Failed != 1 || result.Summary.Errors != 1 {
		t.Errorf("summary = %+v", result.Summary)
	}
	if result.Results["pass"].Status != ResultPass || result.Results["fail"].Status != ResultFail || result.Results["error"].Status != ResultError {
		t.Errorf("results = %+v", result.Results)
	}
	if result.ExitCode() != 1 {
		t.Errorf("exit = %d", result.ExitCode())
	}
	if names := result.SortedHubNames(); strings.Join(names, ",") != "error,fail,pass" {
		t.Errorf("names = %v", names)
	}

	passOnly := Fanout(context.Background(), hubs[:1], FanoutOptions{}, factory,
		func(context.Context, Hub, *kube.Clients) TargetResult { return TargetResult{Status: ResultPass} })
	if passOnly.ExitCode() != 0 {
		t.Errorf("pass exit = %d", passOnly.ExitCode())
	}
	failOnly := Fanout(context.Background(), hubs[1:2], FanoutOptions{}, factory,
		func(context.Context, Hub, *kube.Clients) TargetResult { return TargetResult{Status: ResultFail} })
	if failOnly.ExitCode() != 2 {
		t.Errorf("fail exit = %d", failOnly.ExitCode())
	}
}

func TestFanoutBoundsConcurrency(t *testing.T) {
	hubs := []Hub{{Name: "a"}, {Name: "b"}, {Name: "c"}, {Name: "d"}, {Name: "e"}, {Name: "f"}}
	factory := func(context.Context, Hub) (*kube.Clients, error) { return kubetest.Clients(nil), nil }
	var current, maxSeen int32
	Fanout(context.Background(), hubs, FanoutOptions{MaxParallel: 2}, factory,
		func(context.Context, Hub, *kube.Clients) TargetResult {
			n := atomic.AddInt32(&current, 1)
			for {
				old := atomic.LoadInt32(&maxSeen)
				if n <= old || atomic.CompareAndSwapInt32(&maxSeen, old, n) {
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
			atomic.AddInt32(&current, -1)
			return TargetResult{Status: ResultPass}
		})
	if maxSeen > 2 {
		t.Errorf("max concurrency = %d", maxSeen)
	}
}

func TestFanoutRetries(t *testing.T) {
	hubs := []Hub{{Name: "a"}}
	factory := func(context.Context, Hub) (*kube.Clients, error) { return kubetest.Clients(nil), nil }
	attempts := 0
	result := Fanout(context.Background(), hubs, FanoutOptions{Retries: 2}, factory,
		func(context.Context, Hub, *kube.Clients) TargetResult {
			attempts++
			if attempts < 3 {
				return TargetResult{Status: ResultError, Err: apierrors.NewServiceUnavailable("busy")}
			}
			return TargetResult{Status: ResultPass}
		})
	if attempts != 3 || result.Results["a"].Status != ResultPass {
		t.Errorf("attempts = %d, result = %+v", attempts, result.Results["a"])
	}

	attempts = 0
	Fanout(context.Background(), hubs, FanoutOptions{Retries: 2}, factory,
		func(context.Context, Hub, *kube.Clients) TargetResult {
			attempts++
			return TargetResult{Status: ResultError, Err: errors.New("permanent")}
		})
	if attempts != 1 {
		t.Errorf("non-transient attempts = %d", attempts)
	}
}

func TestFanoutFactoryError(t *testing.T) {
	result := Fanout(context.Background(), []Hub{{Name: "a"}}, FanoutOptions{}, func(context.Context, Hub) (*kube.Clients, error) {
		return nil, errors.New("no kubeconfig")
	}, func(context.Context, Hub, *kube.Clients) TargetResult { return TargetResult{Status: ResultPass} })
	if result.Summary.Errors != 1 || result.Results["a"].Status != ResultError {
		t.Errorf("result = %+v", result)
	}
}

func TestCheckCounts(t *testing.T) {
	checks := []Check{{Status: CheckOK}, {Status: CheckWarn}, {Status: CheckFail}, {Status: CheckFail}}
	fails, warns := CheckCounts(checks)
	if fails != 2 || warns != 1 {
		t.Errorf("fails=%d warns=%d", fails, warns)
	}
}
