package ocloud

import (
	"context"
	"fmt"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

// ScenarioLabel marks the ProvisioningRequests that `ocloud test run`
// creates, so `ocloud test cleanup` can find them later.
const ScenarioLabel = "test.ocloud-cli/scenario"

// StepResult is the outcome of one scenario step.
type StepResult string

// Step outcomes. Only FAIL makes the scenario fail.
const (
	StepPass StepResult = "PASS"
	StepFail StepResult = "FAIL"
	StepSkip StepResult = "SKIP"
)

// Scenario step names, in the order they run.
const (
	StepCreate   = "create"
	StepVerify   = "verify cluster"
	StepSmoke    = "o2 smoke"
	StepTeardown = "teardown"
)

// provisionStages are the phases of a request, each done once its condition
// is True. The names are the same on 4.22 and 5.x.
var provisionStages = []struct{ name, condition string }{
	{"validation", "ProvisioningRequestValidated"},
	{"hardware", "HardwareProvisioned"},
	{"install", "ClusterProvisioned"},
	{"post-provisioning", "ConfigurationApplied"},
}

// ScenarioStep is one line of the scenario report.
type ScenarioStep struct {
	Name    string     `json:"name" yaml:"name"`
	Result  StepResult `json:"result" yaml:"result"`
	Elapsed string     `json:"elapsed,omitempty" yaml:"elapsed,omitempty"`
	Detail  string     `json:"detail,omitempty" yaml:"detail,omitempty"`
}

// ScenarioReport is what `ocloud test run` prints and saves.
type ScenarioReport struct {
	Cluster   string         `json:"cluster" yaml:"cluster"`
	UUID      string         `json:"uuid,omitempty" yaml:"uuid,omitempty"`
	Template  string         `json:"template" yaml:"template"`
	StartedAt string         `json:"startedAt" yaml:"startedAt"`
	Elapsed   string         `json:"elapsed" yaml:"elapsed"`
	Steps     []ScenarioStep `json:"steps" yaml:"steps"`
}

// Failed reports whether any step failed.
func (r *ScenarioReport) Failed() bool {
	for _, s := range r.Steps {
		if s.Result == StepFail {
			return true
		}
	}
	return false
}

// ScenarioOptions configures RunScenario.
type ScenarioOptions struct {
	Profile version.Profile
	// Watch bounds the wait for the request to be fulfilled.
	Watch WatchOptions
	// DeleteInterval and DeleteTimeout bound the teardown.
	DeleteInterval time.Duration
	DeleteTimeout  time.Duration
	// Keep leaves the request and its cluster in place after a pass.
	Keep bool
}

// ScenarioHooks are the checks RunScenario runs against the finished cluster.
// A nil check is reported as skipped.
type ScenarioHooks struct {
	// Verify returns the `ocloud verify cluster` checks.
	Verify func(ctx context.Context, cluster string) []Check
	// Smoke runs `ocloud o2 smoke` and returns how many checks failed out of
	// how many; err means it could not run at all.
	Smoke func(ctx context.Context) (failed, total int, err error)
	// Progress receives one line whenever something changes.
	Progress func(string)
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// scenario carries one run's report and clock.
type scenario struct {
	report *ScenarioReport
	now    func() time.Time
	mark   time.Time // when the current step started
}

func (s *scenario) add(name string, result StepResult, detail string) {
	now := s.now()
	step := ScenarioStep{Name: name, Result: result, Detail: detail}
	if result != StepSkip {
		step.Elapsed = roundElapsed(now.Sub(s.mark))
	}
	s.report.Steps = append(s.report.Steps, step)
	s.mark = now
}

// scenarioSteps is every step before teardown, in the order RunScenario runs
// them.
func scenarioSteps() []string {
	names := []string{StepCreate}
	for _, st := range provisionStages {
		names = append(names, st.name)
	}
	return append(names, StepVerify, StepSmoke)
}

// skipAfter reports every step after failed as skipped, ending with teardown.
func (s *scenario) skipAfter(failed, teardownDetail string) {
	steps := scenarioSteps()
	for i, name := range steps {
		if name != failed {
			continue
		}
		for _, later := range steps[i+1:] {
			s.add(later, StepSkip, "an earlier step failed")
		}
		break
	}
	s.add(StepTeardown, StepSkip, teardownDetail)
}

func roundElapsed(d time.Duration) string { return d.Round(time.Second).String() }

// RunScenario provisions a cluster from v, follows every phase, checks the
// result, and on a pass deletes the request and waits for its hosts to be
// free. It stops at the first failed step and leaves the request in place
// for debugging. It always returns the report; the caller decides the exit
// status with Failed.
func RunScenario(ctx context.Context, dyn dynamic.Interface, v *ProvisionValues, opts ScenarioOptions, hooks ScenarioHooks) *ScenarioReport {
	now := hooks.Now
	if now == nil {
		now = time.Now
	}
	progress := hooks.Progress
	if progress == nil {
		progress = func(string) {}
	}
	start := now()
	report := &ScenarioReport{
		Cluster:   v.Name,
		Template:  v.TemplateName + "." + v.TemplateVersion,
		StartedAt: start.UTC().Format(time.RFC3339),
	}
	s := &scenario{report: report, now: now, mark: start}
	defer func() { report.Elapsed = roundElapsed(now().Sub(start)) }()

	id, err := createScenarioRequest(ctx, dyn, v)
	if err != nil {
		s.add(StepCreate, StepFail, err.Error())
		s.skipAfter(StepCreate, "nothing was created")
		return report
	}
	report.UUID = id
	s.add(StepCreate, StepPass, "ProvisioningRequest "+id)
	progress("created ProvisioningRequest " + id)

	kept := "kept for debugging; " + deleteHint(id)
	if failedAt := s.watchStages(ctx, dyn, id, opts, progress); failedAt >= 0 {
		s.skipAfter(provisionStages[failedAt].name, kept)
		return report
	}

	if !s.runVerify(ctx, hooks.Verify, v.Name) {
		s.skipAfter(StepVerify, kept)
		return report
	}
	if !s.runSmoke(ctx, hooks.Smoke) {
		s.skipAfter(StepSmoke, kept)
		return report
	}

	if opts.Keep {
		s.add(StepTeardown, StepSkip, "--keep: "+deleteHint(id))
		return report
	}
	results, err := DeleteProvision(ctx, dyn, id, opts.Profile, DeleteOptions{
		Wait: true, Interval: opts.DeleteInterval, Timeout: opts.DeleteTimeout,
	}, progress)
	if err != nil {
		s.add(StepTeardown, StepFail, err.Error())
		return report
	}
	s.add(StepTeardown, StepPass, teardownDetail(results))
	return report
}

// createScenarioRequest creates a labeled request for v, refusing a cluster
// that already has one: a test run starts from a clean hub.
func createScenarioRequest(ctx context.Context, dyn dynamic.Interface, v *ProvisionValues) (string, error) {
	prs, err := ListProvisions(ctx, dyn)
	if err != nil {
		return "", err
	}
	for _, p := range prs {
		if p.Cluster == v.Name {
			return "", fmt.Errorf("cluster %s already has ProvisioningRequest %s; start from a clean hub (see `ocloud test cleanup`)", v.Name, p.UUID)
		}
	}
	if err := PrepareProvision(ctx, dyn, v); err != nil {
		return "", err
	}
	id := v.UUID
	if id == "" {
		id = newUUID()
	}
	obj := ProvisionObject(id, v)
	obj.SetLabels(map[string]string{ScenarioLabel: "true"})
	if _, err := dyn.Resource(kube.GVRProvisioningRequest).Create(ctx, obj, metav1.CreateOptions{}); err != nil {
		return "", fmt.Errorf("creating ProvisioningRequest %s: %w", id, err)
	}
	return id, nil
}

// watchStages follows the request until it is fulfilled and reports one step
// per stage. It returns the index of the stage that failed, or -1.
func (s *scenario) watchStages(ctx context.Context, dyn dynamic.Interface, id string, opts ScenarioOptions, progress func(string)) int {
	done := make([]time.Time, len(provisionStages))
	var last *ProvisionStatus
	w := opts.Watch
	w.Observe = func(st *ProvisionStatus) {
		last = st
		markStages(done, st.Conditions, s.now())
	}
	if w.Warn == nil {
		w.Warn = progress
	}
	_, err := WatchProvision(ctx, dyn, id, opts.Profile, w, func(st *ProvisionStatus) { progress(st.Progress()) })
	if err == nil {
		// Fulfilled ends the last stage, even when its condition turned
		// True long before.
		done[len(done)-1] = s.now()
	}
	for i, st := range provisionStages {
		end := done[i]
		if end.IsZero() {
			if err != nil {
				s.add(st.name, StepFail, stageFailure(err, last, st.condition))
				return i
			}
			// Fulfilled, but this release never set the stage's condition.
			end = s.mark
		}
		// A stage cannot end before the one before it: ConfigurationApplied
		// turns True (reason Missing) at once when a template has no
		// policies, an hour before install ends.
		if end.Before(s.mark) {
			end = s.mark
		}
		step := ScenarioStep{Name: st.name, Result: StepPass, Elapsed: roundElapsed(end.Sub(s.mark)), Detail: stageDetail(last, st.condition)}
		s.report.Steps = append(s.report.Steps, step)
		s.mark = end
	}
	return -1
}

// markStages records when each stage's own condition was first seen True. It
// infers nothing from other stages, because they do not finish in order.
func markStages(done []time.Time, conds []Condition, now time.Time) {
	for i, st := range provisionStages {
		if !done[i].IsZero() {
			continue
		}
		for _, c := range conds {
			if c.Type == st.condition && c.Status == string(metav1.ConditionTrue) {
				done[i] = now
			}
		}
	}
}

// stageDetail is a passed stage's evidence: the condition's reason, and its
// message unless the reason is Completed.
func stageDetail(last *ProvisionStatus, condition string) string {
	c := conditionNamed(last, condition)
	switch {
	case c == nil:
		return ""
	case c.Reason == "Completed" || c.Message == "":
		return c.Reason
	default:
		return c.Reason + ": " + c.Message
	}
}

// stageFailure explains why a stage did not finish: the watch error, the
// request's details, and the stage condition's message.
func stageFailure(err error, last *ProvisionStatus, condition string) string {
	var parts []string
	if err != nil {
		parts = append(parts, err.Error())
	}
	if last != nil && last.Details != "" {
		parts = append(parts, last.Details)
	}
	if c := conditionNamed(last, condition); c != nil && c.Message != "" && (last == nil || c.Message != last.Details) {
		parts = append(parts, condition+": "+c.Message)
	}
	if len(parts) == 0 {
		return "the request did not reach " + condition
	}
	return strings.Join(parts, "; ")
}

func conditionNamed(st *ProvisionStatus, condType string) *Condition {
	if st == nil {
		return nil
	}
	for i := range st.Conditions {
		if st.Conditions[i].Type == condType {
			return &st.Conditions[i]
		}
	}
	return nil
}

func (s *scenario) runVerify(ctx context.Context, verify func(context.Context, string) []Check, cluster string) bool {
	if verify == nil {
		s.add(StepVerify, StepSkip, "not run")
		return true
	}
	checks := verify(ctx, cluster)
	var failed []string
	warnings := 0
	for _, c := range checks {
		switch c.Status {
		case CheckFail:
			failed = append(failed, c.Name+": "+c.Detail)
		case CheckWarn:
			warnings++
		}
	}
	if len(failed) > 0 {
		s.add(StepVerify, StepFail, strings.Join(failed, "; "))
		return false
	}
	s.add(StepVerify, StepPass, fmt.Sprintf("%d checks passed, %d warnings", len(checks)-warnings, warnings))
	return true
}

func (s *scenario) runSmoke(ctx context.Context, smoke func(context.Context) (int, int, error)) bool {
	if smoke == nil {
		s.add(StepSmoke, StepSkip, "--skip-o2")
		return true
	}
	failed, total, err := smoke(ctx)
	switch {
	case err != nil:
		s.add(StepSmoke, StepFail, err.Error())
		return false
	case failed > 0:
		s.add(StepSmoke, StepFail, fmt.Sprintf("%d of %d checks failed; run `ocloud o2 smoke` for the table", failed, total))
		return false
	}
	s.add(StepSmoke, StepPass, fmt.Sprintf("%d checks passed", total))
	return true
}

// deleteHint is how to remove a request the scenario left in place.
func deleteHint(id string) string {
	return "remove it with `ocloud provision delete " + id + " --confirm --wait`"
}

func teardownDetail(results []Result) string {
	hosts := 0
	for _, r := range results {
		if r.Kind == kindBareMetalHost {
			hosts++
		}
	}
	return fmt.Sprintf("request deleted, %d hosts available", hosts)
}
