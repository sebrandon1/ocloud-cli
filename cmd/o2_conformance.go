package cmd

import (
	"errors"
	"fmt"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

var errConformanceFailed = errors.New("O2 conformance failed")

func newO2ConformanceCommand(_ *options) *cobra.Command {
	var (
		level    string
		mutate   bool
		callback string
		profile  string
	)
	cmd := &cobra.Command{
		Use:   "conformance",
		Short: "Run O2 IMS conformance checks",
		Long: `Run read-only core conformance checks, or the full suite with
--level full. Full adds subscription lifecycle and callback validation and
requires --allow-mutate plus --callback-url. Checks that cannot run because a
prerequisite is missing report SKIP, not a false PASS or FAIL.

Exit status is 0 when no check fails and 2 (OCM_CHECK_FAILED) when a check fails.`,
		Example: `  ocloud o2 conformance
  ocloud o2 conformance --level full --allow-mutate --callback-url https://example.com/callback -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if level != ocloud.ConformanceCore && level != ocloud.ConformanceFull {
				return fmt.Errorf("--level must be core or full")
			}
			if profile != "" {
				if _, ok := version.Profiles[profile]; !ok {
					return fmt.Errorf("--profile must be one of 4.22, 5.0 or 5.1")
				}
			}
			client, err := o2Client(cmd.Context(), o2CachePath)
			if err != nil {
				return err
			}
			report := ocloud.RunConformance(cmd.Context(), client, ocloud.ConformanceOptions{
				Level:       level,
				Mutate:      mutate,
				CallbackURL: callback,
				Profile:     profile,
			})
			if done, err := printStructured(cmd, report); done {
				if err != nil {
					return err
				}
			} else {
				rows := make([][]string, 0, len(report.Checks))
				for _, check := range report.Checks {
					rows = append(rows, []string{check.ID, check.Result, dash(check.Detail)})
				}
				if err := cliout.PrintTable(cmd.OutOrStdout(), []string{"CHECK", "RESULT", "DETAIL"}, rows); err != nil {
					return err
				}
			}
			if report.Failed() {
				return errConformanceFailed
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&level, "level", ocloud.ConformanceCore, "conformance level: core or full")
	cmd.Flags().BoolVar(&mutate, "allow-mutate", false, "allow full-level checks that create and delete subscriptions")
	cmd.Flags().StringVar(&callback, "callback-url", "", "callback URL for subscription checks")
	cmd.Flags().StringVar(&profile, "profile", "", "O-Cloud release profile to record in the report: 4.22, 5.0 or 5.1")
	return cmd
}
