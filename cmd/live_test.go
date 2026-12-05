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

// TestLiveO2 runs against an O2 endpoint when OCLOUD_LIVE_O2_ENDPOINT is
// set. Reach it by name, or by IP with OCLOUD_LIVE_O2_SERVER_NAME (for a
// port-forward) and OCLOUD_LIVE_O2_CA.
func TestLiveO2(t *testing.T) {
	endpoint := os.Getenv("OCLOUD_LIVE_O2_ENDPOINT")
	if endpoint == "" {
		t.Skip("set OCLOUD_LIVE_O2_ENDPOINT, OCLOUD_LIVE_O2_TOKEN and optionally OCLOUD_LIVE_O2_CA")
	}
	flags := []string{"--endpoint", endpoint, "--token", os.Getenv("OCLOUD_LIVE_O2_TOKEN")}
	if ca := os.Getenv("OCLOUD_LIVE_O2_CA"); ca != "" {
		flags = append(flags, "--o2-ca", ca)
	}
	if name := os.Getenv("OCLOUD_LIVE_O2_SERVER_NAME"); name != "" {
		flags = append(flags, "--o2-server-name", name)
	}
	for _, command := range []string{"locations", "sites", "pools", "resource-types", "clusters", "artifacts"} {
		out, err := run(t, append([]string{"o2", command}, flags...)...)
		if err != nil {
			t.Errorf("o2 %s: %v\n%s", command, err, out)
			continue
		}
		if out == "" {
			t.Errorf("o2 %s printed nothing", command)
		}
	}
}
