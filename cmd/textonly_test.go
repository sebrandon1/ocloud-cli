package cmd

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func TestTextOnlyCommandsExist(t *testing.T) {
	if missing := markTextOnly(NewRootCommand("test")); len(missing) > 0 {
		t.Errorf("textOnlyCommands names commands that do not exist: %v", missing)
	}
}

func TestTextOnlyRejectsOutput(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	for _, args := range [][]string{
		{"qe", "token", "-o", "json"},
		{"provision", "logs", "-o", "yaml"},
		{"completion", "bash", "-o", "json"},
	} {
		_, err := run(t, args...)
		if err == nil || !strings.Contains(err.Error(), "-o is not supported by `ocloud "+args[0]) {
			t.Errorf("%v: err = %v", args, err)
		}
	}
	if out, err := run(t, "completion", "bash"); err != nil || !strings.Contains(out, "bash completion") {
		t.Errorf("completion without -o: %v", err)
	}
}

func TestMarkTextOnlyReportsMissing(t *testing.T) {
	missing := markTextOnly(&cobra.Command{Use: "bare"})
	if len(missing) != len(textOnlyCommands) {
		t.Errorf("a root with no commands should miss all %d, got %v", len(textOnlyCommands), missing)
	}
}
