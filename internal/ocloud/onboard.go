package ocloud

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sebrandon1/go-toolbox/yamlx"

	"github.com/sebrandon1/ocloud-cli/internal/fileutil"
	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/redfish"
)

// OnboardServer is one host in an onboarding file. ServerConfig supplies the
// same fields as `server add`; the extra fields drive the optional stages.
type OnboardServer struct {
	ServerConfig    `yaml:",inline" json:",inline"`
	HardwareProfile string `json:"hardwareProfile,omitempty" yaml:"hardwareProfile,omitempty"`
	BootImage       string `json:"bootImage,omitempty" yaml:"bootImage,omitempty"`
	FirmwareImage   string `json:"firmwareImage,omitempty" yaml:"firmwareImage,omitempty"`
}

type onboardFile struct {
	Pool    string          `json:"pool,omitempty" yaml:"pool,omitempty"`
	Servers []OnboardServer `json:"servers,omitempty" yaml:"servers,omitempty"`
	Hosts   []OnboardServer `json:"hosts,omitempty" yaml:"hosts,omitempty"`
}

// OnboardOptions configures a pipeline run.
type OnboardOptions struct {
	Pipeline    []string
	EvidenceDir string
	Resume      bool
	DryRun      bool
	AllowReboot bool
	Confirm     bool
	MaxParallel int
	StateDir    string
	RunID       string
	Timeout     time.Duration
	BootTarget  string
}

// OnboardStageResult is one server's outcome for one stage.
type OnboardStageResult struct {
	Server   string        `json:"server" yaml:"server"`
	Stage    string        `json:"stage" yaml:"stage"`
	Result   StepResult    `json:"result" yaml:"result"`
	Detail   string        `json:"detail,omitempty" yaml:"detail,omitempty"`
	Duration time.Duration `json:"duration,omitempty" yaml:"duration,omitempty"`
	Evidence string        `json:"evidence,omitempty" yaml:"evidence,omitempty"`
}

// OnboardReport is the complete pipeline result.
type OnboardReport struct {
	RunID   string               `json:"runId" yaml:"runId"`
	Results []OnboardStageResult `json:"results" yaml:"results"`
}

// Failed reports whether any stage failed.
func (r *OnboardReport) Failed() bool {
	if r == nil {
		return false
	}
	for _, result := range r.Results {
		if result.Result == StepFail {
			return true
		}
	}
	return false
}

type onboardState struct {
	Version  int                          `json:"version"`
	RunID    string                       `json:"runId"`
	FileHash string                       `json:"fileHash"`
	Pipeline []string                     `json:"pipeline"`
	Servers  map[string]map[string]string `json:"servers"`
	Updated  time.Time                    `json:"updated"`
}

var onboardStages = map[string]bool{
	"add": true, "inspect": true, "firmware": true, "boot": true, "onboard": true,
}

// LoadOnboardServers reads a host file. It accepts the `servers:` list used by
// lab.yaml, a `hosts:` alias, and an optional top-level `pool`.
func LoadOnboardServers(path, poolOverride string) (*LabConfig, []OnboardServer, string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, "", fmt.Errorf("reading %s: %w", path, err)
	}
	var file onboardFile
	if err := yamlx.Unmarshal(data, &file); err != nil {
		return nil, nil, "", fmt.Errorf("parsing %s: %w", path, err)
	}
	servers := append([]OnboardServer{}, file.Servers...)
	servers = append(servers, file.Hosts...)
	if len(servers) == 0 {
		return nil, nil, "", fmt.Errorf("%s: servers is required", path)
	}
	pool := poolOverride
	if pool == "" {
		pool = file.Pool
	}
	if pool == "" {
		return nil, nil, "", fmt.Errorf("%s: pool is required (set it in the file or pass --pool)", path)
	}
	cfg := &LabConfig{
		Pool:    PoolConfig{Name: pool},
		Servers: make([]ServerConfig, len(servers)),
	}
	for i := range servers {
		if err := servers[i].Validate(); err != nil {
			return nil, nil, "", fmt.Errorf("%s: %w", path, err)
		}
		cfg.Servers[i] = servers[i].ServerConfig
	}
	cfg.dir = filepath.Dir(path)
	sum := sha256.Sum256(data)
	return cfg, servers, fmt.Sprintf("%x", sum), nil
}

// RunOnboarding executes the configured stages for every server with bounded
// parallelism. State is saved after each stage unless this is a dry run.
func RunOnboarding(ctx context.Context, clients *kube.Clients, cfg *LabConfig, servers []OnboardServer, fileHash string, opts OnboardOptions) (*OnboardReport, error) {
	if len(opts.Pipeline) == 0 {
		opts.Pipeline = []string{"add", "inspect", "onboard"}
	}
	for _, stage := range opts.Pipeline {
		if !onboardStages[stage] {
			return nil, fmt.Errorf("unknown pipeline stage %q (valid: add, inspect, firmware, boot, onboard)", stage)
		}
	}
	if opts.MaxParallel <= 0 {
		opts.MaxParallel = 4
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 30 * time.Minute
	}
	if opts.StateDir == "" {
		opts.StateDir = filepath.Join(".ocloud", "onboarding")
	}

	state, err := loadOrInitState(opts, fileHash)
	if err != nil {
		return nil, err
	}
	report := &OnboardReport{RunID: state.RunID}
	stageOrder := map[string]int{}
	for i, stage := range opts.Pipeline {
		stageOrder[stage] = i
	}

	sem := make(chan struct{}, opts.MaxParallel)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []error
	for i := range servers {
		server := servers[i]
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				mu.Lock()
				report.Results = append(report.Results, OnboardStageResult{
					Server: server.Name, Stage: opts.Pipeline[0], Result: StepSkip, Detail: ctx.Err().Error(),
				})
				mu.Unlock()
				return
			}

			results, runErr := runServerPipeline(ctx, clients, cfg, server, opts, state, &mu)
			mu.Lock()
			report.Results = append(report.Results, results...)
			if runErr != nil {
				errs = append(errs, runErr)
			}
			mu.Unlock()
		}()
	}
	wg.Wait()

	sort.Slice(report.Results, func(i, j int) bool {
		a, b := report.Results[i], report.Results[j]
		if a.Server != b.Server {
			return a.Server < b.Server
		}
		return stageOrder[a.Stage] < stageOrder[b.Stage]
	})
	return report, errors.Join(errs...)
}

func runServerPipeline(ctx context.Context, clients *kube.Clients, cfg *LabConfig, server OnboardServer, opts OnboardOptions, state *onboardState, mu *sync.Mutex) ([]OnboardStageResult, error) {
	var results []OnboardStageResult
	for i, stage := range opts.Pipeline {
		if opts.Resume {
			if status, done := state.Servers[server.Name][stage]; done && (status == string(StepPass) || status == string(StepSkip)) {
				results = append(results, OnboardStageResult{
					Server: server.Name, Stage: stage, Result: StepSkip, Detail: "already " + status,
				})
				continue
			}
		}
		result := runOnboardStage(ctx, clients, cfg, server, stage, opts)
		if opts.EvidenceDir != "" {
			path, err := writeOnboardEvidence(opts.EvidenceDir, server.Name, stage, result)
			if err != nil {
				result.Result = StepFail
				result.Detail += "; evidence: " + err.Error()
			} else {
				result.Evidence = path
			}
		}
		results = append(results, result)
		if !opts.DryRun {
			mu.Lock()
			if state.Servers[server.Name] == nil {
				state.Servers[server.Name] = map[string]string{}
			}
			state.Servers[server.Name][stage] = string(result.Result)
			state.Updated = time.Now()
			err := saveOnboardState(opts.StateDir, state)
			mu.Unlock()
			if err != nil {
				return results, err
			}
		}
		if result.Result == StepFail {
			for _, remaining := range opts.Pipeline[i+1:] {
				results = append(results, OnboardStageResult{
					Server: server.Name, Stage: remaining, Result: StepSkip,
					Detail: "skipped after " + stage + " failed",
				})
			}
			break
		}
	}
	return results, nil
}

var runOnboardStage = defaultRunOnboardStage

func defaultRunOnboardStage(ctx context.Context, clients *kube.Clients, cfg *LabConfig, server OnboardServer, stage string, opts OnboardOptions) OnboardStageResult {
	start := time.Now()
	result := OnboardStageResult{Server: server.Name, Stage: stage}
	finish := func(outcome StepResult, detail string) OnboardStageResult {
		result.Result = outcome
		result.Detail = detail
		result.Duration = time.Since(start)
		return result
	}

	switch stage {
	case "add":
		results, err := AddServers(ctx, clients, cfg, []string{server.Name}, opts.DryRun)
		if err != nil {
			return finish(StepFail, err.Error())
		}
		if len(results) == 0 {
			return finish(StepSkip, "no changes")
		}
		var actions []string
		unchanged := true
		for _, res := range results {
			actions = append(actions, string(res.Action))
			if res.Action != ActionUnchanged {
				unchanged = false
			}
		}
		detail := strings.Join(actions, ", ")
		if opts.DryRun {
			return finish(StepSkip, detail)
		}
		if unchanged {
			return finish(StepSkip, detail)
		}
		return finish(StepPass, detail)

	case "inspect":
		if opts.DryRun {
			return finish(StepSkip, "would wait for the host to become available")
		}
		if _, err := WaitForAvailable(ctx, clients.Dyn, cfg.Pool.Name, server.Name, opts.Timeout, nil); err != nil {
			return finish(StepFail, err.Error())
		}
		return finish(StepPass, "available")

	case "firmware":
		return runFirmwareStage(ctx, clients, cfg, server, opts, finish)

	case "boot":
		return runBootStage(ctx, cfg, server, opts, finish)

	case "onboard":
		if opts.DryRun {
			return finish(StepSkip, "would verify the BareMetalHost in the pool")
		}
		_, current, err := GetServer(ctx, clients.Dyn, cfg.Pool.Name, server.Name)
		if err != nil {
			return finish(StepFail, err.Error())
		}
		if current.Error != "" {
			return finish(StepFail, current.Error)
		}
		if current.State != "available" && current.State != "provisioned" {
			return finish(StepFail, "BareMetalHost state is "+current.State)
		}
		return finish(StepPass, "registered in pool "+cfg.Pool.Name)

	default:
		return finish(StepFail, "unknown stage "+stage)
	}
}

func runFirmwareStage(ctx context.Context, clients *kube.Clients, cfg *LabConfig, server OnboardServer, opts OnboardOptions, finish func(StepResult, string) OnboardStageResult) OnboardStageResult {
	if server.HardwareProfile == "" && server.FirmwareImage == "" {
		return finish(StepSkip, "no hardware profile or firmware image configured")
	}
	if opts.DryRun {
		return finish(StepSkip, "would validate the hardware profile and firmware image")
	}
	if server.HardwareProfile != "" {
		if _, err := GetHardwareProfile(ctx, clients.Dyn, server.HardwareProfile); err != nil {
			return finish(StepFail, err.Error())
		}
	}
	if server.FirmwareImage == "" {
		return finish(StepPass, "hardware profile "+server.HardwareProfile+" validated")
	}
	if !opts.AllowReboot || !opts.Confirm {
		return finish(StepFail, "booting a firmware image requires --allow-reboot and --confirm")
	}
	client, err := onboardRedfishClient(cfg, server)
	if err != nil {
		return finish(StepFail, err.Error())
	}
	if err := client.InsertVirtualMedia(ctx, server.FirmwareImage); err != nil {
		return finish(StepFail, err.Error())
	}
	if err := client.SetBootOverride(ctx, "Cd", "Once"); err != nil {
		return finish(StepFail, err.Error())
	}
	if err := client.SetPower(ctx, "ForceRestart"); err != nil {
		return finish(StepFail, err.Error())
	}
	return finish(StepPass, "firmware image booted")
}

func runBootStage(ctx context.Context, cfg *LabConfig, server OnboardServer, opts OnboardOptions, finish func(StepResult, string) OnboardStageResult) OnboardStageResult {
	if server.BootImage == "" && opts.BootTarget == "" {
		return finish(StepSkip, "no boot image or target configured")
	}
	if opts.DryRun {
		return finish(StepSkip, "would set the boot source")
	}
	client, err := onboardRedfishClient(cfg, server)
	if err != nil {
		return finish(StepFail, err.Error())
	}
	target := opts.BootTarget
	if server.BootImage != "" {
		if err := client.InsertVirtualMedia(ctx, server.BootImage); err != nil {
			return finish(StepFail, err.Error())
		}
		target = "Cd"
	}
	if target == "" {
		return finish(StepSkip, "no boot target configured")
	}
	if err := client.SetBootOverride(ctx, target, "Once"); err != nil {
		return finish(StepFail, err.Error())
	}
	return finish(StepPass, "boot source "+target+" set for the next boot")
}

func onboardRedfishClient(cfg *LabConfig, server OnboardServer) (*redfish.Client, error) {
	creds, err := loadCredentials(cfg.resolvePath(server.BMC.CredentialsFile))
	if err != nil {
		return nil, err
	}
	return redfish.New(server.BMC.Address, creds.Username, creds.Password, server.BMC.InsecureTLS)
}

func loadOrInitState(opts OnboardOptions, fileHash string) (*onboardState, error) {
	if opts.Resume {
		_, state, err := loadLatestOnboardState(opts.StateDir, opts.RunID)
		if err != nil {
			return nil, err
		}
		if state.FileHash != fileHash {
			return nil, fmt.Errorf("host file changed since run %s; start a new run", state.RunID)
		}
		if strings.Join(state.Pipeline, ",") != strings.Join(opts.Pipeline, ",") {
			return nil, fmt.Errorf("pipeline changed since run %s; start a new run", state.RunID)
		}
		return state, nil
	}

	runID := opts.RunID
	if runID == "" {
		runID = time.Now().Format("20060102-150405")
	}
	statePath := filepath.Join(opts.StateDir, runID+".json")
	if _, err := os.Stat(statePath); err == nil {
		return nil, fmt.Errorf("run %s already exists; use --resume or another --run-id", runID)
	}
	return &onboardState{
		Version:  1,
		RunID:    runID,
		FileHash: fileHash,
		Pipeline: append([]string{}, opts.Pipeline...),
		Servers:  map[string]map[string]string{},
		Updated:  time.Now(),
	}, nil
}

func loadLatestOnboardState(dir, runID string) (string, *onboardState, error) {
	if runID != "" {
		path := filepath.Join(dir, runID+".json")
		state, err := readOnboardState(path)
		return path, state, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", nil, fmt.Errorf("reading state directory: %w", err)
	}
	var newest string
	var newestTime time.Time
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if info.ModTime().After(newestTime) {
			newestTime = info.ModTime()
			newest = filepath.Join(dir, entry.Name())
		}
	}
	if newest == "" {
		return "", nil, fmt.Errorf("no onboarding state found in %s", dir)
	}
	state, err := readOnboardState(newest)
	return newest, state, err
}

func readOnboardState(path string) (*onboardState, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading onboarding state: %w", err)
	}
	var state onboardState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("parsing onboarding state: %w", err)
	}
	if state.Version != 1 {
		return nil, fmt.Errorf("unsupported onboarding state version %d", state.Version)
	}
	if state.Servers == nil {
		state.Servers = map[string]map[string]string{}
	}
	return &state, nil
}

func saveOnboardState(dir string, state *onboardState) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", dir, err)
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return fileutil.WritePrivate(filepath.Join(dir, state.RunID+".json"), data)
}

func writeOnboardEvidence(dir, server, stage string, result OnboardStageResult) (string, error) {
	serverDir := filepath.Join(dir, server)
	if err := os.MkdirAll(serverDir, 0o700); err != nil {
		return "", err
	}
	payload := struct {
		Timestamp time.Time          `json:"timestamp"`
		Result    OnboardStageResult `json:"result"`
	}{Timestamp: time.Now(), Result: result}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return "", err
	}
	path := filepath.Join(serverDir, stage+".json")
	return path, fileutil.WritePrivate(path, data)
}
