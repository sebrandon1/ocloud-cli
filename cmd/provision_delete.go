package cmd

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newProvisionDeleteCommand(opts *options) *cobra.Command {
	var (
		confirm bool
		dopts   ocloud.DeleteOptions
	)
	cmd := &cobra.Command{
		Use:   "delete UUID",
		Short: "Delete a ProvisioningRequest, which deprovisions its cluster",
		Long: `Delete a ProvisioningRequest. O-Cloud Manager then deletes the cluster it
built and releases its hosts. This destroys the cluster, so it needs --confirm;
--dry-run shows what would be deleted and which hosts would be released.

--wait waits until the request is gone and every host is available again.
Nothing is forced: finalizers are left to O-Cloud Manager.`,
		Example: `  ocloud provision delete <uuid> --dry-run
  ocloud provision delete <uuid> --confirm --wait`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !dopts.DryRun && !confirm {
				return fmt.Errorf("refusing to delete ProvisioningRequest %s and its cluster without --confirm", args[0])
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			results, err := ocloud.DeleteProvision(ctx, clients.Dyn, args[0], hubProfile(ctx, cmd, clients.Dyn), dopts, func(line string) {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s %s\n", time.Now().Format(time.TimeOnly), line)
			})
			if perr := printInfraResults(cmd, results); perr != nil && err == nil {
				err = perr
			}
			return err
		},
	}
	f := cmd.Flags()
	f.BoolVar(&confirm, "confirm", false, "confirm deleting the request and its cluster")
	f.BoolVar(&dopts.DryRun, "dry-run", false, "show what would be deleted")
	f.BoolVar(&dopts.Wait, "wait", false, "wait until the request is gone and its hosts are available")
	f.DurationVar(&dopts.Interval, "interval", 15*time.Second, "how often --wait polls")
	f.DurationVar(&dopts.Timeout, "timeout", time.Hour, "how long --wait waits")
	return cmd
}

func newProvisionLogsCommand(opts *options) *cobra.Command {
	var since time.Duration
	cmd := &cobra.Command{
		Use:   "logs [UUID]",
		Short: "Show the operator, hardware manager and metal3 log lines about a request",
		Long: `Print the recent log lines that mention a ProvisioningRequest's UUID, cluster
name, BareMetalHosts or hostnames, from the O-Cloud Manager controller, the
hardware manager, the BareMetalHost operator and Ironic. Each line is prefixed
with its pod and container.`,
		Example: `  ocloud provision logs
  ocloud provision logs <uuid> --since 24h`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			id, err := pickProvision(ctx, clients.Dyn, args)
			if err != nil {
				return err
			}
			s, err := ocloud.GetProvisionStatus(ctx, clients.Dyn, id, hubProfile(ctx, cmd, clients.Dyn))
			if err != nil {
				return err
			}
			// DetectOCM reports the default namespace when no CSV is found.
			comp, _ := ocloud.DetectOCM(ctx, clients.Dyn)
			notes, err := ocloud.CollectLogs(ctx, clients.Kube, ocloud.ProvisionLogSources(comp.Namespace), ocloud.LogTerms(s), since, cmd.OutOrStdout())
			for _, n := range notes {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "note: %s\n", n)
			}
			return err
		},
	}
	cmd.Flags().DurationVar(&since, "since", 24*time.Hour, "how far back to read (0 reads the whole log)")
	return cmd
}
