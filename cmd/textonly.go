package cmd

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

// textOnlyCommands print plain text or write files, so -o has no meaning
// for them. They reject it rather than ignore it, so a script asking for
// JSON never parses a token or a log line by accident.
var textOnlyCommands = []string{
	"qe token",
	"qe env",
	"provision logs",
	"hub ca fetch",
	"spoke kubeconfig",
	"o2 login",
	"ztp backup",
	"template init",
	"completion",
	"mcp serve",
}

const textOnlyAnnotation = "ocloud.textOnly"

// markTextOnly annotates the commands in textOnlyCommands and returns the
// paths it could not find.
func markTextOnly(root *cobra.Command) []string {
	var missing []string
	for _, path := range textOnlyCommands {
		cmd, rest, err := root.Find(strings.Fields(path))
		if err != nil || len(rest) > 0 || cmd == root {
			missing = append(missing, path)
			continue
		}
		if cmd.Annotations == nil {
			cmd.Annotations = map[string]string{}
		}
		cmd.Annotations[textOnlyAnnotation] = "true"
	}
	return missing
}

// checkTextOnly fails when -o is given to a command that cannot honor it.
func checkTextOnly(cmd *cobra.Command, output string) error {
	if output == "" {
		return nil
	}
	if cmd.Annotations[textOnlyAnnotation] == "true" {
		return fmt.Errorf("%w: -o is not supported by `%s`: it prints plain text", errUnsupportedOutput, cmd.CommandPath())
	}
	return nil
}
