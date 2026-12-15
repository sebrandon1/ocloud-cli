package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/fileutil"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newSpokeCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "spoke",
		Short:   "Work with a provisioned spoke cluster",
		Example: `  ocloud spoke list`,
	}
	cmd.AddCommand(newSpokeListCommand(opts), newSpokeKubeconfigCommand(opts))
	return cmd
}

func newSpokeListCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the hub's spokes and which O-Cloud Manager provisioned",
		Long: `List the hub's ManagedClusters. TEMPLATE is set when O-Cloud Manager
provisioned the cluster through a ClusterTemplate and is "-" for a cluster that
was only imported, such as a plain ZTP spoke.`,
		Example: `  ocloud spoke list`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			spokes, err := ocloud.ListSpokes(cmd.Context(), clients)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			switch outputFormat(cmd) {
			case cliout.FormatJSON:
				return cliout.PrintJSON(out, spokes)
			case cliout.FormatYAML:
				return yamlx.Print(out, spokes)
			}
			return printSpokes(out, spokes)
		},
	}
}

// printSpokes writes the summary line and table shared by `hub info` and
// `spoke list`.
func printSpokes(out io.Writer, spokes []ocloud.SpokeSummary) error {
	if len(spokes) == 0 {
		_, err := fmt.Fprintln(out, "Spokes  none")
		return err
	}
	managed := 0
	for _, s := range spokes {
		if s.Template != "" {
			managed++
		}
	}
	summary := fmt.Sprintf("Spokes  %d", len(spokes))
	switch {
	case managed == len(spokes):
		summary += "  ·  all via O-Cloud Manager"
	case managed > 0:
		summary += fmt.Sprintf("  ·  %d via O-Cloud Manager", managed)
	}
	if _, err := fmt.Fprintln(out, summary); err != nil {
		return err
	}
	rows := make([][]string, 0, len(spokes))
	for _, s := range spokes {
		rows = append(rows, []string{s.Name, dash(s.Template), s.Available, s.Joined})
	}
	return cliout.PrintTable(out, []string{"NAME", "TEMPLATE", "AVAILABLE", "JOINED"}, rows)
}

func newSpokeKubeconfigCommand(opts *options) *cobra.Command {
	var (
		out      string
		serverIP string
	)
	cmd := &cobra.Command{
		Use:   "kubeconfig CLUSTER",
		Short: "Write the spoke's admin kubeconfig from the hub (mode 600)",
		Long: `Write the <cluster>-admin-kubeconfig Secret from the cluster namespace on the
hub. The kubeconfig authenticates as cluster-admin, so it is written at mode
600 and never printed.

With --server-ip, the server is rewritten to https://<ip>:6443 and
tls-server-name is set to the API DNS name. The certificate is still checked
against that name, so this keeps working when DNS or the VIPs are wrong,
without weakening TLS.`,
		Example: `  ocloud spoke kubeconfig example-sno --out ./example-sno.kubeconfig`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if out == "" {
				return fmt.Errorf("--out is required: the kubeconfig is a credential and is never printed")
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			data, err := ocloud.SpokeKubeconfig(cmd.Context(), clients.Kube, args[0])
			if err != nil {
				return err
			}
			if serverIP != "" {
				if data, err = ocloud.RewriteServer(data, serverIP); err != nil {
					return err
				}
			}
			if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
				return fmt.Errorf("creating %s: %w", filepath.Dir(out), err)
			}
			if err := fileutil.WritePrivate(out, data); err != nil {
				return fmt.Errorf("writing %s: %w", out, err)
			}
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "wrote %s (mode 600)\n", out)
			return nil
		},
	}
	cmd.Flags().StringVar(&out, "out", "", "file to write the kubeconfig to")
	cmd.Flags().StringVar(&serverIP, "server-ip", "", "rewrite the server to this node IP, keeping tls-server-name")
	return cmd
}
