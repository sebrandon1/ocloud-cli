package cmd

import (
	"os"
	"testing"
)

// The live tests run only with OCLOUD_LIVE=1 and a hub kubeconfig:
//
//	OCLOUD_LIVE=1 OCLOUD_LIVE_KUBECONFIG=~/.kube/hub \
//	  OCLOUD_LIVE_CA=./hub-ca.pem go test ./cmd -run TestLive
//
// They use only read-only commands.
func liveFlags(t *testing.T) []string {
	t.Helper()
	if os.Getenv("OCLOUD_LIVE") != "1" {
		t.Skip("set OCLOUD_LIVE=1 and OCLOUD_LIVE_KUBECONFIG to run the live checks")
	}
	kubeconfig := os.Getenv("OCLOUD_LIVE_KUBECONFIG")
	if kubeconfig == "" {
		t.Fatal("OCLOUD_LIVE_KUBECONFIG is not set")
	}
	flags := []string{"--kubeconfig", kubeconfig}
	if ca := os.Getenv("OCLOUD_LIVE_CA"); ca != "" {
		flags = append(flags, "--ca-file", ca)
	}
	return flags
}

func TestLiveReadOnlyCommands(t *testing.T) {
	flags := liveFlags(t)
	for _, args := range [][]string{
		{"hub", "info"},
		// doctor exits non-zero when it finds something; a report is what
		// matters.
		{"hub", "doctor", "--skip-image-check"},
		{"hub", "inventory", "show"},
		{"template", "list"},
		{"provision", "list"},
		{"nar", "list"},
		{"node", "list"},
		{"firmware", "catalog", "list"}, // 5.x hubs only; a clean 4.22 refusal is fine
	} {
		out, err := run(t, append(args, flags...)...)
		allowedFailure := len(args) > 1 && (args[1] == "catalog" ||
			(args[0] == "hub" && args[1] == "doctor"))
		if err != nil && !allowedFailure {
			t.Errorf("ocloud %v: %v\n%s", args, err, out)
			continue
		}
		// An allowed failure may print nothing to stdout (the 4.22 refusal
		// goes to stderr, which the error carries).
		if out == "" && err == nil {
			t.Errorf("ocloud %v printed nothing", args)
		}
	}
}

func TestLiveTemplateValidate(t *testing.T) {
	flags := liveFlags(t)
	ref := os.Getenv("OCLOUD_LIVE_TEMPLATE")
	if ref == "" {
		t.Skip("set OCLOUD_LIVE_TEMPLATE=namespace/name.version to validate a template")
	}
	out, err := run(t, append([]string{"template", "validate", ref, "--skip-image-check"}, flags...)...)
	if err != nil {
		t.Errorf("template validate: %v\n%s", err, out)
	}
}
