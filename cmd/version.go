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
		Example: `  ocloud version
  ocloud version -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			result := versionResult{Version: version}
			if done, err := printStructured(cmd, result); done {
				return err
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "ocloud version %s\n", result.Version)
			return err
		},
	}
}

// outputFormat returns the validated output format from the persistent
// --output flag. When the flag is absent it returns cliout.FormatTable, the
// name the rest of the tree uses for the human-readable report; that is not a
// value -o accepts.
func outputFormat(cmd *cobra.Command) string {
	markStructured(cmd)
	format, err := cmd.Flags().GetString("output")
	if err != nil || format == "" {
		return cliout.FormatTable
	}
	return format
}

// printStructured writes v as JSON or YAML when --output asks for one. It
// reports false, having written nothing, when the human report is wanted.
func printStructured(cmd *cobra.Command, v any) (bool, error) {
	switch outputFormat(cmd) {
	case cliout.FormatJSON:
		return true, cliout.PrintJSON(cmd.OutOrStdout(), v)
	case cliout.FormatYAML:
		return true, yamlx.Print(cmd.OutOrStdout(), v)
	}
	return false, nil
}
