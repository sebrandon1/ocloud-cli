package ocloud

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/sebrandon1/go-toolbox/yamlx"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/fileutil"
	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

// RolloutSchema is the versioned rollout state shape.
const RolloutSchema = "ocloud.rollout/v1"

// RolloutState is the explicit state of a rollout, wave or target.
type RolloutState string

// Rollout target states.
const (
	RolloutPending  RolloutState = "pending"
	RolloutPlanning RolloutState = "planning"
	RolloutApplying RolloutState = "applying"
	RolloutPassed   RolloutState = "passed"
	RolloutFailed   RolloutState = "failed"
	RolloutAborted  RolloutState = "aborted"
	RolloutSkipped  RolloutState = "skipped"
)

// Rollout statuses.
const (
	RolloutStatusPending                = RolloutPending
	RolloutStatusRunning   RolloutState = "running"
	RolloutStatusCompleted RolloutState = "completed"
	RolloutStatusFailed                 = RolloutFailed
	RolloutStatusAborted                = RolloutAborted
)

// ErrRolloutLocked means another controller holds the rollout lock.
var ErrRolloutLocked = errors.New("rollout is locked by another controller")

// RolloutOptions is the reviewed operation and execution policy.
type RolloutOptions struct {
	Dir             string
	ID              string
	Operation       string
	TemplateVersion string
	ValuesFile      string
	Waves           string
	MaxFailures     int
	DryRun          bool
	Confirm         bool
	MaxParallel     int
	Timeout         time.Duration
}

// RolloutWave is one scheduling wave.
type RolloutWave struct {
	Index   int          `json:"index" yaml:"index"`
	Targets []string     `json:"targets" yaml:"targets"`
	Status  RolloutState `json:"status" yaml:"status"`
}

// RolloutTarget is the durable per-hub state.
type RolloutTarget struct {
	Hub        string       `json:"hub" yaml:"hub"`
	Wave       int          `json:"wave" yaml:"wave"`
	State      RolloutState `json:"state" yaml:"state"`
	Attempts   int          `json:"attempts" yaml:"attempts"`
	Plan       *Plan        `json:"plan,omitempty" yaml:"plan,omitempty"`
	PlanHash   string       `json:"planHash,omitempty" yaml:"planHash,omitempty"`
	Error      string       `json:"error,omitempty" yaml:"error,omitempty"`
	StartedAt  *time.Time   `json:"startedAt,omitempty" yaml:"startedAt,omitempty"`
	FinishedAt *time.Time   `json:"finishedAt,omitempty" yaml:"finishedAt,omitempty"`
}

// Rollout is the durable controller state.
type Rollout struct {
	Schema          string                    `json:"schema" yaml:"schema"`
	ID              string                    `json:"id" yaml:"id"`
	Operation       string                    `json:"operation" yaml:"operation"`
	TemplateVersion string                    `json:"templateVersion,omitempty" yaml:"templateVersion,omitempty"`
	ValuesFile      string                    `json:"valuesFile,omitempty" yaml:"valuesFile,omitempty"`
	Status          RolloutState              `json:"status" yaml:"status"`
	MaxFailures     int                       `json:"maxFailures" yaml:"maxFailures"`
	CreatedAt       time.Time                 `json:"createdAt" yaml:"createdAt"`
	UpdatedAt       time.Time                 `json:"updatedAt" yaml:"updatedAt"`
	Waves           []RolloutWave             `json:"waves" yaml:"waves"`
	Targets         map[string]*RolloutTarget `json:"targets" yaml:"targets"`
}

// RolloutResult is the command output.
type RolloutResult struct {
	Rollout *Rollout `json:"rollout" yaml:"rollout"`
	DryRun  bool     `json:"dryRun" yaml:"dryRun"`
}

// ExpandWaves parses counts and percentages into a deterministic wave
// assignment. Percentages round up and no wave schedules more targets than
// remain.
func ExpandWaves(expr string, targets []string) ([]RolloutWave, error) {
	if len(targets) == 0 {
		return nil, fmt.Errorf("no targets selected")
	}
	if strings.TrimSpace(expr) == "" {
		expr = "100%"
	}
	parts := strings.Split(expr, ",")
	var waves []RolloutWave
	offset := 0
	for _, raw := range parts {
		part := strings.TrimSpace(raw)
		if part == "" {
			return nil, fmt.Errorf("empty wave in %q", expr)
		}
		remaining := len(targets) - offset
		if remaining == 0 {
			break
		}
		count := 0
		if strings.HasSuffix(part, "%") {
			percent, err := parsePositive(strings.TrimSuffix(part, "%"))
			if err != nil || percent > 100 {
				return nil, fmt.Errorf("invalid wave percentage %q", part)
			}
			if percent == 100 {
				count = remaining
			} else {
				count = (len(targets)*percent + 99) / 100
			}
		} else {
			parsed, err := parsePositive(part)
			if err != nil {
				return nil, fmt.Errorf("invalid wave count %q", part)
			}
			count = parsed
		}
		if count > remaining {
			count = remaining
		}
		if count == 0 {
			continue
		}
		waves = append(waves, RolloutWave{
			Index:   len(waves) + 1,
			Targets: append([]string(nil), targets[offset:offset+count]...),
			Status:  RolloutPending,
		})
		offset += count
	}
	if offset != len(targets) {
		return nil, fmt.Errorf("waves %q leave %d of %d targets unscheduled", expr, len(targets)-offset, len(targets))
	}
	if len(waves) == 0 {
		return nil, fmt.Errorf("waves %q schedule no targets", expr)
	}
	return waves, nil
}

func parsePositive(text string) (int, error) {
	if text == "" {
		return 0, fmt.Errorf("empty number")
	}
	n := 0
	for _, r := range text {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("not a number")
		}
		n = n*10 + int(r-'0')
	}
	if n <= 0 {
		return 0, fmt.Errorf("not positive")
	}
	return n, nil
}

// SelectRolloutTargets returns the stable target order. A targets file, when
// supplied, is authoritative; otherwise hubs are sorted by name.
func SelectRolloutTargets(fleet *Fleet, selector, fleetLabel, targetsFile string) ([]string, error) {
	if fleetLabel != "" {
		if selector != "" {
			selector += ","
		}
		selector += "fleet=" + fleetLabel
	}
	hubs, err := fleet.Select(selector)
	if err != nil {
		return nil, err
	}
	selected := map[string]bool{}
	for _, hub := range hubs {
		selected[hub.Name] = true
	}
	if targetsFile == "" {
		names := make([]string, 0, len(hubs))
		for _, hub := range hubs {
			names = append(names, hub.Name)
		}
		sort.Strings(names)
		return names, nil
	}
	raw, err := os.ReadFile(targetsFile)
	if err != nil {
		return nil, fmt.Errorf("reading targets file: %w", err)
	}
	var names []string
	seen := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		name := strings.TrimSpace(line)
		if name == "" {
			continue
		}
		if seen[name] {
			return nil, fmt.Errorf("targets file lists %s twice", name)
		}
		seen[name] = true
		if !selected[name] {
			return nil, fmt.Errorf("target %s is not in the selected fleet", name)
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("targets file selects no hubs")
	}
	return names, nil
}

// PlanRolloutTarget builds the Day 2 plan for one hub.
func PlanRolloutTarget(ctx context.Context, dyn dynamic.Interface, hub string, opts RolloutOptions) (*RolloutTarget, error) {
	id, err := singleProvisionID(ctx, dyn)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", hub, err)
	}
	plan, err := rolloutPlanFor(ctx, dyn, id, opts)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", hub, err)
	}
	return &RolloutTarget{
		Hub:      hub,
		State:    RolloutPending,
		Plan:     plan,
		PlanHash: PlanHash(plan),
	}, nil
}

func rolloutPlanFor(ctx context.Context, dyn dynamic.Interface, id string, opts RolloutOptions) (*Plan, error) {
	switch opts.Operation {
	case "upgrade":
		return PlanUpgradeProvision(ctx, dyn, rolloutProfile(ctx, dyn), id, opts.TemplateVersion)
	case "update":
		params, err := loadRolloutParameters(opts.ValuesFile)
		if err != nil {
			return nil, err
		}
		return PlanUpdateProvision(ctx, dyn, id, params)
	default:
		return nil, fmt.Errorf("unknown rollout operation %q", opts.Operation)
	}
}

func singleProvisionID(ctx context.Context, dyn dynamic.Interface) (string, error) {
	list, err := dyn.Resource(kube.GVRProvisioningRequest).List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", fmt.Errorf("listing ProvisioningRequests: %w", err)
	}
	if len(list.Items) != 1 {
		return "", fmt.Errorf("expected exactly one ProvisioningRequest, found %d", len(list.Items))
	}
	return list.Items[0].GetName(), nil
}

func rolloutProfile(ctx context.Context, dyn dynamic.Interface) version.Profile {
	comp, _ := DetectOCM(ctx, dyn)
	if profile, ok := version.ProfileFor(comp.Version); ok {
		return profile
	}
	return version.Profiles[version.Default]
}

func loadRolloutParameters(path string) (map[string]any, error) {
	var v struct {
		TemplateParameters map[string]any `yaml:"templateParameters"`
	}
	if err := yamlx.LoadFile(path, &v); err != nil {
		return nil, err
	}
	if len(v.TemplateParameters) == 0 {
		return nil, fmt.Errorf("%s: templateParameters is required", path)
	}
	return v.TemplateParameters, nil
}

// PlanHash is a stable hash of a plan's reviewable content.
func PlanHash(plan *Plan) string {
	data, err := json.Marshal(plan)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ApplyRolloutTarget re-plans, verifies the stored hash, and applies the
// mutation. It is safe to call once per target.
func ApplyRolloutTarget(ctx context.Context, dyn dynamic.Interface, target *RolloutTarget, opts RolloutOptions) error {
	id, err := singleProvisionID(ctx, dyn)
	if err != nil {
		return err
	}
	plan, err := rolloutPlanFor(ctx, dyn, id, opts)
	if err != nil {
		return err
	}
	if PlanHash(plan) != target.PlanHash {
		return fmt.Errorf("live plan for %s no longer matches the reviewed plan", target.Hub)
	}
	target.Attempts++
	action, err := applyRolloutOperation(ctx, dyn, id, opts)
	if err != nil {
		return err
	}
	if action == "unchanged" {
		target.State = RolloutSkipped
		return nil
	}
	target.State = RolloutPassed
	return nil
}

func applyRolloutOperation(ctx context.Context, dyn dynamic.Interface, id string, opts RolloutOptions) (string, error) {
	switch opts.Operation {
	case "upgrade":
		_, _, action, err := UpgradeProvision(ctx, dyn, rolloutProfile(ctx, dyn), id, opts.TemplateVersion, false)
		return action, err
	case "update":
		params, err := loadRolloutParameters(opts.ValuesFile)
		if err != nil {
			return "", err
		}
		_, _, action, err := UpdateProvision(ctx, dyn, id, params, false)
		return action, err
	default:
		return "", fmt.Errorf("unknown rollout operation %q", opts.Operation)
	}
}

// RolloutDir is the default state directory.
func RolloutDir() string {
	if dir := os.Getenv("OCLOUD_ROLLOUT_DIR"); dir != "" {
		return dir
	}
	return filepath.Join(".ocloud", "rollouts")
}

func rolloutPath(dir, id string) string {
	return filepath.Join(dir, id, "rollout.json")
}

func validRolloutID(id string) bool {
	return id != "" && filepath.IsLocal(id) && filepath.Base(id) == id
}

// LoadRollout reads a rollout state file.
func LoadRollout(dir, id string) (*Rollout, error) {
	if !validRolloutID(id) {
		return nil, fmt.Errorf("invalid rollout id %q", id)
	}
	raw, err := os.ReadFile(rolloutPath(dir, id))
	if err != nil {
		return nil, err
	}
	rollout := &Rollout{}
	if err := json.Unmarshal(raw, rollout); err != nil {
		return nil, fmt.Errorf("parsing rollout %s: %w", id, err)
	}
	if rollout.Schema != RolloutSchema {
		return nil, fmt.Errorf("rollout %s has schema %q", id, rollout.Schema)
	}
	return rollout, nil
}

// SaveRollout writes state atomically at mode 0600.
func SaveRollout(dir string, rollout *Rollout) error {
	if rollout == nil {
		return fmt.Errorf("nil rollout")
	}
	if !validRolloutID(rollout.ID) {
		return fmt.Errorf("invalid rollout id %q", rollout.ID)
	}
	rollout.UpdatedAt = time.Now().UTC()
	idDir := filepath.Join(dir, rollout.ID)
	if err := os.MkdirAll(idDir, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", idDir, err)
	}
	data, err := json.MarshalIndent(rollout, "", "  ")
	if err != nil {
		return err
	}
	return fileutil.WritePrivate(rolloutPath(dir, rollout.ID), append(data, '\n'))
}

// LockRollout takes an exclusive, crash-released lock for one rollout.
func LockRollout(dir, id string) (func(), error) {
	if !validRolloutID(id) {
		return nil, fmt.Errorf("invalid rollout id %q", id)
	}
	idDir := filepath.Join(dir, id)
	if err := os.MkdirAll(idDir, 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(idDir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, ErrRolloutLocked
	}
	return func() {
		_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
		_ = file.Close()
		_ = os.Remove(filepath.Join(idDir, ".lock"))
	}, nil
}

// RedactRolloutError keeps credentials and tokens out of persisted state.
func RedactRolloutError(err error) string {
	if err == nil {
		return ""
	}
	message := err.Error()
	lower := strings.ToLower(message)
	for _, marker := range []string{"secret", "token", "password", "credential", "kubeconfig", "authorization"} {
		if strings.Contains(lower, marker) {
			return "<redacted>"
		}
	}
	return message
}

// RolloutTargetOrder returns targets sorted by wave then hub.
func RolloutTargetOrder(rollout *Rollout) []string {
	names := make([]string, 0, len(rollout.Targets))
	for name := range rollout.Targets {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := rollout.Targets[names[i]], rollout.Targets[names[j]]
		if a.Wave != b.Wave {
			return a.Wave < b.Wave
		}
		return a.Hub < b.Hub
	})
	return names
}
