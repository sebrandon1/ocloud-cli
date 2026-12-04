package cmd

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newSpokeCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "spoke",
		Short: "Work with a provisioned spoke cluster",
	}
	cmd.AddCommand(newSpokeKubeconfigCommand(opts))
	return cmd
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
		Args: cobra.ExactArgs(1),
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
			if err := os.WriteFile(out, data, 0o600); err != nil {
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
