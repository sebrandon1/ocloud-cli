package cmd

import (
	"strings"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newNARCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "nar",
		Short:   "Inspect NodeAllocationRequests",
		Example: `  ocloud nar list`,
	}
	cmd.AddCommand(newNARListCommand(opts), newNARShowCommand(opts))
	return cmd
}

func newNARListCommand(opts *options) *cobra.Command {
	var cluster string
	cmd := &cobra.Command{
		Use:     "list",
		Short:   "List NodeAllocationRequests and their nodes",
		Example: `  ocloud nar list`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			nars, err := ocloud.ListNARs(cmd.Context(), clients.Dyn)
			if err != nil {
				return err
			}
			if cluster != "" {
				var filtered []ocloud.NARInfo
				for _, n := range nars {
					if n.ClusterID == cluster {
						filtered = append(filtered, n)
					}
				}
				nars = filtered
			}
			return printNARs(cmd, nars)
		},
	}
	cmd.Flags().StringVar(&cluster, "cluster", "", "only requests for this cluster")
	return cmd
}

func printNARs(cmd *cobra.Command, nars []ocloud.NARInfo) error {
	out := cmd.OutOrStdout()
	switch outputFormat(cmd) {
	case cliout.FormatJSON:
		return cliout.PrintJSON(out, nars)
	case cliout.FormatYAML:
		return yamlx.Print(out, nars)
	}
	rows := make([][]string, 0, len(nars))
	for _, n := range nars {
		rows = append(rows, []string{n.Name, dash(n.Namespace), dash(n.ClusterID), dash(n.Site), dash(n.Provisioned),
			dash(n.Reason), dash(joinOrDash(n.Nodes))})
	}
	if len(rows) == 0 {
		rows = append(rows, []string{"(none)", "-", "-", "-", "-", "-", "-"})
	}
	return cliout.PrintTable(out, []string{"NAME", "NAMESPACE", "CLUSTER", "SITE", "PROVISIONED", "REASON", "NODES"}, rows)
}

func newNARShowCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:     "show [NAMESPACE/]NAME",
		Short:   "Show one NodeAllocationRequest",
		Example: `  ocloud nar show <request>`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			nar, err := ocloud.GetNAR(cmd.Context(), clients.Dyn, args[0])
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			switch outputFormat(cmd) {
			case cliout.FormatJSON:
				return cliout.PrintJSON(out, nar)
			case cliout.FormatYAML:
				return yamlx.Print(out, nar)
			}
			w := &errWriter{w: out}
			w.printf("NodeAllocationRequest %s (%s)\n", nar.Name, dash(nar.Namespace))
			w.printf("  cluster: %s\n  site:    %s\n  provisioned: %s (%s)\n", dash(nar.ClusterID), dash(nar.Site),
				dash(nar.Provisioned), dash(nar.Reason))
			if len(nar.Nodes) > 0 {
				w.printf("  nodes:   %s\n", joinOrDash(nar.Nodes))
			}
			w.section("Conditions", conditionTable(nar.Conditions))
			return w.err
		},
	}
}

func joinOrDash(items []string) string { return strings.Join(items, ", ") }
