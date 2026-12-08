package cmd

import (
	"fmt"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"
)

type versionResult struct {
	Version string `json:"version" yaml:"version"`
}

// newVersionCommand prints the build version. It is offline so it works with
// no kubeconfig and can act as the CI smoke test.
func newVersionCommand(version string) *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the ocloud build version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			result := versionResult{Version: version}
			out := cmd.OutOrStdout()
			switch outputFormat(cmd) {
			case cliout.FormatJSON:
				return cliout.PrintJSON(out, result)
			case cliout.FormatYAML:
				return yamlx.Print(out, result)
			default:
				_, err := fmt.Fprintf(out, "ocloud version %s\n", result.Version)
				return err
			}
		},
	}
}

// outputFormat returns the validated output format from the persistent
// --output flag. When the flag is absent it returns cliout.FormatTable, the
// name the rest of the tree uses for the human-readable report; that is not a
// value -o accepts.
func outputFormat(cmd *cobra.Command) string {
	format, err := cmd.Flags().GetString("output")
	if err != nil || format == "" {
		return cliout.FormatTable
	}
	return format
}
