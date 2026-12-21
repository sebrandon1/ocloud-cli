package ocloud

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

const onboardYAML = `pool: pool-a
servers:
  - name: server-a
    bootMACAddress: 02:00:00:00:00:01
    bmc:
      address: redfish-virtualmedia+https://192.0.2.10/redfish/v1/Systems/1
      credentialsFile: creds.yaml
      insecureTLS: true
`

func writeOnboardFile(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "servers.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "creds.yaml"), []byte("username: admin\npassword: hunter2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadOnboardServers(t *testing.T) {
	path := writeOnboardFile(t, onboardYAML)
	cfg, servers, hash, err := LoadOnboardServers(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Pool.Name != "pool-a" || len(servers) != 1 || servers[0].Name != "server-a" || hash == "" {
		t.Errorf("cfg=%+v servers=%+v hash=%q", cfg, servers, hash)
	}

	hosts := writeOnboardFile(t, "hosts:\n  - name: server-b\n    bootInterface: ens3f0\n    bmc:\n      address: redfish-virtualmedia+https://192.0.2.11/redfish/v1/Systems/1\n      credentialsFile: creds.yaml\n")
	cfg, servers, _, err = LoadOnboardServers(hosts, "pool-b")
	if err != nil || cfg.Pool.Name != "pool-b" || len(servers) != 1 || servers[0].Name != "server-b" {
		t.Errorf("hosts alias: cfg=%+v servers=%+v err=%v", cfg, servers, err)
	}

	for name, body := range map[string]string{
		"no servers": "pool: pool-a\n",
		"no pool":    "servers:\n  - name: server-a\n    bootMACAddress: 02:00:00:00:00:01\n    bmc:\n      address: redfish-virtualmedia+https://192.0.2.10/redfish/v1/Systems/1\n      credentialsFile: creds.yaml\n",
		"bad server": "pool: pool-a\nservers:\n  - name: server-a\n    bmc:\n      address: redfish-virtualmedia+https://192.0.2.10/redfish/v1/Systems/1\n      credentialsFile: creds.yaml\n",
	} {
		path := writeOnboardFile(t, body)
		if _, _, _, err := LoadOnboardServers(path, ""); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func useStageRunner(t *testing.T, fn func(context.Context, *kube.Clients, *LabConfig, OnboardServer, string, OnboardOptions) OnboardStageResult) {
	t.Helper()
	prev := runOnboardStage
	runOnboardStage = fn
	t.Cleanup(func() { runOnboardStage = prev })
}

func TestRunOnboardingPipeline(t *testing.T) {
	path := writeOnboardFile(t, onboardYAML)
	cfg, servers, hash, err := LoadOnboardServers(path, "")
	if err != nil {
		t.Fatal(err)
	}
	useStageRunner(t, func(_ context.Context, _ *kube.Clients, _ *LabConfig, server OnboardServer, stage string, _ OnboardOptions) OnboardStageResult {
		return OnboardStageResult{Server: server.Name, Stage: stage, Result: StepPass, Detail: "ok"}
	})
	dir := t.TempDir()
	report, err := RunOnboarding(context.Background(), kubetest.Clients(nil), cfg, servers, hash, OnboardOptions{
		Pipeline: []string{"add", "inspect", "onboard"}, StateDir: filepath.Join(dir, "state"),
		EvidenceDir: filepath.Join(dir, "evidence"), MaxParallel: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Results) != 3 || report.RunID == "" {
		t.Fatalf("report = %+v", report)
	}
	stateFile := filepath.Join(dir, "state", report.RunID+".json")
	if info, err := os.Stat(stateFile); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("state file = %v, %v", info, err)
	}
	evidence := filepath.Join(dir, "evidence", "server-a", "add.json")
	if info, err := os.Stat(evidence); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("evidence = %v, %v", info, err)
	}
}

func TestRunOnboardingResume(t *testing.T) {
	path := writeOnboardFile(t, onboardYAML)
	cfg, servers, hash, err := LoadOnboardServers(path, "")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	useStageRunner(t, func(_ context.Context, _ *kube.Clients, _ *LabConfig, server OnboardServer, stage string, _ OnboardOptions) OnboardStageResult {
		calls++
		return OnboardStageResult{Server: server.Name, Stage: stage, Result: StepPass}
	})
	dir := t.TempDir()
	opts := OnboardOptions{Pipeline: []string{"add", "inspect"}, StateDir: filepath.Join(dir, "state")}
	if _, err := RunOnboarding(context.Background(), kubetest.Clients(nil), cfg, servers, hash, opts); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d", calls)
	}
	opts.Resume = true
	report, err := RunOnboarding(context.Background(), kubetest.Clients(nil), cfg, servers, hash, opts)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Errorf("resume reran completed stages: %d", calls)
	}
	for _, result := range report.Results {
		if result.Result != StepSkip {
			t.Errorf("resume result = %+v", result)
		}
	}

	// A changed host file is refused.
	if err := os.WriteFile(path, []byte(onboardYAML+"# changed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, newHash, err := LoadOnboardServers(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RunOnboarding(context.Background(), kubetest.Clients(nil), cfg, servers, newHash, opts); err == nil || !strings.Contains(err.Error(), "changed") {
		t.Errorf("changed file: %v", err)
	}
}

func TestRunOnboardingFailureSkipsRemaining(t *testing.T) {
	path := writeOnboardFile(t, onboardYAML)
	cfg, servers, hash, err := LoadOnboardServers(path, "")
	if err != nil {
		t.Fatal(err)
	}
	useStageRunner(t, func(_ context.Context, _ *kube.Clients, _ *LabConfig, server OnboardServer, stage string, _ OnboardOptions) OnboardStageResult {
		result := StepPass
		if stage == "inspect" {
			result = StepFail
		}
		return OnboardStageResult{Server: server.Name, Stage: stage, Result: result}
	})
	report, err := RunOnboarding(context.Background(), kubetest.Clients(nil), cfg, servers, hash, OnboardOptions{
		Pipeline: []string{"add", "inspect", "onboard"}, StateDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !report.Failed() {
		t.Error("expected the report to fail")
	}
	want := []StepResult{StepPass, StepFail, StepSkip}
	for i, result := range report.Results {
		if result.Result != want[i] {
			t.Errorf("results = %+v", report.Results)
		}
	}
}

func TestRunOnboardingDefaultPipeline(t *testing.T) {
	path := writeOnboardFile(t, onboardYAML)
	cfg, servers, hash, err := LoadOnboardServers(path, "")
	if err != nil {
		t.Fatal(err)
	}
	useStageRunner(t, func(_ context.Context, _ *kube.Clients, _ *LabConfig, server OnboardServer, stage string, _ OnboardOptions) OnboardStageResult {
		return OnboardStageResult{Server: server.Name, Stage: stage, Result: StepPass}
	})
	report, err := RunOnboarding(context.Background(), kubetest.Clients(nil), cfg, servers, hash, OnboardOptions{
		StateDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Results) != 3 {
		t.Errorf("default pipeline results = %+v", report.Results)
	}
}

func TestRunOnboardingDefaultStateDir(t *testing.T) {
	t.Chdir(t.TempDir())
	path := writeOnboardFile(t, onboardYAML)
	cfg, servers, hash, err := LoadOnboardServers(path, "")
	if err != nil {
		t.Fatal(err)
	}
	useStageRunner(t, func(_ context.Context, _ *kube.Clients, _ *LabConfig, server OnboardServer, stage string, _ OnboardOptions) OnboardStageResult {
		return OnboardStageResult{Server: server.Name, Stage: stage, Result: StepPass}
	})
	report, err := RunOnboarding(context.Background(), kubetest.Clients(nil), cfg, servers, hash, OnboardOptions{
		Pipeline: []string{"add"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(".ocloud", "onboarding", report.RunID+".json")); err != nil {
		t.Errorf("default state dir: %v", err)
	}
}

func TestRunOnboardingRejectsUnknownStage(t *testing.T) {
	_, err := RunOnboarding(context.Background(), kubetest.Clients(nil), &LabConfig{}, nil, "hash",
		OnboardOptions{Pipeline: []string{"bogus"}, StateDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "unknown pipeline stage") {
		t.Fatalf("err = %v", err)
	}
}

func TestRunOnboardingDryRunWritesNoState(t *testing.T) {
	path := writeOnboardFile(t, onboardYAML)
	cfg, servers, hash, err := LoadOnboardServers(path, "")
	if err != nil {
		t.Fatal(err)
	}
	useStageRunner(t, func(_ context.Context, _ *kube.Clients, _ *LabConfig, server OnboardServer, stage string, _ OnboardOptions) OnboardStageResult {
		return OnboardStageResult{Server: server.Name, Stage: stage, Result: StepSkip, Detail: "dry-run"}
	})
	stateDir := filepath.Join(t.TempDir(), "state")
	_, err = RunOnboarding(context.Background(), kubetest.Clients(nil), cfg, servers, hash, OnboardOptions{
		Pipeline: []string{"add"}, StateDir: stateDir, DryRun: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stateDir); !os.IsNotExist(err) {
		t.Errorf("dry run wrote state: %v", err)
	}
}

func TestRunOnboardingBoundsParallelism(t *testing.T) {
	servers := make([]OnboardServer, 6)
	for i := range servers {
		servers[i].Name = string(rune('a' + i))
	}
	cfg := &LabConfig{Pool: PoolConfig{Name: "pool-a"}}
	var current, maxSeen int32
	useStageRunner(t, func(_ context.Context, _ *kube.Clients, _ *LabConfig, server OnboardServer, stage string, _ OnboardOptions) OnboardStageResult {
		n := atomic.AddInt32(&current, 1)
		for {
			old := atomic.LoadInt32(&maxSeen)
			if n <= old || atomic.CompareAndSwapInt32(&maxSeen, old, n) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
		atomic.AddInt32(&current, -1)
		return OnboardStageResult{Server: server.Name, Stage: stage, Result: StepPass}
	})
	_, err := RunOnboarding(context.Background(), kubetest.Clients(nil), cfg, servers, "hash", OnboardOptions{
		Pipeline: []string{"add"}, StateDir: t.TempDir(), MaxParallel: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if maxSeen > 2 {
		t.Errorf("max concurrency = %d", maxSeen)
	}
}

func TestDefaultStages(t *testing.T) {
	path := writeOnboardFile(t, onboardYAML)
	cfg, servers, _, err := LoadOnboardServers(path, "")
	if err != nil {
		t.Fatal(err)
	}
	clients := kubetest.Clients(nil)
	result := defaultRunOnboardStage(context.Background(), clients, cfg, servers[0], "add", OnboardOptions{})
	if result.Result != StepPass {
		t.Errorf("add = %+v", result)
	}
	if _, _, err := GetServer(context.Background(), clients.Dyn, "pool-a", "server-a"); err != nil {
		t.Errorf("BareMetalHost was not created: %v", err)
	}

	// A second add is idempotent and skips.
	result = defaultRunOnboardStage(context.Background(), clients, cfg, servers[0], "add", OnboardOptions{})
	if result.Result != StepSkip {
		t.Errorf("second add = %+v", result)
	}

	bmh := kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "pool-a", "server-b", map[string]any{
		"status": map[string]any{"provisioning": map[string]any{"state": "available"}},
	})
	clients = kubetest.Clients(nil, bmh)
	server := OnboardServer{ServerConfig: ServerConfig{Name: "server-b"}}
	if result := defaultRunOnboardStage(context.Background(), clients, cfg, server, "onboard", OnboardOptions{}); result.Result != StepPass {
		t.Errorf("onboard = %+v", result)
	}
}

func TestFirmwareAndBootGates(t *testing.T) {
	clients := kubetest.Clients(nil, hwProfileObj("p1"))
	cfg := &LabConfig{}
	server := OnboardServer{
		ServerConfig:    ServerConfig{Name: "server-a"},
		HardwareProfile: "p1",
		FirmwareImage:   "https://images.example.com/firmware.iso",
	}
	if result := defaultRunOnboardStage(context.Background(), clients, cfg, server, "firmware", OnboardOptions{}); result.Result != StepFail || !strings.Contains(result.Detail, "allow-reboot") {
		t.Errorf("firmware gate = %+v", result)
	}
	server.FirmwareImage = ""
	if result := defaultRunOnboardStage(context.Background(), clients, cfg, server, "firmware", OnboardOptions{}); result.Result != StepPass {
		t.Errorf("profile validation = %+v", result)
	}
	server.BootImage = "https://images.example.com/boot.iso"
	if result := defaultRunOnboardStage(context.Background(), clients, cfg, server, "boot", OnboardOptions{DryRun: true}); result.Result != StepSkip {
		t.Errorf("boot dry-run = %+v", result)
	}
}

func fakeOnboardBMC(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/redfish/v1/Systems/1" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"PowerState":"On","Links":{"ManagedBy":[{"@odata.id":"/redfish/v1/Managers/1"}]}}`))
		case r.URL.Path == "/redfish/v1/Systems/1" && r.Method == http.MethodPatch:
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Path == "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset" && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Path == "/redfish/v1/Managers/1/VirtualMedia" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"/redfish/v1/Managers/1/VirtualMedia/1"}]}`))
		case r.URL.Path == "/redfish/v1/Managers/1/VirtualMedia/1" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"Name":"Virtual CD","MediaTypes":["CD"],"Actions":{"#VirtualMedia.InsertMedia":{"target":"/redfish/v1/Managers/1/VirtualMedia/1/Actions/VirtualMedia.InsertMedia"},"#VirtualMedia.EjectMedia":{"target":"/redfish/v1/Managers/1/VirtualMedia/1/Actions/VirtualMedia.EjectMedia"}}}`))
		case r.URL.Path == "/redfish/v1/Managers/1/VirtualMedia/1/Actions/VirtualMedia.InsertMedia" && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Path == "/redfish/v1/Managers/1/VirtualMedia/1/Actions/VirtualMedia.EjectMedia" && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func onboardTestServer(t *testing.T, srv *httptest.Server) (string, OnboardServer) {
	t.Helper()
	path := writeOnboardFile(t, onboardYAML)
	_, servers, _, err := LoadOnboardServers(path, "")
	if err != nil {
		t.Fatal(err)
	}
	server := servers[0]
	server.BMC.Address = "redfish-virtualmedia+" + srv.URL + "/redfish/v1/Systems/1"
	server.BMC.InsecureTLS = true
	return path, OnboardServer{ServerConfig: server.ServerConfig}
}

func TestOnboardRedfishClient(t *testing.T) {
	srv := fakeOnboardBMC(t)
	path, server := onboardTestServer(t, srv)
	cfg, _, _, err := LoadOnboardServers(path, "")
	if err != nil {
		t.Fatal(err)
	}
	server.BMC = cfg.Servers[0].BMC
	server.BMC.Address = "redfish-virtualmedia+" + srv.URL + "/redfish/v1/Systems/1"
	server.BMC.InsecureTLS = true
	if _, err := onboardRedfishClient(cfg, server); err != nil {
		t.Fatalf("client: %v", err)
	}
	server.BMC.CredentialsFile = "missing.yaml"
	if _, err := onboardRedfishClient(cfg, server); err == nil {
		t.Error("missing credentials: expected an error")
	}
}

func TestFirmwareAndBootWithRedfish(t *testing.T) {
	srv := fakeOnboardBMC(t)
	path, server := onboardTestServer(t, srv)
	cfg, _, _, err := LoadOnboardServers(path, "")
	if err != nil {
		t.Fatal(err)
	}
	server.BMC = cfg.Servers[0].BMC
	server.BMC.Address = "redfish-virtualmedia+" + srv.URL + "/redfish/v1/Systems/1"
	server.BMC.InsecureTLS = true
	server.HardwareProfile = "p1"
	server.FirmwareImage = "https://images.example.com/firmware.iso"
	clients := kubetest.Clients(nil, hwProfileObj("p1"))

	if result := defaultRunOnboardStage(context.Background(), clients, cfg, server, "firmware", OnboardOptions{AllowReboot: true, Confirm: true}); result.Result != StepPass {
		t.Errorf("firmware = %+v", result)
	}
	if result := defaultRunOnboardStage(context.Background(), clients, cfg, server, "firmware", OnboardOptions{AllowReboot: true}); result.Result != StepFail {
		t.Errorf("firmware without confirm = %+v", result)
	}

	server.BootImage = "https://images.example.com/boot.iso"
	if result := defaultRunOnboardStage(context.Background(), clients, cfg, server, "boot", OnboardOptions{}); result.Result != StepPass {
		t.Errorf("boot image = %+v", result)
	}
	server.BootImage = ""
	if result := defaultRunOnboardStage(context.Background(), clients, cfg, server, "boot", OnboardOptions{BootTarget: "Pxe"}); result.Result != StepPass {
		t.Errorf("boot target = %+v", result)
	}
	if result := defaultRunOnboardStage(context.Background(), clients, cfg, server, "boot", OnboardOptions{}); result.Result != StepSkip {
		t.Errorf("no boot config = %+v", result)
	}
}

func TestDefaultStageErrors(t *testing.T) {
	cfg := &LabConfig{Pool: PoolConfig{Name: "pool-a"}}
	server := OnboardServer{ServerConfig: ServerConfig{Name: "missing"}}
	if result := defaultRunOnboardStage(context.Background(), kubetest.Clients(nil), cfg, server, "add", OnboardOptions{}); result.Result != StepFail {
		t.Errorf("add missing server = %+v", result)
	}
	if result := defaultRunOnboardStage(context.Background(), kubetest.Clients(nil), cfg, server, "inspect", OnboardOptions{}); result.Result != StepFail {
		t.Errorf("inspect missing = %+v", result)
	}
	if result := defaultRunOnboardStage(context.Background(), kubetest.Clients(nil), cfg, server, "onboard", OnboardOptions{}); result.Result != StepFail {
		t.Errorf("onboard missing = %+v", result)
	}
	if result := defaultRunOnboardStage(context.Background(), kubetest.Clients(nil), cfg, server, "bogus", OnboardOptions{}); result.Result != StepFail {
		t.Errorf("unknown stage = %+v", result)
	}

	bmh := kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "pool-a", "server-a", map[string]any{
		"status": map[string]any{
			"provisioning": map[string]any{"state": "provisioning"},
			"errorMessage": "no bootable device",
		},
	})
	clients := kubetest.Clients(nil, bmh)
	server.Name = "server-a"
	if result := defaultRunOnboardStage(context.Background(), clients, cfg, server, "onboard", OnboardOptions{}); result.Result != StepFail {
		t.Errorf("onboard error = %+v", result)
	}
}

func TestOnboardStateErrors(t *testing.T) {
	dir := t.TempDir()
	if _, err := readOnboardState(filepath.Join(dir, "missing.json")); err == nil {
		t.Error("missing state: expected an error")
	}
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readOnboardState(bad); err == nil {
		t.Error("malformed state: expected an error")
	}
	versioned := filepath.Join(dir, "version.json")
	if err := os.WriteFile(versioned, []byte(`{"version":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readOnboardState(versioned); err == nil {
		t.Error("future version: expected an error")
	}
	valid := filepath.Join(dir, "valid.json")
	if err := os.WriteFile(valid, []byte(`{"version":1,"runId":"r","servers":null}`), 0o600); err != nil {
		t.Fatal(err)
	}
	state, err := readOnboardState(valid)
	if err != nil || state.Servers == nil {
		t.Errorf("valid state = %+v, %v", state, err)
	}
	if _, _, err := loadLatestOnboardState(filepath.Join(dir, "empty"), ""); err == nil {
		t.Error("empty state dir: expected an error")
	}
	if _, _, err := loadLatestOnboardState(dir, "missing"); err == nil {
		t.Error("missing run: expected an error")
	}

	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := saveOnboardState(filepath.Join(blocker, "state"), state); err == nil {
		t.Error("save under a file: expected an error")
	}
}

func TestRunOnboardingRunIDAndPipelineConflicts(t *testing.T) {
	path := writeOnboardFile(t, onboardYAML)
	cfg, servers, hash, err := LoadOnboardServers(path, "")
	if err != nil {
		t.Fatal(err)
	}
	useStageRunner(t, func(_ context.Context, _ *kube.Clients, _ *LabConfig, server OnboardServer, stage string, _ OnboardOptions) OnboardStageResult {
		return OnboardStageResult{Server: server.Name, Stage: stage, Result: StepPass}
	})
	stateDir := t.TempDir()
	opts := OnboardOptions{Pipeline: []string{"add"}, StateDir: stateDir, RunID: "run-1"}
	if _, err := RunOnboarding(context.Background(), kubetest.Clients(nil), cfg, servers, hash, opts); err != nil {
		t.Fatal(err)
	}
	if _, err := RunOnboarding(context.Background(), kubetest.Clients(nil), cfg, servers, hash, opts); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("duplicate run id: %v", err)
	}
	resume := opts
	resume.Resume = true
	resume.Pipeline = []string{"add", "inspect"}
	if _, err := RunOnboarding(context.Background(), kubetest.Clients(nil), cfg, servers, hash, resume); err == nil || !strings.Contains(err.Error(), "pipeline changed") {
		t.Errorf("changed pipeline: %v", err)
	}
	resume.Pipeline = []string{"add"}
	resume.RunID = "missing"
	if _, err := RunOnboarding(context.Background(), kubetest.Clients(nil), cfg, servers, hash, resume); err == nil {
		t.Error("missing run: expected an error")
	}
}

func TestLoadOnboardServersReadErrors(t *testing.T) {
	if _, _, _, err := LoadOnboardServers(filepath.Join(t.TempDir(), "missing"), ""); err == nil {
		t.Error("missing file: expected an error")
	}
	bad := writeOnboardFile(t, "servers: [")
	if _, _, _, err := LoadOnboardServers(bad, ""); err == nil {
		t.Error("malformed file: expected an error")
	}
	both := writeOnboardFile(t, onboardYAML+"hosts:\n  - name: server-b\n    bootInterface: ens3f0\n    bmc:\n      address: redfish-virtualmedia+https://192.0.2.11/redfish/v1/Systems/1\n      credentialsFile: creds.yaml\n")
	_, servers, _, err := LoadOnboardServers(both, "")
	if err != nil || len(servers) != 2 {
		t.Errorf("servers = %d, %v", len(servers), err)
	}
}

func TestRunOnboardingStateSaveError(t *testing.T) {
	path := writeOnboardFile(t, onboardYAML)
	cfg, servers, hash, err := LoadOnboardServers(path, "")
	if err != nil {
		t.Fatal(err)
	}
	useStageRunner(t, func(_ context.Context, _ *kube.Clients, _ *LabConfig, server OnboardServer, stage string, _ OnboardOptions) OnboardStageResult {
		return OnboardStageResult{Server: server.Name, Stage: stage, Result: StepPass}
	})
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = RunOnboarding(context.Background(), kubetest.Clients(nil), cfg, servers, hash, OnboardOptions{
		Pipeline: []string{"add"}, StateDir: filepath.Join(blocker, "state"),
	})
	if err == nil {
		t.Error("state save: expected an error")
	}
}

func TestFirmwareAndBootErrorPaths(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	path, server := onboardTestServer(t, srv)
	cfg, _, _, err := LoadOnboardServers(path, "")
	if err != nil {
		t.Fatal(err)
	}
	server.BMC = cfg.Servers[0].BMC
	server.BMC.Address = "redfish-virtualmedia+" + srv.URL + "/redfish/v1/Systems/1"
	server.BMC.InsecureTLS = true
	server.HardwareProfile = "p1"
	server.FirmwareImage = "https://images.example.com/firmware.iso"
	clients := kubetest.Clients(nil, hwProfileObj("p1"))
	if result := defaultRunOnboardStage(context.Background(), clients, cfg, server, "firmware", OnboardOptions{AllowReboot: true, Confirm: true}); result.Result != StepFail {
		t.Errorf("firmware Redfish failure = %+v", result)
	}
	server.FirmwareImage = ""
	server.HardwareProfile = "missing"
	if result := defaultRunOnboardStage(context.Background(), clients, cfg, server, "firmware", OnboardOptions{}); result.Result != StepFail {
		t.Errorf("missing profile = %+v", result)
	}
	server.HardwareProfile = ""
	if result := defaultRunOnboardStage(context.Background(), clients, cfg, server, "firmware", OnboardOptions{}); result.Result != StepSkip {
		t.Errorf("no firmware config = %+v", result)
	}
	server.HardwareProfile = "p1"
	server.FirmwareImage = "https://images.example.com/firmware.iso"
	if result := defaultRunOnboardStage(context.Background(), clients, cfg, server, "firmware", OnboardOptions{DryRun: true}); result.Result != StepSkip {
		t.Errorf("firmware dry-run = %+v", result)
	}

	server.BootImage = "https://images.example.com/boot.iso"
	server.BMC.CredentialsFile = "missing.yaml"
	if result := defaultRunOnboardStage(context.Background(), clients, cfg, server, "boot", OnboardOptions{}); result.Result != StepFail {
		t.Errorf("boot credentials = %+v", result)
	}
}

func TestLoadLatestOnboardStatePicksNewest(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "old.json")
	newer := filepath.Join(dir, "new.json")
	for _, path := range []string{old, newer} {
		if err := os.WriteFile(path, []byte(`{"version":1,"runId":"`+filepath.Base(path)+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oldTime := time.Now().Add(-time.Hour)
	if err := os.Chtimes(old, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	path, state, err := loadLatestOnboardState(dir, "")
	if err != nil || path != newer || state.RunID != "new.json" {
		t.Errorf("path=%q state=%+v err=%v", path, state, err)
	}
}

func TestWriteOnboardEvidenceError(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := writeOnboardEvidence(filepath.Join(blocker, "evidence"), "server", "add", OnboardStageResult{}); err == nil {
		t.Error("expected an evidence write error")
	}
}

func fakeOnboardBMCWithFailures(t *testing.T) (*httptest.Server, *atomic.Bool, *atomic.Bool, *atomic.Bool) {
	t.Helper()
	var failInsert, failPatch, failReset atomic.Bool
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/redfish/v1/Systems/1" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"PowerState":"On","Links":{"ManagedBy":[{"@odata.id":"/redfish/v1/Managers/1"}]}}`))
		case r.URL.Path == "/redfish/v1/Systems/1" && r.Method == http.MethodPatch:
			if failPatch.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Path == "/redfish/v1/Systems/1/Actions/ComputerSystem.Reset" && r.Method == http.MethodPost:
			if failReset.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Path == "/redfish/v1/Managers/1/VirtualMedia" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"/redfish/v1/Managers/1/VirtualMedia/1"}]}`))
		case r.URL.Path == "/redfish/v1/Managers/1/VirtualMedia/1" && r.Method == http.MethodGet:
			_, _ = w.Write([]byte(`{"Name":"Virtual CD","MediaTypes":["CD"],"Actions":{"#VirtualMedia.InsertMedia":{"target":"/redfish/v1/Managers/1/VirtualMedia/1/Actions/VirtualMedia.InsertMedia"}}}`))
		case r.URL.Path == "/redfish/v1/Managers/1/VirtualMedia/1/Actions/VirtualMedia.InsertMedia" && r.Method == http.MethodPost:
			if failInsert.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &failInsert, &failPatch, &failReset
}

func TestFirmwareAndBootActionErrors(t *testing.T) {
	srv, failInsert, failPatch, failReset := fakeOnboardBMCWithFailures(t)
	path, server := onboardTestServer(t, srv)
	cfg, _, _, err := LoadOnboardServers(path, "")
	if err != nil {
		t.Fatal(err)
	}
	server.BMC = cfg.Servers[0].BMC
	server.BMC.Address = "redfish-virtualmedia+" + srv.URL + "/redfish/v1/Systems/1"
	server.BMC.InsecureTLS = true
	server.HardwareProfile = "p1"
	server.FirmwareImage = "https://images.example.com/firmware.iso"
	clients := kubetest.Clients(nil, hwProfileObj("p1"))

	failInsert.Store(true)
	if result := defaultRunOnboardStage(context.Background(), clients, cfg, server, "firmware", OnboardOptions{AllowReboot: true, Confirm: true}); result.Result != StepFail {
		t.Errorf("insert failure = %+v", result)
	}
	failInsert.Store(false)
	failPatch.Store(true)
	if result := defaultRunOnboardStage(context.Background(), clients, cfg, server, "firmware", OnboardOptions{AllowReboot: true, Confirm: true}); result.Result != StepFail {
		t.Errorf("boot override failure = %+v", result)
	}
	failPatch.Store(false)
	failReset.Store(true)
	if result := defaultRunOnboardStage(context.Background(), clients, cfg, server, "firmware", OnboardOptions{AllowReboot: true, Confirm: true}); result.Result != StepFail {
		t.Errorf("reset failure = %+v", result)
	}
	failReset.Store(false)

	server.BootImage = "https://images.example.com/boot.iso"
	failInsert.Store(true)
	if result := defaultRunOnboardStage(context.Background(), clients, cfg, server, "boot", OnboardOptions{}); result.Result != StepFail {
		t.Errorf("boot insert failure = %+v", result)
	}
	failInsert.Store(false)
	failPatch.Store(true)
	if result := defaultRunOnboardStage(context.Background(), clients, cfg, server, "boot", OnboardOptions{}); result.Result != StepFail {
		t.Errorf("boot patch failure = %+v", result)
	}
}

func TestDefaultStageDryRunBranches(t *testing.T) {
	cfg := &LabConfig{Pool: PoolConfig{Name: "pool-a"}}
	server := OnboardServer{ServerConfig: ServerConfig{Name: "server-a"}}
	if result := defaultRunOnboardStage(context.Background(), kubetest.Clients(nil), cfg, server, "onboard", OnboardOptions{DryRun: true}); result.Result != StepSkip {
		t.Errorf("onboard dry-run = %+v", result)
	}
	bmh := kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "pool-a", "server-a", map[string]any{
		"status": map[string]any{"provisioning": map[string]any{"state": "available"}},
	})
	if result := defaultRunOnboardStage(context.Background(), kubetest.Clients(nil, bmh), cfg, server, "inspect", OnboardOptions{}); result.Result != StepPass {
		t.Errorf("inspect = %+v", result)
	}
}

func TestRunOnboardingEvidenceError(t *testing.T) {
	path := writeOnboardFile(t, onboardYAML)
	cfg, servers, hash, err := LoadOnboardServers(path, "")
	if err != nil {
		t.Fatal(err)
	}
	useStageRunner(t, func(_ context.Context, _ *kube.Clients, _ *LabConfig, server OnboardServer, stage string, _ OnboardOptions) OnboardStageResult {
		return OnboardStageResult{Server: server.Name, Stage: stage, Result: StepPass}
	})
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	report, err := RunOnboarding(context.Background(), kubetest.Clients(nil), cfg, servers, hash, OnboardOptions{
		Pipeline: []string{"add"}, StateDir: t.TempDir(), EvidenceDir: filepath.Join(blocker, "evidence"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !report.Failed() || !strings.Contains(report.Results[0].Detail, "evidence") {
		t.Errorf("report = %+v", report)
	}
}

func TestWriteOnboardEvidenceWriteError(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "server-a", "add.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := writeOnboardEvidence(dir, "server-a", "add", OnboardStageResult{}); err == nil {
		t.Error("expected an evidence write error")
	}
}

func TestFirmwareNoConfig(t *testing.T) {
	cfg := &LabConfig{}
	server := OnboardServer{ServerConfig: ServerConfig{Name: "server-a"}}
	if result := defaultRunOnboardStage(context.Background(), kubetest.Clients(nil), cfg, server, "firmware", OnboardOptions{}); result.Result != StepSkip {
		t.Errorf("firmware without config = %+v", result)
	}
}

func TestSaveOnboardStateWriteError(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "run.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := saveOnboardState(dir, &onboardState{Version: 1, RunID: "run"}); err == nil {
		t.Error("expected a state write error")
	}
}

func TestLoadLatestOnboardStateSkipsBrokenLinks(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, "missing"), filepath.Join(dir, "broken.json")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := loadLatestOnboardState(dir, ""); err == nil {
		t.Error("expected no usable state")
	}
}

func TestOnboardReportFailed(t *testing.T) {
	var report *OnboardReport
	if report.Failed() {
		t.Error("nil report failed")
	}
	report = &OnboardReport{Results: []OnboardStageResult{{Result: StepPass}}}
	if report.Failed() {
		t.Error("passing report failed")
	}
	report.Results = append(report.Results, OnboardStageResult{Result: StepFail})
	if !report.Failed() {
		t.Error("failing report did not fail")
	}
}
