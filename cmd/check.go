package cmd

import (
	"errors"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

// errChecksFailed makes a command exit non-zero after printing its report.
var errChecksFailed = errors.New("one or more checks failed")

// printChecks prints a check report and returns errChecksFailed if any
// check failed.
func printChecks(cmd *cobra.Command, checks []ocloud.Check) error {
	out := cmd.OutOrStdout()
	var err error
	switch outputFormat(cmd) {
	case cliout.FormatJSON:
		err = cliout.PrintJSON(out, checks)
	case cliout.FormatYAML:
		err = yamlx.Print(out, checks)
	default:
		rows := make([][]string, 0, len(checks))
		for _, c := range checks {
			rows = append(rows, []string{string(c.Status), c.Name, dash(c.Detail)})
		}
		err = cliout.PrintTable(out, []string{"STATUS", "CHECK", "DETAIL"}, rows)
	}
	if err != nil {
		return err
	}
	if ocloud.AnyFailed(checks) {
		return errChecksFailed
	}
	return nil
}
