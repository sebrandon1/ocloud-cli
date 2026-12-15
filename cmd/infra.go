package cmd

import (
	"fmt"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newInfraCommand(opts *options) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:     "infra",
		Short:   "Manage the O-Cloud hierarchy: Location, OCloudSite, ResourcePool",
		Example: `  ocloud infra apply -f lab.yaml --dry-run`,
	}
	cmd.PersistentFlags().StringVar(&namespace, "namespace", ocloud.DefaultOCMNamespace, "namespace of the hierarchy custom resources")
	cmd.AddCommand(
		newInfraApplyCommand(opts, &namespace),
		newInfraListCommand(opts, &namespace),
		newInfraDeleteCommand(opts, &namespace),
		newInfraExportCommand(opts, &namespace),
	)
	return cmd
}

func newInfraApplyCommand(opts *options, namespace *string) *cobra.Command {
	var (
		file   string
		dryRun bool
	)
	cmd := &cobra.Command{
		Use:   "apply",
		Short: "Create or update the hierarchy from a lab.yaml",
		Example: `  ocloud infra apply -f lab.yaml --dry-run
  ocloud infra apply -f lab.yaml`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := ocloud.LoadLab(file)
			if err != nil {
				return err
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			results, err := ocloud.Apply(cmd.Context(), clients.Dyn, cfg, *namespace, dryRun)
			if err != nil {
				return err
			}
			return printInfraResults(cmd, results)
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "path to the lab.yaml")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report what would change without changing the cluster")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

func newInfraListCommand(opts *options, namespace *string) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List the hierarchy objects on the hub",
		Example: `  ocloud infra list`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			results, err := ocloud.List(cmd.Context(), clients.Dyn, *namespace)
			if err != nil {
				return err
			}
			// A listing has no action, so the table leaves that column out.
			if done, err := printStructured(cmd, results); done || err != nil {
				return err
			}
			rows := make([][]string, 0, len(results))
			for _, r := range results {
				rows = append(rows, []string{r.Kind, r.Name, r.Namespace, dash(r.Detail)})
			}
			if len(rows) == 0 {
				rows = append(rows, []string{"(none)", "-", "-", "-"})
			}
			return cliout.PrintTable(cmd.OutOrStdout(), []string{"KIND", "NAME", "NAMESPACE", "DETAIL"}, rows)
		},
	}
}

func newInfraDeleteCommand(opts *options, namespace *string) *cobra.Command {
	var (
		file    string
		dryRun  bool
		confirm bool
	)
	cmd := &cobra.Command{
		Use:   "delete",
		Short: "Delete the hierarchy from a lab.yaml, in reverse order",
		Example: `  ocloud infra delete -f lab.yaml --dry-run
  ocloud infra delete -f lab.yaml --confirm`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := ocloud.LoadLab(file)
			if err != nil {
				return err
			}
			if !dryRun && !confirm {
				return fmt.Errorf("refusing to delete the hierarchy without --confirm")
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			results, err := ocloud.Delete(cmd.Context(), clients.Dyn, cfg, *namespace, dryRun)
			if err != nil {
				return err
			}
			return printInfraResults(cmd, results)
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "path to the lab.yaml")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report what would be deleted without deleting")
	cmd.Flags().BoolVar(&confirm, "confirm", false, "confirm the deletion")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

func printInfraResults(cmd *cobra.Command, results []ocloud.Result) error {
	out := cmd.OutOrStdout()
	switch outputFormat(cmd) {
	case cliout.FormatJSON:
		return cliout.PrintJSON(out, results)
	case cliout.FormatYAML:
		return yamlx.Print(out, results)
	}

	rows := make([][]string, 0, len(results))
	for _, r := range results {
		rows = append(rows, []string{dash(string(r.Action)), r.Kind, r.Name, r.Namespace, dash(r.Detail)})
	}
	if len(rows) == 0 {
		rows = append(rows, []string{"-", "(none)", "-", "-", "-"})
	}
	return cliout.PrintTable(out, []string{"ACTION", "KIND", "NAME", "NAMESPACE", "DETAIL"}, rows)
}

func newInfraExportCommand(opts *options, namespace *string) *cobra.Command {
	var pool string
	cmd := &cobra.Command{
		Use:   "export [--pool NAME]",
		Short: "Print the hub's hierarchy and servers as a file for infra apply and server add",
		Long: `Print one Location, OCloudSite and ResourcePool chain, and the servers in the
pool, in the format ` + "`infra apply -f`" + ` and ` + "`server add -f`" + ` read. Applying the
output to the same hub reports unchanged.

BMC passwords are never exported: each server's bmc.credentialsFile is a
placeholder to point at a username/password file. Static network data is
not exported either; notes on stderr say what to fill in.`,
		Example: `  ocloud infra export
  ocloud infra export --pool example-pool`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			cfg, notes, err := ocloud.ExportLab(cmd.Context(), clients.Dyn, *namespace, pool)
			if err != nil {
				return err
			}
			for _, note := range notes {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "note: %s\n", note)
			}
			if outputFormat(cmd) == cliout.FormatJSON {
				return cliout.PrintJSON(cmd.OutOrStdout(), cfg)
			}
			return yamlx.Print(cmd.OutOrStdout(), cfg)
		},
	}
	cmd.Flags().StringVar(&pool, "pool", "", "ResourcePool to export (default: the only one)")
	return cmd
}
