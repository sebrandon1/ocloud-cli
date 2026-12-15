package ocloud

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func labelledPod(ns, name, app string, containers ...string) *corev1.Pod {
	pod := logPod(ns, name, containers...)
	if app != "" {
		pod.Labels = map[string]string{"app": app}
	}
	return pod
}

func TestPodMatchesComponent(t *testing.T) {
	controller := labelledPod("oran-o2ims", "oran-o2ims-controller-manager-7d9-abc", "oran-o2ims-controller-manager", "manager")
	hardware := labelledPod("oran-o2ims", "hardwaremanager-server-7d9-abc", "", "server")
	product := labelledPod("oran-o2ims", "o-cloud-manager-controller-manager-x", "", "manager")
	postgres := labelledPod("oran-o2ims", "oran-o2ims-postgres-0", "postgres", "postgres")

	for _, c := range []struct {
		name  string
		pod   *corev1.Pod
		match string
		want  bool
	}{
		{"alias", controller, "controller", true},
		{"alias case", controller, "CONTROLLER", true},
		{"alias hardware", hardware, "hardware", true},
		{"alias hardwaremanager", hardware, "hardwaremanager", true},
		{"product name still matches", product, "controller", true},
		{"app label", postgres, "postgres", true},
		{"substring of the name", controller, "7d9", true},
		{"no match", postgres, "alarms", false},
	} {
		if got := podMatchesComponent(c.pod, c.match); got != c.want {
			t.Errorf("%s: podMatchesComponent(%s, %q) = %v", c.name, c.pod.Name, c.match, got)
		}
	}
}

func TestLogComponentName(t *testing.T) {
	if got := logComponentName(labelledPod("ns", "x-7d9-abc", "alarms-server", "server")); got != "alarms-server" {
		t.Errorf("app label = %q", got)
	}
	if got := logComponentName(labelledPod("ns", "oran-o2ims-controller-manager-7d9-abc", "", "manager")); got != "oran-o2ims-controller-manager" {
		t.Errorf("alias = %q", got)
	}
	if got := logComponentName(labelledPod("ns", "odd-pod-name", "", "c")); got != "odd" {
		t.Errorf("fallback = %q", got)
	}
}

func TestLogComponents(t *testing.T) {
	ready := labelledPod("oran-o2ims", "oran-o2ims-controller-manager-1", "controller", "manager")
	ready.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	k := kfake.NewClientset(
		ready,
		labelledPod("oran-o2ims", "hardwaremanager-server-1", "hardwaremanager", "server"),
		labelledPod("oran-o2ims", "done-1", "job", "c"),
	)
	// A Succeeded pod is left out.
	done, err := k.CoreV1().Pods("oran-o2ims").Get(context.Background(), "done-1", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	done.Status.Phase = corev1.PodSucceeded
	if _, err := k.CoreV1().Pods("oran-o2ims").UpdateStatus(context.Background(), done, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	components, err := LogComponents(context.Background(), k, "oran-o2ims")
	if err != nil {
		t.Fatal(err)
	}
	if len(components) != 2 {
		t.Fatalf("components = %+v", components)
	}
	if components[0].Component != "controller" || components[0].Ready != 1 || components[1].Component != "hardwaremanager" {
		t.Errorf("components = %+v", components)
	}
}

func TestSelectLogTargets(t *testing.T) {
	k := kfake.NewClientset(
		labelledPod("oran-o2ims", "oran-o2ims-controller-manager-1", "controller", "manager", "kube-rbac-proxy"),
		labelledPod("oran-o2ims", "hardwaremanager-server-1", "hardwaremanager", "server"),
	)
	targets, err := SelectLogTargets(context.Background(), k, "oran-o2ims", "controller")
	if err != nil {
		t.Fatalf("targets = %v, %v", targets, err)
	}
	if len(targets) != 2 || targets[0].Container != "kube-rbac-proxy" || targets[1].Container != "manager" {
		t.Errorf("targets = %+v", targets)
	}

	all, err := SelectLogTargets(context.Background(), k, "oran-o2ims", "")
	if err != nil || len(all) != 3 {
		t.Errorf("all targets = %+v, %v", all, err)
	}

	if _, err := SelectLogTargets(context.Background(), k, "oran-o2ims", "alarms"); err == nil ||
		!strings.Contains(err.Error(), "components on this hub") {
		t.Errorf("unknown component = %v", err)
	}
	// A namespace with no pods has no targets and no error.
	if empty, err := SelectLogTargets(context.Background(), k, "missing", ""); err != nil || len(empty) != 0 {
		t.Errorf("missing namespace = %+v, %v", empty, err)
	}
}

func TestReadLogs(t *testing.T) {
	k := kfake.NewClientset(
		labelledPod("oran-o2ims", "oran-o2ims-controller-manager-1", "controller", "manager"),
	)
	targets, err := SelectLogTargets(context.Background(), k, "oran-o2ims", "controller")
	if err != nil {
		t.Fatal(err)
	}
	lines, notes, err := ReadLogs(context.Background(), k, targets, LogReadOptions{Since: time.Hour, Tail: 10})
	if err != nil || len(notes) != 0 {
		t.Fatalf("lines = %v, notes = %v, %v", lines, notes, err)
	}
	// The fake client's log is the single line "fake logs".
	if len(lines) != 1 || lines[0].Line != "fake logs" || lines[0].Container != "manager" {
		t.Errorf("lines = %+v", lines)
	}

	filtered, _, err := ReadLogs(context.Background(), k, targets, LogReadOptions{Grep: "nomatch"})
	if err != nil || len(filtered) != 0 {
		t.Errorf("grep = %+v, %v", filtered, err)
	}
}

func TestFollowLogs(t *testing.T) {
	k := kfake.NewClientset(
		labelledPod("oran-o2ims", "alarms-server-1", "alarms", "server"),
	)
	targets, err := SelectLogTargets(context.Background(), k, "oran-o2ims", "alarms")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := FollowLogs(context.Background(), k, targets, LogReadOptions{Tail: 1}, &out); err != nil {
		t.Fatalf("FollowLogs: %v", err)
	}
	if want := "alarms-server-1/server: fake logs\n"; out.String() != want {
		t.Errorf("out = %q, want %q", out.String(), want)
	}
}

func TestFilterLinesKeepsEverythingWithoutTerms(t *testing.T) {
	var out bytes.Buffer
	if err := filterLines(strings.NewReader("one\ntwo\n"), "p/c", nil, &out); err != nil {
		t.Fatalf("filterLines: %v", err)
	}
	if out.String() != "p/c: one\np/c: two\n" {
		t.Errorf("out = %q", out.String())
	}
}

func TestSelectLogTargetsListFailure(t *testing.T) {
	k := kfake.NewClientset(labelledPod("ns", "p-1", "app", "c"))
	k.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom")
	})
	if _, err := SelectLogTargets(context.Background(), k, "ns", ""); err == nil ||
		!strings.Contains(err.Error(), "listing pods") {
		t.Errorf("list failure = %v", err)
	}
	if _, err := LogComponents(context.Background(), k, "ns"); err == nil ||
		!strings.Contains(err.Error(), "listing pods") {
		t.Errorf("components list failure = %v", err)
	}
}

func TestReadLogsNotesWhenTheLogCannotBeRead(t *testing.T) {
	k := kfake.NewClientset(labelledPod("ns", "p-1", "app", "c"))
	k.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() == "log" {
			return true, nil, errors.New("logs unavailable")
		}
		return false, nil, nil
	})
	lines, notes, err := ReadLogs(context.Background(), k, []PodLogTarget{{Namespace: "ns", Pod: "p-1", Container: "c"}}, LogReadOptions{})
	if err != nil || len(lines) != 0 || len(notes) != 1 || !strings.Contains(notes[0], "logs unavailable") {
		t.Errorf("lines = %v, notes = %v, %v", lines, notes, err)
	}
}

func TestFollowLogsReportsAStreamFailure(t *testing.T) {
	k := kfake.NewClientset(labelledPod("ns", "p-1", "app", "c"))
	k.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() == "log" {
			return true, nil, errors.New("logs unavailable")
		}
		return false, nil, nil
	})
	var out bytes.Buffer
	if err := FollowLogs(context.Background(), k, []PodLogTarget{{Namespace: "ns", Pod: "p-1", Container: "c"}},
		LogReadOptions{}, &out); err != nil {
		t.Fatalf("FollowLogs: %v", err)
	}
	if !strings.Contains(out.String(), "logs unavailable") {
		t.Errorf("out = %q", out.String())
	}
}

func TestSelectLogTargetsSkipsCompletedPods(t *testing.T) {
	done := labelledPod("ns", "done-1", "app", "c")
	done.Status.Phase = corev1.PodSucceeded
	k := kfake.NewClientset(done, labelledPod("ns", "run-1", "app", "c"))
	targets, err := SelectLogTargets(context.Background(), k, "ns", "")
	if err != nil || len(targets) != 1 || targets[0].Pod != "run-1" {
		t.Errorf("targets = %+v, %v", targets, err)
	}
}

func TestScanLinesReportsAnOverlongLine(t *testing.T) {
	if err := scanLines(strings.NewReader(strings.Repeat("x", maxLogLine+1)), func(string) error { return nil }); err == nil {
		t.Error("an overlong line: expected an error")
	}
}

func TestFollowLogsStopsOnCancel(t *testing.T) {
	k := kfake.NewClientset(labelledPod("ns", "p-1", "app", "c"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out bytes.Buffer
	if err := FollowLogs(ctx, k, []PodLogTarget{{Namespace: "ns", Pod: "p-1", Container: "c"}},
		LogReadOptions{}, &out); err != nil {
		t.Errorf("FollowLogs on a cancelled context = %v", err)
	}
}

// onceWriter fails its first write and then succeeds.
type onceWriter struct{ failed bool }

func (w *onceWriter) Write(p []byte) (int, error) {
	if !w.failed {
		w.failed = true
		return 0, errors.New("boom")
	}
	return len(p), nil
}

func TestFilterLinesReturnsAWriteError(t *testing.T) {
	if err := filterLines(strings.NewReader("one\n"), "p/c", nil, &onceWriter{}); err == nil {
		t.Error("a write failure was swallowed")
	}
}
