package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/spf13/pflag"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
	"github.com/sebrandon1/ocloud-cli/internal/trace"
)

// run executes the CLI with args and returns stdout and the error.
func run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	out, _, err := runStreams(t, args...)
	return out, err
}

// runStreams executes the CLI and returns stdout, stderr and the error.
func runStreams(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	t.Setenv("OCLOUD_CHECKPOINT_DIR", t.TempDir())
	root := NewRootCommand("test")
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs(args)
	err := root.ExecuteContext(context.Background())
	return out.String(), errOut.String(), err
}

func mustRun(t *testing.T, args ...string) string {
	t.Helper()
	out, err := run(t, args...)
	if err != nil {
		t.Fatalf("ocloud %s: %v", strings.Join(args, " "), err)
	}
	return out
}

func TestVersion(t *testing.T) {
	if got := mustRun(t, "version"); got != "ocloud version test\n" {
		t.Errorf("version output = %q", got)
	}

	var result versionResult
	if err := json.Unmarshal([]byte(mustRun(t, "version", "-o", "json")), &result); err != nil {
		t.Fatalf("decoding json: %v", err)
	}
	if result.Version != "test" {
		t.Errorf("json version = %q", result.Version)
	}

	if got := mustRun(t, "version", "-o", "yaml"); !strings.Contains(got, "version: test") {
		t.Errorf("yaml output = %q", got)
	}

	// Validation is case-insensitive and the value is lower-cased afterwards,
	// so the upper-case spelling renders the same JSON.
	if err := json.Unmarshal([]byte(mustRun(t, "version", "-o", "JSON")), &result); err != nil || result.Version != "test" {
		t.Errorf("json -o JSON output = %+v, %v", result, err)
	}

	// An explicit empty -o means the same as omitting it: validation skips the
	// empty string because it is the flag's default.
	if got := mustRun(t, "version", "-o", ""); got != "ocloud version test\n" {
		t.Errorf("empty -o output = %q", got)
	}
}

func TestVersionFlag(t *testing.T) {
	if got := mustRun(t, "--version"); got != "ocloud version test\n" {
		t.Errorf("--version output = %q", got)
	}
}

func TestVerboseFlag(t *testing.T) {
	t.Cleanup(trace.Disable)
	root := NewRootCommand("test")
	f := root.PersistentFlags().Lookup("verbose")
	if f == nil || f.Shorthand != "v" {
		t.Fatalf("verbose flag = %+v", f)
	}
	// -v is verbose now, so cobra gives --version no shorthand.
	root.InitDefaultVersionFlag()
	if vf := root.Flags().Lookup("version"); vf == nil || vf.Shorthand != "" {
		t.Errorf("version flag = %+v", vf)
	}

	// -v at the root is verbose, not --version.
	if got, err := run(t, "version", "-v"); err != nil || got != "ocloud version test\n" {
		t.Errorf("version -v = %q, %v", got, err)
	}
	if !trace.Enabled() {
		t.Error("-v did not turn tracing on")
	}
	if _, _, err := runStreams(t, "version"); err != nil || trace.Enabled() {
		t.Errorf("without -v: err=%v, tracing=%v", err, trace.Enabled())
	}
}

func TestVerboseKeepsStdoutClean(t *testing.T) {
	t.Cleanup(trace.Disable)
	out, stderr, err := runStreams(t, "version", "-o", "json", "-v")
	if err != nil {
		t.Fatal(err)
	}
	var result versionResult
	if err := json.Unmarshal([]byte(out), &result); err != nil || result.Version != "test" {
		t.Errorf("stdout with -v = %q, %v", out, err)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want nothing traced for `version`", stderr)
	}
}

func TestCompletion(t *testing.T) {
	if got := mustRun(t, "completion", "bash"); !strings.Contains(got, "ocloud") {
		t.Error("completion output does not mention ocloud")
	}
}

func TestBadOutputFormat(t *testing.T) {
	// "table" is the human-readable report, which is what no flag already
	// means; it used to be accepted as a value and printed the same output.
	for _, format := range []string{"xml", "table"} {
		_, err := run(t, "version", "-o", format)
		if err == nil {
			t.Fatalf("expected an error for -o %s", format)
		}
		if !strings.Contains(err.Error(), "choose one of yaml, json") {
			t.Errorf("-o %s err = %v", format, err)
		}
	}
}

// fakeHub returns a fake cluster with an O-Cloud Manager CSV and one pod.
func fakeHub(t *testing.T) *kube.Clients {
	t.Helper()
	return kubetest.Clients(
		[]runtime.Object{&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "o2ims-server", Namespace: "oran-o2ims", Labels: map[string]string{"app": "o2ims"}},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning},
		}},
		kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "oran-o2ims", "oran-o2ims.v4.22.3",
			map[string]any{
				"spec":   map[string]any{"version": "4.22.3"},
				"status": map[string]any{"phase": "Succeeded"},
			}),
		kubetest.Obj("ocloud.openshift.io/v1alpha1", "Inventory", "oran-o2ims", "default", map[string]any{
			"status": map[string]any{
				"conditions":  []any{map[string]any{"type": "Ready", "status": "True", "reason": "Ready"}},
				"ingressHost": "o2.example.com",
			},
		}),
	)
}

func useFakeHub(t *testing.T) {
	t.Helper()
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return fakeHub(t), nil }
	t.Cleanup(func() { newClients = prev })
}

func TestHubInfoTable(t *testing.T) {
	useFakeHub(t)
	out := mustRun(t, "hub", "info")
	for _, want := range []string{"COMPONENT", "O-Cloud Manager", "4.22.3", "INVENTORY", "o2.example.com", "POD", "o2ims-server"} {
		if !strings.Contains(out, want) {
			t.Errorf("table output missing %q:\n%s", want, out)
		}
	}
}

func TestHubInfoJSON(t *testing.T) {
	useFakeHub(t)
	out := mustRun(t, "hub", "info", "-o", "json")

	var info ocloud.HubInfo
	if err := json.Unmarshal([]byte(out), &info); err != nil {
		t.Fatalf("decoding json: %v", err)
	}
	if !info.OCloudManager.Found || info.OCloudManager.Profile != "4.22" {
		t.Errorf("OCloudManager = %+v", info.OCloudManager)
	}
	if info.ServerVersion != "v1.35.9" {
		t.Errorf("ServerVersion = %q", info.ServerVersion)
	}
	if info.Inventory == nil || info.Inventory.IngressHost != "o2.example.com" {
		t.Errorf("Inventory = %+v", info.Inventory)
	}
}

func TestHubInfoYAML(t *testing.T) {
	useFakeHub(t)
	out := mustRun(t, "hub", "info", "-o", "yaml")
	if !strings.Contains(out, "serverVersion: v1.35.9") {
		t.Errorf("yaml output =\n%s", out)
	}
}

func TestHubInfoClientError(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no kubeconfig") }
	t.Cleanup(func() { newClients = prev })

	if _, err := run(t, "hub", "info"); err == nil || !strings.Contains(err.Error(), "no kubeconfig") {
		t.Errorf("err = %v", err)
	}
}

func TestHubInfoEmptyPods(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) {
		return kubetest.ServeOCloudGroups(kubetest.Clients(nil)), nil
	}
	t.Cleanup(func() { newClients = prev })

	out := mustRun(t, "hub", "info")
	if !strings.Contains(out, "(none)") {
		t.Errorf("empty-pod table =\n%s", out)
	}
}

// hubPod is one pod of the fake O-Cloud Manager namespace.
func hubPod(name, node string, phase corev1.PodPhase, ready bool) *corev1.Pod {
	status := corev1.PodStatus{Phase: phase}
	if ready {
		status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "oran-o2ims", Labels: map[string]string{"app": "o2ims"}},
		Spec:       corev1.PodSpec{NodeName: node},
		Status:     status,
	}
}

func useHubPods(t *testing.T, pods ...runtime.Object) {
	t.Helper()
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) {
		return kubetest.ServeOCloudGroups(kubetest.Clients(pods)), nil
	}
	t.Cleanup(func() { newClients = prev })
}

func TestHubInfoHidesCompletedPods(t *testing.T) {
	useHubPods(t,
		hubPod("o2ims-server", "node-a", corev1.PodRunning, true),
		hubPod("cleanup-job", "node-a", corev1.PodSucceeded, false),
	)

	out := mustRun(t, "hub", "info")
	if strings.Contains(out, "cleanup-job") {
		t.Errorf("completed pod listed without --completed:\n%s", out)
	}
	if !strings.Contains(out, "1 completed job hidden") {
		t.Errorf("summary does not report the hidden job:\n%s", out)
	}
	if !strings.Contains(out, "Pods  1 ready") {
		t.Errorf("summary does not count ready pods:\n%s", out)
	}

	out = mustRun(t, "hub", "info", "--completed")
	if !strings.Contains(out, "cleanup-job") {
		t.Errorf("--completed did not list the completed pod:\n%s", out)
	}
	if strings.Contains(out, "hidden") {
		t.Errorf("--completed still reports hidden jobs:\n%s", out)
	}

	// Two hidden jobs read in the plural.
	useHubPods(t,
		hubPod("o2ims-server", "node-a", corev1.PodRunning, true),
		hubPod("cleanup-job-1", "node-a", corev1.PodSucceeded, false),
		hubPod("cleanup-job-2", "node-a", corev1.PodSucceeded, false),
	)
	if out := mustRun(t, "hub", "info"); !strings.Contains(out, "2 completed jobs hidden") {
		t.Errorf("plural summary =\n%s", out)
	}
}

// A pod that is not ready yet makes the summary say how many of the listed
// pods are ready.
func TestHubInfoPartiallyReady(t *testing.T) {
	useHubPods(t,
		hubPod("ready", "node-a", corev1.PodRunning, true),
		hubPod("pending", "node-a", corev1.PodPending, false),
	)
	if out := mustRun(t, "hub", "info"); !strings.Contains(out, "1 of 2 ready") {
		t.Errorf("partially-ready summary =\n%s", out)
	}
}

// A pod that is not ready says why it is not.
func TestHubInfoPodWhyColumn(t *testing.T) {
	crashing := hubPod("alarms-server-1", "node-a", corev1.PodRunning, false)
	crashing.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name:         "alarms-server",
		RestartCount: 4,
		State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
	}}
	useHubPods(t, crashing)
	out := mustRun(t, "hub", "info")
	if !strings.Contains(out, "WHY") || !strings.Contains(out, "CrashLoopBackOff") {
		t.Errorf("a down pod does not say why:\n%s", out)
	}

	// A healthy hub keeps the narrow table.
	useHubPods(t, hubPod("ready", "node-a", corev1.PodRunning, true))
	if out := mustRun(t, "hub", "info"); strings.Contains(out, "WHY") {
		t.Errorf("a healthy hub grows a WHY column:\n%s", out)
	}

	// A reason and a log line share the cell.
	var buf bytes.Buffer
	wcmd := &cobra.Command{}
	wcmd.SetOut(&buf)
	info := &ocloud.HubInfo{Pods: []ocloud.PodInfo{{Name: "a", Phase: "Running", Reason: "Error", Message: "boom"}}}
	if err := printHubInfo(wcmd, info, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "Error: boom") {
		t.Errorf("reason and message are not on one line:\n%s", buf.String())
	}
}

// A pod with no node assigned must not add a host name to the summary.
func TestHubInfoPodWithoutNode(t *testing.T) {
	useHubPods(t, hubPod("pending", "", corev1.PodPending, false))
	out := mustRun(t, "hub", "info")
	if strings.Contains(out, "all on") || strings.Contains(out, "on 0 nodes") {
		t.Errorf("summary names a node for an unscheduled pod:\n%s", out)
	}
}

// Every write between the header and the last table propagates its error.
func TestPrintHubInfoWriteErrors(t *testing.T) {
	info := &ocloud.HubInfo{
		Context:       "ctx",
		ServerVersion: "v1.35.9",
		Inventory:     &ocloud.InventoryInfo{Name: "default", Ready: true},
		Pods: []ocloud.PodInfo{
			{Name: "a", Phase: "Running", Ready: true, Node: "node-a"},
			{Name: "b", Phase: "Running", Ready: true, Node: "node-b"},
		},
	}
	// Fail at each successive write until the whole report goes through, so
	// every error path is taken. tabwriter flushes line by line, hence the
	// upper bound rather than a fixed count.
	failed := 0
	for after := 0; after < 1000; after++ {
		cmd := &cobra.Command{}
		cmd.SetOut(&failingWriter{after: after})
		if err := printHubInfo(cmd, info, false); err == nil {
			break
		}
		failed++
	}
	if failed < 8 {
		t.Errorf("only %d write positions returned an error", failed)
	}
}

func TestHubInfoPodNodeColumn(t *testing.T) {
	useHubPods(t,
		hubPod("a", "node-a", corev1.PodRunning, true),
		hubPod("b", "node-b", corev1.PodRunning, true),
	)
	out := mustRun(t, "hub", "info")
	if !strings.Contains(out, "NODE") || !strings.Contains(out, "on 2 nodes") {
		t.Errorf("multi-node hub hides the node column:\n%s", out)
	}

	useHubPods(t, hubPod("a", "node-a", corev1.PodRunning, true))
	out = mustRun(t, "hub", "info")
	if strings.Contains(out, "NODE") {
		t.Errorf("single-node hub still prints a node column:\n%s", out)
	}
	if !strings.Contains(out, "all on node-a") {
		t.Errorf("summary does not name the single node:\n%s", out)
	}
}

func TestHubInfoSectionHeadings(t *testing.T) {
	useFakeHub(t)
	out := mustRun(t, "hub", "info")
	for _, want := range []string{"Hub  ", "Kubernetes", "Components\n", "Inventory\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestBuildVersion(t *testing.T) {
	info := func(v string, ok bool) func() (*debug.BuildInfo, bool) {
		return func() (*debug.BuildInfo, bool) {
			return &debug.BuildInfo{Main: debug.Module{Version: v}}, ok
		}
	}
	for _, tc := range []struct {
		name, stamped string
		read          func() (*debug.BuildInfo, bool)
		want          string
	}{
		{"ldflags win", "v1.2.3", info("v9.9.9", true), "v1.2.3"},
		{"module version", "dev", info("v0.0.3", true), "v0.0.3"},
		{"devel", "dev", info("(devel)", true), "dev"},
		{"empty", "dev", info("", true), "dev"},
		{"no build info", "dev", info("v0.0.3", false), "dev"},
	} {
		if got := buildVersion(tc.stamped, tc.read); got != tc.want {
			t.Errorf("%s: buildVersion = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Cobra takes a backquoted word in a flag's help as the name of its value.
func TestFlagHelpHasNoBackquotes(t *testing.T) {
	var walk func(*cobra.Command)
	walk = func(c *cobra.Command) {
		for _, set := range []*pflag.FlagSet{c.Flags(), c.PersistentFlags()} {
			set.VisitAll(func(f *pflag.Flag) {
				if strings.Contains(f.Usage, "`") {
					t.Errorf("%s --%s: %s", c.CommandPath(), f.Name, f.Usage)
				}
			})
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(NewRootCommand("test"))
}
