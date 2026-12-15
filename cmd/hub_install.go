package cmd

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newHubInstallCommand(opts *options) *cobra.Command {
	var (
		namespace       string
		channel         string
		source          string
		sourceNamespace string
		approval        string
		wait            bool
		timeout         time.Duration
		interval        time.Duration
		dryRun          bool
	)
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install the O-Cloud Manager operator",
		Long: `Create the Namespace, OperatorGroup and Subscription that let OLM install
the O-Cloud Manager operator, then optionally wait for it to become ready.

The objects are created only; a rerun reports them unchanged. Use --dry-run to
see what would change without writing anything.`,
		Example: `  ocloud hub install --dry-run
  ocloud hub install --wait`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			results, err := ocloud.InstallOCM(cmd.Context(), clients, ocloud.InstallOptions{
				Namespace:       namespace,
				Channel:         channel,
				Source:          source,
				SourceNamespace: sourceNamespace,
				Approval:        approval,
				DryRun:          dryRun,
			})
			if printErr := printInfraResults(cmd, results); printErr != nil {
				return printErr
			}
			if err != nil {
				return err
			}
			if !wait {
				return nil
			}
			comp, err := ocloud.WaitForOCM(cmd.Context(), clients.Dyn, namespace, interval, timeout,
				func(line string) {
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s %s\n", time.Now().Format(time.TimeOnly), line)
				})
			if comp != nil && comp.Found {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "O-Cloud Manager %s %s\n", comp.Version, comp.Phase)
			}
			return err
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", ocloud.DefaultOCMNamespace, "namespace to install into")
	cmd.Flags().StringVar(&channel, "channel", ocloud.DefaultInstallChannel, "Subscription channel")
	cmd.Flags().StringVar(&source, "source", ocloud.DefaultInstallSource, "catalog source")
	cmd.Flags().StringVar(&sourceNamespace, "source-namespace", ocloud.DefaultInstallSourceNamespace, "catalog source namespace")
	cmd.Flags().StringVar(&approval, "approval", ocloud.DefaultInstallApproval, "install plan approval: Automatic or Manual")
	cmd.Flags().BoolVar(&wait, "wait", false, "wait for the CSV to succeed and the Inventory to become ready")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Minute, "how long to wait with --wait")
	cmd.Flags().DurationVar(&interval, "interval", 5*time.Second, "how often to poll with --wait")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report what would change without writing")
	return cmd
}
