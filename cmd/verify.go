package cmd

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newVerifyCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "verify",
		Short:   "Prove a spoke is managed the O-Cloud Manager way and is observable",
		Example: `  ocloud verify cluster example-sno`,
	}
	cmd.AddCommand(newVerifyClusterCommand(opts), newVerifyMetricsCommand(opts))
	return cmd
}

func newVerifyClusterCommand(opts *options) *cobra.Command {
	var (
		vopts     ocloud.VerifyOptions
		consoleCA string
		o2opts    o2Options
	)
	cmd := &cobra.Command{
		Use:   "cluster CLUSTER",
		Short: "Check the ManagedCluster, its hosts and the API certificate",
		Long: `Check that O-Cloud Manager really manages the cluster:

  - the ManagedCluster has the operator-set templateId label and Available=True
  - every BareMetalHost in the cluster is provisioned and not marked detached
  - api.<cluster> serves the same certificate as the node IP (--node-ip), so a
    stale VIP pointing at an old cluster is caught
  - the console route answers

Each check prints PASS, WARN or FAIL with its evidence; the command exits
non-zero on any FAIL. The O2 inventory checks come with the o2 client.`,
		Example: `  ocloud verify cluster example-sno --node-ip 192.0.2.10`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			if consoleCA != "" {
				ca, err := os.ReadFile(consoleCA)
				if err != nil {
					return fmt.Errorf("reading --console-ca: %w", err)
				}
				if vopts.Get, err = ocloud.HTTPProbeWithCA(ca); err != nil {
					return fmt.Errorf("--console-ca: %w", err)
				}
			}
			ctx := cmd.Context()
			profile := hubProfile(ctx, cmd, clients.Dyn)
			checks := ocloud.VerifyCluster(ctx, clients, args[0], profile, vopts)
			if o2opts.endpoint != "" {
				o2opts.hub = opts
				client, err := newO2Client(ctx, o2opts)
				if err != nil {
					return err
				}
				checks = append(checks, ocloud.VerifyO2(ctx, client, args[0], profile.AlarmsAPIVersion)...)
			}
			return printChecks(cmd, checks)
		},
	}
	cmd.Flags().StringVar(&vopts.NodeIP, "node-ip", "", "a control-plane node IP to compare the API certificate with")
	cmd.Flags().StringVar(&vopts.APIHost, "api-host", "", "api host to check (default: api.<cluster>.<baseDomain>)")
	cmd.Flags().StringVar(&vopts.ConsoleURL, "console-url", "", "console URL to check (default: from the ClusterInstance baseDomain)")
	cmd.Flags().StringVar(&consoleCA, "console-ca", "", "PEM CA to trust for the console's router certificate")
	cmd.Flags().StringVar(&o2opts.endpoint, "o2-endpoint", "", "also check the O2 IMS APIs at this endpoint")
	cmd.Flags().StringVar(&o2opts.token, "o2-token", "", "token for the O2 endpoint (default: the one saved by o2 login)")
	cmd.Flags().StringVar(&o2opts.caFile, "o2-ca", "", "PEM CA bundle to trust for the O2 endpoint")
	cmd.Flags().StringVar(&o2opts.serverName, "o2-server-name", "", "TLS server name to verify when reaching the endpoint by IP, such as through a port-forward")
	cmd.Flags().StringVar(&o2opts.cachePath, "o2-token-cache", defaultTokenCache(), "where o2 login saved the token")
	// The former name of --o2-ca.
	cmd.Flags().StringVar(&o2opts.caFile, "o2-ca-file", "", "PEM CA bundle to trust for the O2 endpoint")
	_ = cmd.Flags().MarkHidden("o2-ca-file")
	return cmd
}

func newVerifyMetricsCommand(opts *options) *cobra.Command {
	var (
		token     string
		endpoint  string
		baremetal bool
	)
	cmd := &cobra.Command{
		Use:   "metrics CLUSTER",
		Short: "Check that ACM Observability has series for the cluster",
		Long: `Query ACM Observability's rbac-query-proxy for series with cluster="<cluster>".
--token is the user's ACM Observability token (an OpenShift OAuth token).

With --baremetal, also look for baremetal_* hardware sensor series. A cluster
whose hosts are detached has none, which is a warning.`,
		Example: `  ocloud verify metrics example-sno --token "$TOKEN"
  ocloud verify metrics example-sno --token "$TOKEN" --baremetal`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if token == "" {
				return fmt.Errorf("--token is required: it is your ACM Observability token")
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			thanos := &ocloud.Thanos{Endpoint: endpoint, Token: token}
			checks := ocloud.VerifyMetrics(cmd.Context(), clients, args[0], baremetal, thanos)
			return printChecks(cmd, checks)
		},
	}
	cmd.Flags().StringVar(&token, "token", "", "ACM Observability token")
	cmd.Flags().StringVar(&endpoint, "endpoint", "", "query endpoint (default: the rbac-query-proxy route)")
	cmd.Flags().BoolVar(&baremetal, "baremetal", false, "also check baremetal_* hardware sensor series")
	return cmd
}
