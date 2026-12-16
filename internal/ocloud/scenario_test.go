package ocloud

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

// requestAt is the scenario's request in phase with the given conditions,
// as "Type", "Status" pairs.
func requestAt(phase Phase, condPairs ...string) *unstructured.Unstructured {
	pr := provisioningRequest(prUUID, phase)
	status, _ := pr.Object["status"].(map[string]any)
	status["conditions"] = conds(condPairs...)["conditions"]
	return pr
}

var allStagesTrue = []string{
	"ProvisioningRequestValidated", "True", "HardwareProvisioned", "True",
	"ClusterProvisioned", "True", "ConfigurationApplied", "True",
}

// scenarioHub is a hub with a validated template. Reads of the request walk
// through script, then repeat its last entry, until the request is deleted.
// It records the labels the request was created with and whether it was
// deleted.
type scenarioHub struct {
	dyn     *dynfake.FakeDynamicClient
	mu      sync.Mutex
	labels  map[string]string
	deleted bool
}

func newScenarioHub(t *testing.T, script []*unstructured.Unstructured) *scenarioHub {
	t.Helper()
	d, ok := kubetest.Clients(nil, provisionTemplate("True")).Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	h := &scenarioHub{dyn: d}
	d.PrependReactor("create", "provisioningrequests", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if c, ok := a.(k8stesting.CreateAction); ok {
			if u, ok := c.GetObject().(*unstructured.Unstructured); ok {
				h.mu.Lock()
				h.labels = u.GetLabels()
				h.mu.Unlock()
			}
		}
		return false, nil, nil
	})
	d.PrependReactor("delete", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		h.mu.Lock()
		h.deleted = true
		h.mu.Unlock()
		return false, nil, nil
	})
	reads := 0
	d.PrependReactor("get", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.deleted {
			return true, nil, apierrors.NewNotFound(kube.GVRProvisioningRequest.GroupResource(), prUUID)
		}
		i := min(reads, len(script)-1)
		reads++
		return true, script[i].DeepCopy(), nil
	})
	return h
}

func (h *scenarioHub) wasDeleted() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.deleted
}

// fastScenario polls without waiting and runs a clock that moves a minute per
// read.
func fastScenario() (ScenarioOptions, ScenarioHooks) {
	var (
		mu sync.Mutex
		t  = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	)
	opts := ScenarioOptions{
		Profile:        p422,
		Watch:          WatchOptions{Interval: time.Millisecond, Grace: 0, Timeout: 5 * time.Second},
		DeleteInterval: time.Millisecond,
		DeleteTimeout:  5 * time.Second,
	}
	hooks := ScenarioHooks{
		Verify: func(context.Context, string) []Check { return []Check{ok("api", ""), warn("console", "untrusted")} },
		Smoke:  func(context.Context) (int, int, error) { return 0, 12, nil },
		Now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			t = t.Add(time.Minute)
			return t
		},
	}
	return opts, hooks
}

func scenarioValues() *ProvisionValues {
	v := provisionValues()
	v.UUID = prUUID
	return v
}

// steps renders the report as "name:RESULT" pairs.
func steps(r *ScenarioReport) string {
	out := make([]string, 0, len(r.Steps))
	for _, s := range r.Steps {
		out = append(out, s.Name+":"+string(s.Result))
	}
	return strings.Join(out, ",")
}

func stepNamed(r *ScenarioReport, name string) ScenarioStep {
	for _, s := range r.Steps {
		if s.Name == name {
			return s
		}
	}
	return ScenarioStep{}
}

func TestRunScenarioPasses(t *testing.T) {
	h := newScenarioHub(t, []*unstructured.Unstructured{
		requestAt(PhaseProgressing, "ProvisioningRequestValidated", "True"),
		requestAt(PhaseProgressing, "ProvisioningRequestValidated", "True", "HardwareProvisioned", "True"),
		requestAt(PhaseFulfilled, allStagesTrue...),
	})
	opts, hooks := fastScenario()
	var lines []string
	hooks.Progress = func(l string) { lines = append(lines, l) }

	r := RunScenario(context.Background(), h.dyn, scenarioValues(), opts, hooks)

	want := "create:PASS,validation:PASS,hardware:PASS,install:PASS,post-provisioning:PASS,verify cluster:PASS,o2 smoke:PASS,teardown:PASS"
	if got := steps(r); got != want {
		t.Fatalf("steps = %s\nwant    %s", got, want)
	}
	if r.Failed() || r.UUID != prUUID || r.Cluster != "example" || r.Template != "example.v1" || r.Elapsed == "" {
		t.Errorf("report = %+v", r)
	}
	for _, s := range r.Steps {
		if s.Elapsed == "" {
			t.Errorf("%s has no elapsed time", s.Name)
		}
	}
	if d := stepNamed(r, StepVerify).Detail; d != "1 checks passed, 1 warnings" {
		t.Errorf("verify detail = %q", d)
	}
	if d := stepNamed(r, StepSmoke).Detail; d != "12 checks passed" {
		t.Errorf("smoke detail = %q", d)
	}
	if d := stepNamed(r, StepTeardown).Detail; !strings.HasPrefix(d, "request deleted") {
		t.Errorf("teardown detail = %q", d)
	}
	if h.labels[ScenarioLabel] != "true" {
		t.Errorf("request labels = %v", h.labels)
	}
	if !h.wasDeleted() {
		t.Error("the request was not deleted")
	}
	if len(lines) == 0 || lines[0] != "created ProvisioningRequest "+prUUID {
		t.Errorf("progress = %q", lines)
	}
}

func TestRunScenarioStopsAtFailedStage(t *testing.T) {
	failed := requestAt(PhaseFailed, "ProvisioningRequestValidated", "True", "HardwareProvisioned", "False")
	h := newScenarioHub(t, []*unstructured.Unstructured{
		requestAt(PhaseProgressing, "ProvisioningRequestValidated", "True"),
		failed,
	})
	opts, hooks := fastScenario()
	verified := false
	hooks.Verify = func(context.Context, string) []Check { verified = true; return nil }

	r := RunScenario(context.Background(), h.dyn, scenarioValues(), opts, hooks)

	want := "create:PASS,validation:PASS,hardware:FAIL,install:SKIP,post-provisioning:SKIP,verify cluster:SKIP,o2 smoke:SKIP,teardown:SKIP"
	if got := steps(r); got != want {
		t.Fatalf("steps = %s\nwant    %s", got, want)
	}
	if !r.Failed() {
		t.Error("report does not say it failed")
	}
	hw := stepNamed(r, "hardware")
	for _, part := range []string{"has been failed", "details failed", "HardwareProvisioned: HardwareProvisioned msg"} {
		if !strings.Contains(hw.Detail, part) {
			t.Errorf("hardware detail %q lacks %q", hw.Detail, part)
		}
	}
	if hw.Elapsed == "" || stepNamed(r, "install").Elapsed != "" {
		t.Errorf("elapsed: hardware %q, install %q", hw.Elapsed, stepNamed(r, "install").Elapsed)
	}
	if d := stepNamed(r, StepTeardown).Detail; !strings.Contains(d, "kept for debugging") || !strings.Contains(d, prUUID) {
		t.Errorf("teardown detail = %q", d)
	}
	if verified || h.wasDeleted() {
		t.Errorf("verified=%v deleted=%v after a failed stage", verified, h.wasDeleted())
	}
}

func TestRunScenarioRefusesExistingCluster(t *testing.T) {
	existing := provisioningRequest(otherUUID, PhaseFulfilled)
	d := kubetest.Clients(nil, provisionTemplate("True"), existing).Dyn
	opts, hooks := fastScenario()

	r := RunScenario(context.Background(), d, scenarioValues(), opts, hooks)

	want := "create:FAIL,validation:SKIP,hardware:SKIP,install:SKIP,post-provisioning:SKIP,verify cluster:SKIP,o2 smoke:SKIP,teardown:SKIP"
	if got := steps(r); got != want {
		t.Fatalf("steps = %s\nwant    %s", got, want)
	}
	if c := stepNamed(r, StepCreate).Detail; !strings.Contains(c, otherUUID) || !strings.Contains(c, "test cleanup") {
		t.Errorf("create detail = %q", c)
	}
	if d := stepNamed(r, StepTeardown).Detail; d != "nothing was created" {
		t.Errorf("teardown detail = %q", d)
	}
	if r.UUID != "" {
		t.Errorf("uuid = %q", r.UUID)
	}
}

func TestRunScenarioCreateErrors(t *testing.T) {
	opts, hooks := fastScenario()

	// The template is not validated.
	unvalidated := kubetest.Clients(nil, provisionTemplate("False")).Dyn
	r := RunScenario(context.Background(), unvalidated, scenarioValues(), opts, hooks)
	if c := stepNamed(r, StepCreate); c.Result != StepFail || !strings.Contains(c.Detail, "not validated") {
		t.Errorf("unvalidated template: %+v", c)
	}

	// Listing requests fails.
	broken := failingList(t, "provisioningrequests")
	r = RunScenario(context.Background(), broken, scenarioValues(), opts, hooks)
	if c := stepNamed(r, StepCreate); c.Result != StepFail || !strings.Contains(c.Detail, "boom") {
		t.Errorf("list error: %+v", c)
	}

	// The create call fails.
	d, ok := kubetest.Clients(nil, provisionTemplate("True")).Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("create", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(kube.GVRProvisioningRequest.GroupResource(), prUUID, errors.New("denied"))
	})
	r = RunScenario(context.Background(), d, scenarioValues(), opts, hooks)
	if c := stepNamed(r, StepCreate); c.Result != StepFail || !strings.Contains(c.Detail, "denied") {
		t.Errorf("create error: %+v", c)
	}
}

func TestRunScenarioGeneratesUUID(t *testing.T) {
	prev := newUUID
	newUUID = func() string { return prUUID }
	t.Cleanup(func() { newUUID = prev })
	h := newScenarioHub(t, []*unstructured.Unstructured{requestAt(PhaseFulfilled, allStagesTrue...)})
	opts, hooks := fastScenario()

	r := RunScenario(context.Background(), h.dyn, provisionValues(), opts, hooks)
	if r.UUID != prUUID || r.Failed() {
		t.Errorf("report = %+v", r)
	}
}

func TestRunScenarioFulfilledWithoutEveryCondition(t *testing.T) {
	// A release that does not set ConfigurationApplied still passes once the
	// request is fulfilled.
	h := newScenarioHub(t, []*unstructured.Unstructured{
		requestAt(PhaseFulfilled, "ProvisioningRequestValidated", "True", "HardwareProvisioned", "True", "ClusterProvisioned", "True"),
	})
	opts, hooks := fastScenario()

	r := RunScenario(context.Background(), h.dyn, scenarioValues(), opts, hooks)
	if s := stepNamed(r, "post-provisioning"); s.Result != StepPass || s.Detail != "" {
		t.Errorf("post-provisioning = %+v", s)
	}
	if s := stepNamed(r, "install"); s.Detail != "Completed" {
		t.Errorf("install detail = %q, want the condition reason", s.Detail)
	}
}

func TestRunScenarioWatchTimeout(t *testing.T) {
	h := newScenarioHub(t, []*unstructured.Unstructured{requestAt(PhasePending)})
	opts, hooks := fastScenario()
	opts.Watch.Timeout = 20 * time.Millisecond

	r := RunScenario(context.Background(), h.dyn, scenarioValues(), opts, hooks)
	v := stepNamed(r, "validation")
	if v.Result != StepFail || !strings.Contains(v.Detail, "stopped watching") {
		t.Errorf("validation = %+v", v)
	}
}

func TestRunScenarioChecksFail(t *testing.T) {
	fulfilled := []*unstructured.Unstructured{requestAt(PhaseFulfilled, allStagesTrue...)}

	t.Run("verify", func(t *testing.T) {
		h := newScenarioHub(t, fulfilled)
		opts, hooks := fastScenario()
		hooks.Verify = func(context.Context, string) []Check {
			return []Check{fail("templateId label", "missing"), fail("hosts", "detached"), ok("api", "")}
		}
		r := RunScenario(context.Background(), h.dyn, scenarioValues(), opts, hooks)
		if got := stepNamed(r, StepVerify); got.Result != StepFail || got.Detail != "templateId label: missing; hosts: detached" {
			t.Errorf("verify = %+v", got)
		}
		if stepNamed(r, StepSmoke).Result != StepSkip || stepNamed(r, StepTeardown).Result != StepSkip || h.wasDeleted() {
			t.Errorf("steps after a failed verify: %s, deleted=%v", steps(r), h.wasDeleted())
		}
	})

	t.Run("smoke cannot run", func(t *testing.T) {
		h := newScenarioHub(t, fulfilled)
		opts, hooks := fastScenario()
		hooks.Smoke = func(context.Context) (int, int, error) { return 0, 0, errors.New("no token") }
		r := RunScenario(context.Background(), h.dyn, scenarioValues(), opts, hooks)
		if got := stepNamed(r, StepSmoke); got.Result != StepFail || got.Detail != "no token" {
			t.Errorf("smoke = %+v", got)
		}
		if got := stepNamed(r, StepTeardown); got.Result != StepSkip || !strings.Contains(got.Detail, "kept for debugging") {
			t.Errorf("teardown = %+v", got)
		}
	})

	t.Run("smoke checks fail", func(t *testing.T) {
		h := newScenarioHub(t, fulfilled)
		opts, hooks := fastScenario()
		hooks.Smoke = func(context.Context) (int, int, error) { return 2, 12, nil }
		r := RunScenario(context.Background(), h.dyn, scenarioValues(), opts, hooks)
		if got := stepNamed(r, StepSmoke); got.Result != StepFail || !strings.HasPrefix(got.Detail, "2 of 12 checks failed") {
			t.Errorf("smoke = %+v", got)
		}
	})
}

func TestRunScenarioSkipsAndKeeps(t *testing.T) {
	h := newScenarioHub(t, []*unstructured.Unstructured{requestAt(PhaseFulfilled, allStagesTrue...)})
	opts, hooks := fastScenario()
	opts.Keep = true
	hooks.Verify, hooks.Smoke, hooks.Now, hooks.Progress = nil, nil, nil, nil

	r := RunScenario(context.Background(), h.dyn, scenarioValues(), opts, hooks)
	want := "create:PASS,validation:PASS,hardware:PASS,install:PASS,post-provisioning:PASS,verify cluster:SKIP,o2 smoke:SKIP,teardown:SKIP"
	if got := steps(r); got != want {
		t.Fatalf("steps = %s\nwant    %s", got, want)
	}
	if r.Failed() || h.wasDeleted() {
		t.Errorf("failed=%v deleted=%v", r.Failed(), h.wasDeleted())
	}
	if d := stepNamed(r, StepTeardown).Detail; !strings.HasPrefix(d, "--keep") {
		t.Errorf("teardown detail = %q", d)
	}
}

func TestRunScenarioTeardownFails(t *testing.T) {
	h := newScenarioHub(t, []*unstructured.Unstructured{requestAt(PhaseFulfilled, allStagesTrue...)})
	h.dyn.PrependReactor("delete", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(kube.GVRProvisioningRequest.GroupResource(), prUUID, errors.New("denied"))
	})
	opts, hooks := fastScenario()

	r := RunScenario(context.Background(), h.dyn, scenarioValues(), opts, hooks)
	if got := stepNamed(r, StepTeardown); got.Result != StepFail || !strings.Contains(got.Detail, "denied") {
		t.Errorf("teardown = %+v", got)
	}
	if !r.Failed() {
		t.Error("a failed teardown must fail the run")
	}
}

func TestMarkStages(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	done := make([]time.Time, len(provisionStages))

	// Only install is True: the stages before it are not inferred.
	markStages(done, []Condition{{Type: "ClusterProvisioned", Status: "True"}, {Type: "ConfigurationApplied", Status: "False"}}, at)
	if !done[0].IsZero() || !done[1].IsZero() || done[2] != at || !done[3].IsZero() {
		t.Errorf("done = %v", done)
	}

	// A later read does not move a stage that is already done.
	markStages(done, []Condition{{Type: "ClusterProvisioned", Status: "True"}, {Type: "ConfigurationApplied", Status: "True"}}, at.Add(time.Hour))
	if done[2] != at || done[3] != at.Add(time.Hour) {
		t.Errorf("done = %v", done)
	}
}

// Regression: on a hub whose template has no policies, ConfigurationApplied
// turns True (reason Missing) right after validation, an hour before install
// ends. Install used to be reported done at once, with its time charged to
// verify cluster.
func TestRunScenarioConfigurationAppliedEarly(t *testing.T) {
	early := func(phase Phase, installed string) *unstructured.Unstructured {
		pr := requestAt(phase, "ProvisioningRequestValidated", "True", "HardwareProvisioned", "True", "ClusterProvisioned", installed)
		status, _ := pr.Object["status"].(map[string]any)
		cs, _ := status["conditions"].([]any)
		status["conditions"] = append(cs, map[string]any{
			"type": "ConfigurationApplied", "status": "True", "reason": "Missing", "message": "No configuration present",
		})
		return pr
	}
	h := newScenarioHub(t, []*unstructured.Unstructured{
		early(PhaseProgressing, "False"), early(PhaseProgressing, "False"), early(PhaseProgressing, "False"),
		early(PhaseFulfilled, "True"),
	})
	opts, hooks := fastScenario()

	r := RunScenario(context.Background(), h.dyn, scenarioValues(), opts, hooks)
	if got := steps(r); got != "create:PASS,validation:PASS,hardware:PASS,install:PASS,post-provisioning:PASS,verify cluster:PASS,o2 smoke:PASS,teardown:PASS" {
		t.Fatalf("steps = %s", got)
	}
	install, verify := stepNamed(r, "install"), stepNamed(r, "verify cluster")
	if install.Elapsed == "0s" {
		t.Errorf("install elapsed = %s, want the time it took to turn True", install.Elapsed)
	}
	if verify.Elapsed != "1m0s" {
		t.Errorf("verify elapsed = %s, want only the check's own time", verify.Elapsed)
	}
	if s := stepNamed(r, "post-provisioning"); s.Detail != "Missing: No configuration present" {
		t.Errorf("post-provisioning detail = %q", s.Detail)
	}
}

func TestStageFailure(t *testing.T) {
	if got := stageFailure(nil, nil, "ClusterProvisioned"); got != "the request did not reach ClusterProvisioned" {
		t.Errorf("no evidence: %q", got)
	}
	// A condition message equal to the details is not repeated.
	st := &ProvisionStatus{Conditions: []Condition{{Type: "ClusterProvisioned", Message: "same"}}}
	st.Details = "same"
	if got := stageFailure(errors.New("timed out"), st, "ClusterProvisioned"); got != "timed out; same" {
		t.Errorf("duplicate message: %q", got)
	}
}

func TestScenarioReportFailed(t *testing.T) {
	r := &ScenarioReport{Steps: []ScenarioStep{{Result: StepPass}, {Result: StepSkip}}}
	if r.Failed() {
		t.Error("PASS and SKIP are not a failure")
	}
	r.Steps = append(r.Steps, ScenarioStep{Result: StepFail})
	if !r.Failed() {
		t.Error("FAIL is a failure")
	}
}

// The request the hub keeps after the scenario is labeled, so cleanup finds
// it.
func TestScenarioRequestIsFoundByCleanup(t *testing.T) {
	d := kubetest.Clients(nil, provisionTemplate("True")).Dyn
	id, err := createScenarioRequest(context.Background(), d, scenarioValues())
	if err != nil {
		t.Fatal(err)
	}
	pr, err := d.Resource(kube.GVRProvisioningRequest).Get(context.Background(), id, metav1.GetOptions{})
	if err != nil || pr.GetLabels()[ScenarioLabel] != "true" {
		t.Fatalf("pr = %v, %v", pr, err)
	}
	left, err := FindLeftovers(context.Background(), d, "")
	if err != nil || len(left) != 1 || left[0].Name != id {
		t.Errorf("leftovers = %+v, %v", left, err)
	}
}

func TestTeardownDetailCountsHosts(t *testing.T) {
	got := teardownDetail([]Result{
		{Kind: provisioningRequestKind, Name: prUUID, Action: ActionDeleted},
		bmhResult("pool/host-a", bmhAvailable),
		bmhResult("pool/host-b", bmhAvailable),
	})
	if got != "request deleted, 2 hosts available" {
		t.Errorf("detail = %q", got)
	}
}

func TestScenarioSteps(t *testing.T) {
	got := strings.Join(scenarioSteps(), ",")
	if got != "create,validation,hardware,install,post-provisioning,verify cluster,o2 smoke" {
		t.Errorf("steps = %s", got)
	}
}
