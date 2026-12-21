package cmd

import (
	"fmt"
	"time"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newTeardownCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "teardown",
		Short:   "Plan and apply safe cluster teardown",
		Example: `  ocloud teardown plan <uuid>`,
	}
	cmd.AddCommand(newTeardownPlanCommand(opts))
	return cmd
}

func newTeardownPlanCommand(opts *options) *cobra.Command {
	var (
		orphans  bool
		apply    bool
		confirm  bool
		interval time.Duration
		timeout  time.Duration
	)
	cmd := &cobra.Command{
		Use:   "plan [cluster|uuid]",
		Short: "Show the dependency graph, blockers and safe deletion order",
		Long: `Build the graph under a ProvisioningRequest: the request, its
NodeAllocationRequest and AllocatedNodes, BareMetalHosts, ClusterInstance,
assisted-installer objects, ManagedCluster, ClusterTemplate, policies,
ConfigMaps and referenced Secrets. The plan is read-only by default.

--orphans also reports objects whose owning request or cluster is gone.
--apply executes the reviewed plan, and requires --confirm. Shared objects are
retained, and hosts are released only after their AllocatedNode is removed.`,
		Example: `  ocloud teardown plan <uuid>
  ocloud teardown plan <uuid> --orphans
  ocloud teardown plan <uuid> --apply --confirm`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if apply && !confirm {
				return fmt.Errorf("refusing to apply teardown without --confirm")
			}
			target := ""
			if len(args) == 1 {
				target = args[0]
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			plan, err := ocloud.BuildTeardownPlan(ctx, clients.Dyn, target,
				hubProfile(ctx, cmd, clients.Dyn), ocloud.TeardownPlanOptions{Orphans: orphans})
			if err != nil {
				return err
			}
			if !apply {
				return printTeardownPlan(cmd, plan)
			}
			results, err := ocloud.ApplyTeardownPlan(ctx, clients.Dyn, plan, ocloud.ApplyTeardownOptions{
				Orphans:  orphans,
				Interval: interval,
				Timeout:  timeout,
				Report: func(line string) {
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s %s\n", time.Now().Format(time.TimeOnly), line)
				},
			})
			if err != nil {
				return err
			}
			if outputFormat(cmd) != cliout.FormatTable {
				_, err := printStructured(cmd, struct {
					Plan    *ocloud.TeardownPlan `json:"plan" yaml:"plan"`
					Results []ocloud.Result      `json:"results" yaml:"results"`
				}{Plan: plan, Results: results})
				return err
			}
			if err := printTeardownPlan(cmd, plan); err != nil {
				return err
			}
			return printInfraResults(cmd, results)
		},
	}
	cmd.Flags().BoolVar(&orphans, "orphans", false, "also report objects whose owning request or cluster is gone")
	cmd.Flags().BoolVar(&apply, "apply", false, "execute the plan (requires --confirm)")
	cmd.Flags().BoolVar(&confirm, "confirm", false, "confirm applying the teardown")
	cmd.Flags().DurationVar(&interval, "interval", 5*time.Second, "how often to poll while applying")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Minute, "how long to wait while applying")
	return cmd
}

func printTeardownPlan(cmd *cobra.Command, plan *ocloud.TeardownPlan) error {
	if done, err := printStructured(cmd, plan); done {
		return err
	}
	out := cmd.OutOrStdout()
	_, _ = fmt.Fprintf(out, "Teardown plan for cluster %s (ProvisioningRequest %s)\n", plan.Cluster, plan.UUID)
	if len(plan.Nodes) == 0 {
		_, _ = fmt.Fprintln(out, "No objects found.")
	}
	if len(plan.Nodes) > 0 {
		_, _ = fmt.Fprintln(out, "\nObjects:")
		for _, node := range plan.Nodes {
			shared := ""
			if node.Shared {
				shared = " [shared]"
			}
			_, _ = fmt.Fprintf(out, "  %-7s %s%s", node.Action, node.Key(), shared)
			if node.Reason != "" {
				_, _ = fmt.Fprintf(out, " - %s", node.Reason)
			}
			_, _ = fmt.Fprintln(out)
		}
	}
	if len(plan.Steps) > 0 {
		_, _ = fmt.Fprintln(out, "\nDeletion order:")
		for _, step := range plan.Steps {
			_, _ = fmt.Fprintf(out, "  %d. %-7s %s\n", step.Order, step.Action, step.Key())
		}
	}
	if len(plan.Blockers) > 0 {
		_, _ = fmt.Fprintln(out, "\nBlockers:")
		for _, blocker := range plan.Blockers {
			_, _ = fmt.Fprintf(out, "  - %s: %s\n", blocker.Object, blocker.Reason)
		}
	}
	if len(plan.Orphans) > 0 {
		_, _ = fmt.Fprintln(out, "\nOrphan candidates:")
		for _, orphan := range plan.Orphans {
			_, _ = fmt.Fprintf(out, "  - %s - %s\n", orphan.Key(), orphan.Reason)
		}
	}
	for _, collectionErr := range plan.CollectionErrors {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "collection: %s\n", collectionErr)
	}
	return nil
}
