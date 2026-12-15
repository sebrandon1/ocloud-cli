package cmd

import (
	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newNodeCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "node",
		Short:   "Inspect AllocatedNodes",
		Example: `  ocloud node list`,
	}
	cmd.AddCommand(newNodeListCommand(opts), newNodeShowCommand(opts))
	return cmd
}

func newNodeListCommand(opts *options) *cobra.Command {
	var nar string
	cmd := &cobra.Command{
		Use:     "list",
		Short:   "List AllocatedNodes and the BareMetalHosts behind them",
		Example: `  ocloud node list`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			nodes, err := ocloud.ListAllocatedNodes(cmd.Context(), clients.Dyn, nar)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			switch outputFormat(cmd) {
			case cliout.FormatJSON:
				return cliout.PrintJSON(out, nodes)
			case cliout.FormatYAML:
				return yamlx.Print(out, nodes)
			}
			rows := make([][]string, 0, len(nodes))
			for _, n := range nodes {
				rows = append(rows, []string{n.Name, dash(n.Namespace), dash(n.NAR), dash(n.Group), dash(n.BMH),
					dash(n.Hostname), dash(n.HwProfile), dash(n.Provisioned)})
			}
			if len(rows) == 0 {
				rows = append(rows, []string{"(none)", "-", "-", "-", "-", "-", "-", "-"})
			}
			return cliout.PrintTable(out, []string{"NODE", "NAMESPACE", "REQUEST", "GROUP", "BMH", "HOSTNAME", "HWPROFILE", "PROVISIONED"}, rows)
		},
	}
	cmd.Flags().StringVar(&nar, "nar", "", "only nodes of this NodeAllocationRequest")
	return cmd
}

func newNodeShowCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:     "show [NAMESPACE/]NAME",
		Short:   "Show one AllocatedNode",
		Example: `  ocloud node show <allocated-node>`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			node, conds, err := ocloud.GetAllocatedNode(cmd.Context(), clients.Dyn, args[0])
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			detail := map[string]any{"node": node, "conditions": conds}
			switch outputFormat(cmd) {
			case cliout.FormatJSON:
				return cliout.PrintJSON(out, detail)
			case cliout.FormatYAML:
				return yamlx.Print(out, detail)
			}
			w := &errWriter{w: out}
			w.printf("AllocatedNode %s (%s)\n", node.Name, dash(node.Namespace))
			w.printf("  request:  %s\n  group:    %s\n  bmh:      %s\n  hostname: %s\n  hwprofile: %s\n  bmc:      %s\n",
				dash(node.NAR), dash(node.Group), dash(node.BMH), dash(node.Hostname), dash(node.HwProfile), dash(ocloud.RedactAddress(node.BMCAddress)))
			w.printf("  provisioned: %s", dash(node.Provisioned))
			if node.Message != "" {
				w.printf(" (%s)", node.Message)
			}
			w.printf("\n")
			w.section("Conditions", conditionTable(conds))
			return w.err
		},
	}
}
