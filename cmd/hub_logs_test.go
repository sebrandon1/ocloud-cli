package cmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func logsPod(ns, name, app string, containers ...string) *corev1.Pod {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Namespace: ns, Name: name, Labels: map[string]string{"app": app},
	}}
	for _, c := range containers {
		pod.Spec.Containers = append(pod.Spec.Containers, corev1.Container{Name: c})
	}
	return pod
}

func TestPrintLogComponents(t *testing.T) {
	components := []ocloud.LogComponentInfo{{Component: "alarms-server", Pods: 2, Ready: 1}}
	var buf bytes.Buffer
	cmd := &cobra.Command{}
	cmd.Flags().StringP("output", "o", "", "")
	cmd.SetOut(&buf)

	if err := printLogComponents(cmd, components); err != nil || !strings.Contains(buf.String(), "alarms-server") {
		t.Errorf("table = %q, %v", buf.String(), err)
	}
	buf.Reset()
	if err := printLogComponents(cmd, nil); err != nil || !strings.Contains(buf.String(), "(none)") {
		t.Errorf("empty = %q, %v", buf.String(), err)
	}
	for _, format := range []string{"json", "yaml"} {
		if err := cmd.Flags().Set("output", format); err != nil {
			t.Fatal(err)
		}
		buf.Reset()
		if err := printLogComponents(cmd, components); err != nil || !strings.Contains(buf.String(), "alarms-server") {
			t.Errorf("%s = %q, %v", format, buf.String(), err)
		}
	}
}

func TestPrintLogLines(t *testing.T) {
	lines := []ocloud.LogLine{{Pod: "p", Container: "c", Line: "hello"}}
	var buf bytes.Buffer
	cmd := &cobra.Command{}
	cmd.Flags().StringP("output", "o", "", "")
	cmd.SetOut(&buf)

	if err := printLogLines(cmd, lines); err != nil || buf.String() != "p/c: hello\n" {
		t.Errorf("table = %q, %v", buf.String(), err)
	}
	for _, format := range []string{"json", "yaml"} {
		if err := cmd.Flags().Set("output", format); err != nil {
			t.Fatal(err)
		}
		buf.Reset()
		if err := printLogLines(cmd, lines); err != nil || !strings.Contains(buf.String(), "hello") {
			t.Errorf("%s = %q, %v", format, buf.String(), err)
		}
	}
}

func TestHubLogs(t *testing.T) {
	useClients(t, kubetest.Clients([]runtime.Object{
		logsPod("oran-o2ims", "oran-o2ims-controller-manager-1", "controller", "manager"),
		logsPod("oran-o2ims", "alarms-server-1", "alarms-server", "server"),
	}))

	out := mustRun(t, "hub", "logs", "-n", "oran-o2ims", "--list")
	for _, want := range []string{"controller", "alarms-server"} {
		if !strings.Contains(out, want) {
			t.Errorf("--list output missing %q:\n%s", want, out)
		}
	}

	out = mustRun(t, "hub", "logs", "controller", "-n", "oran-o2ims")
	if !strings.Contains(out, "oran-o2ims-controller-manager-1/manager: fake logs") {
		t.Errorf("logs output = %q", out)
	}

	// -o prints the records, and --follow refuses a structured format.
	out = mustRun(t, "hub", "logs", "controller", "-n", "oran-o2ims", "-o", "json")
	if !strings.Contains(out, `"line"`) {
		t.Errorf("json output = %q", out)
	}
	if _, err := run(t, "hub", "logs", "controller", "-n", "oran-o2ims", "-o", "json", "--follow"); err == nil ||
		!strings.Contains(err.Error(), "drop -o json") {
		t.Errorf("follow with -o = %v", err)
	}

	if _, err := run(t, "hub", "logs", "nope", "-n", "oran-o2ims"); err == nil ||
		!strings.Contains(err.Error(), "no pod matches") {
		t.Errorf("unknown component = %v", err)
	}
}

func TestHubLogsFollow(t *testing.T) {
	useClients(t, kubetest.Clients([]runtime.Object{
		logsPod("oran-o2ims", "alarms-server-1", "alarms-server", "server"),
	}))
	out := mustRun(t, "hub", "logs", "alarms", "-n", "oran-o2ims", "--follow")
	if !strings.Contains(out, "alarms-server-1/server: fake logs") {
		t.Errorf("follow output = %q", out)
	}
}

func TestPrintDevDeployStatus(t *testing.T) {
	info := &ocloud.DevDeployStatusInfo{
		CSV: "oran-o2ims.v5.1.0", Namespace: "oran-o2ims", Dev: true,
		Image: "quay.io/me/oran-o2ims:dev", Commit: "a1b2c3d4",
		BackupDir: "/tmp/backup", BackupFound: true, PodsReady: 3, PodsTotal: 3,
	}
	var buf bytes.Buffer
	cmd := &cobra.Command{}
	cmd.Flags().StringP("output", "o", "", "")
	cmd.SetOut(&buf)

	if err := printDevDeployStatus(cmd, info); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"dev build", "quay.io/me/oran-o2ims:dev", "a1b2c3d4", "3/3 ready", "release backup saved"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("output missing %q:\n%s", want, buf.String())
		}
	}
	for _, format := range []string{"json", "yaml"} {
		if err := cmd.Flags().Set("output", format); err != nil {
			t.Fatal(err)
		}
		buf.Reset()
		if err := printDevDeployStatus(cmd, info); err != nil || !strings.Contains(buf.String(), "oran-o2ims.v5.1.0") {
			t.Errorf("%s = %q, %v", format, buf.String(), err)
		}
	}
}

func TestHubLogsUsesTheContextNamespace(t *testing.T) {
	useClients(t, kubetest.Clients([]runtime.Object{
		logsPod("default", "alarms-server-1", "alarms-server", "server"),
	}))
	out := mustRun(t, "hub", "logs", "alarms")
	if !strings.Contains(out, "alarms-server-1/server: fake logs") {
		t.Errorf("output = %q", out)
	}
}
