package cmd

import (
	"time"

	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newProvisionTimelineCommand(opts *options) *cobra.Command {
	var (
		since  time.Duration
		noLogs bool
	)
	cmd := &cobra.Command{
		Use:   "timeline [cluster|uuid]",
		Short: "Show one merged condition, Event and alarm timeline",
		Long: `Read the ProvisioningRequest's dependency chain and print conditions,
Kubernetes Events and O2 alarms in time order with relative offsets. Without a
cluster or UUID the only request on the hub is used.`,
		Example: `  ocloud provision timeline <uuid> --since 24h
  ocloud provision timeline <cluster> -o json`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target := ""
			if len(args) == 1 {
				target = args[0]
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			profile := hubProfile(cmd.Context(), cmd, clients.Dyn)
			result, err := ocloud.Timeline(cmd.Context(), clients, target,
				diagnoseOptions(cmd, opts, profile, since, true, noLogs))
			if err != nil {
				return err
			}
			return printTimelineResult(cmd, result)
		},
	}
	cmd.Flags().DurationVar(&since, "since", 24*time.Hour, "how far back to collect Events, logs and alarms")
	cmd.Flags().BoolVar(&noLogs, "no-logs", false, "skip pod log collection")
	return cmd
}
