package cmd

import (
	"context"
	"fmt"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

// detectedOCMVersion returns the hub's release without printing the fallback
// note that interactive commands use.
func detectedOCMVersion(ctx context.Context, dyn dynamic.Interface) string {
	comp, _ := ocloud.DetectOCM(ctx, dyn)
	if p, ok := version.ProfileFor(comp.Version); ok {
		return p.Release
	}
	return version.Default
}

func checkpointDirFlag(cmd *cobra.Command, dir *string) {
	cmd.PersistentFlags().StringVar(dir, "dir", "", "checkpoint directory (default .ocloud/checkpoints)")
}

func newProvisionCheckpointCommand(opts *options, cliVersion string) *cobra.Command {
	var (
		dir  string
		note string
	)
	cmd := &cobra.Command{
		Use:   "checkpoint UUID",
		Short: "Capture a restorable before-image of a ProvisioningRequest",
		Long: `Capture the ProvisioningRequest spec, its ClusterTemplate and the
ConfigMaps that template references. Secret payloads and status are not
stored. The checkpoint is written atomically at mode 0600 under
.ocloud/checkpoints/<uuid>/ and can be restored with provision rollback.`,
		Example: `  ocloud provision checkpoint <uuid> --note before-upgrade
  ocloud provision checkpoint list <uuid>
  ocloud provision checkpoint show <uuid> --to last`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			cp, path, err := ocloud.CreateCheckpoint(cmd.Context(), clients.Dyn, args[0], ocloud.CheckpointOptions{
				Dir:        dir,
				Operation:  "manual",
				Note:       note,
				CLIVersion: cliVersion,
				OCMVersion: detectedOCMVersion(cmd.Context(), clients.Dyn),
			}, nil)
			if err != nil {
				return err
			}
			result := struct {
				Path       string             `json:"path" yaml:"path"`
				Checkpoint *ocloud.Checkpoint `json:"checkpoint" yaml:"checkpoint"`
			}{Path: path, Checkpoint: cp}
			if done, err := printStructured(cmd, result); done {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "checkpoint written to %s\n", path)
			return err
		},
	}
	cmd.Flags().StringVar(&note, "note", "", "note recorded in the checkpoint")
	checkpointDirFlag(cmd, &dir)

	list := &cobra.Command{
		Use:     "list UUID",
		Short:   "List checkpoints for a ProvisioningRequest",
		Example: `  ocloud provision checkpoint list <uuid>`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			summaries, err := ocloud.ListCheckpoints(dir, args[0])
			if err != nil {
				return err
			}
			if done, err := printStructured(cmd, summaries); done {
				return err
			}
			rows := make([][]string, 0, len(summaries))
			for _, s := range summaries {
				rows = append(rows, []string{s.Timestamp, s.Operation, s.Note, fmt.Sprint(s.Objects)})
			}
			if len(rows) == 0 {
				rows = append(rows, []string{"(none)", "-", "-", "0"})
			}
			return cliout.PrintTable(cmd.OutOrStdout(), []string{"TIMESTAMP", "OPERATION", "NOTE", "OBJECTS"}, rows)
		},
	}

	var to string
	show := &cobra.Command{
		Use:   "show UUID",
		Short: "Show a checkpoint with sensitive values redacted",
		Example: `  ocloud provision checkpoint show <uuid>
  ocloud provision checkpoint show <uuid> --to 20261221T120000.000000000Z`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cp, _, err := ocloud.LoadCheckpoint(dir, args[0], to)
			if err != nil {
				return err
			}
			redacted := cp.Redacted()
			if done, err := printStructured(cmd, redacted); done {
				return err
			}
			data, err := yamlx.Marshal(redacted)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), string(data))
			return err
		},
	}
	show.Flags().StringVar(&to, "to", "last", "checkpoint timestamp, or last")
	cmd.AddCommand(list, show)
	return cmd
}

func newProvisionRollbackCommand(opts *options) *cobra.Command {
	var (
		to      string
		dir     string
		dryRun  bool
		confirm bool
	)
	cmd := &cobra.Command{
		Use:   "rollback UUID",
		Short: "Restore a checkpoint through the Day 2 plan engine",
		Long: `Restore the ProvisioningRequest, ClusterTemplate and policy ConfigMaps
captured by a checkpoint. The restoration is previewed as a Day 2 plan first.
Rollback refuses to run while reconciliation is in flight or when live
declarative state has diverged from both the checkpoint and the expected
post-mutation state. Server-managed metadata and status are never restored.

A confirmed rollback requires --confirm. --dry-run prints the plan and writes
nothing. Rollback restores hub declarative state; it does not undo actions
O-Cloud Manager already performed on a spoke.`,
		Example: `  ocloud provision rollback <uuid> --dry-run
  ocloud provision rollback <uuid> --to last --confirm
  ocloud provision rollback <uuid> --to 20261221T120000.000000000Z --dry-run`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			result, rollbackErr := ocloud.Rollback(cmd.Context(), clients.Dyn, ocloud.RollbackOptions{
				ID:      args[0],
				Dir:     dir,
				To:      to,
				DryRun:  dryRun,
				Confirm: confirm,
			})
			if outputFormat(cmd) != cliout.FormatTable {
				if result != nil {
					if _, err := printStructured(cmd, result); err != nil {
						return err
					}
				}
				return rollbackErr
			}
			if result != nil && result.Plan != nil {
				if err := printPlan(cmd, result.Plan); err != nil {
					return err
				}
			}
			if rollbackErr != nil {
				return rollbackErr
			}
			printDay2Action(cmd, result.Action)
			if result.Action == "rolled back" {
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "restored from %s\n", result.Checkpoint)
			}
			return err
		},
	}
	cmd.Flags().StringVar(&to, "to", "last", "checkpoint timestamp, or last")
	cmd.Flags().StringVar(&dir, "dir", "", "checkpoint directory (default .ocloud/checkpoints)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "print the restoration plan without writing")
	cmd.Flags().BoolVar(&confirm, "confirm", false, "confirm restoring the checkpoint")
	return cmd
}
