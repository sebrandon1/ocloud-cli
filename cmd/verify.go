package cmd

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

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
		vflags verifyFlags
		o2opts o2Options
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
			vopts, err := vflags.options()
			if err != nil {
				return err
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
	vflags.add(cmd.Flags())
	addO2Flags(cmd.Flags(), &o2opts, "also check the O2 IMS APIs at this endpoint")
	// The former name of --o2-ca.
	cmd.Flags().StringVar(&o2opts.caFile, "o2-ca-file", "", "PEM CA bundle to trust for the O2 endpoint")
	_ = cmd.Flags().MarkHidden("o2-ca-file")
	return cmd
}

// verifyFlags are the `verify cluster` flags, shared with `test run`.
type verifyFlags struct {
	opts      ocloud.VerifyOptions
	consoleCA string
}

func (v *verifyFlags) add(f *pflag.FlagSet) {
	f.StringVar(&v.opts.NodeIP, "node-ip", "", "a control-plane node IP to compare the API certificate with")
	f.StringVar(&v.opts.APIHost, "api-host", "", "api host to check (default: api.<cluster>.<baseDomain>)")
	f.StringVar(&v.opts.ConsoleURL, "console-url", "", "console URL to check (default: from the ClusterInstance baseDomain)")
	f.StringVar(&v.consoleCA, "console-ca", "", "PEM CA to trust for the console's router certificate")
}

// options returns the VerifyOptions, trusting --console-ca when given.
func (v *verifyFlags) options() (ocloud.VerifyOptions, error) {
	opts := v.opts
	if v.consoleCA == "" {
		return opts, nil
	}
	ca, err := os.ReadFile(v.consoleCA)
	if err != nil {
		return opts, fmt.Errorf("reading --console-ca: %w", err)
	}
	if opts.Get, err = ocloud.HTTPProbeWithCA(ca); err != nil {
		return opts, fmt.Errorf("--console-ca: %w", err)
	}
	return opts, nil
}

// addO2Flags adds the flags that reach the O2 APIs from a command outside the
// o2 group.
func addO2Flags(f *pflag.FlagSet, o *o2Options, endpointUsage string) {
	f.StringVar(&o.endpoint, "o2-endpoint", "", endpointUsage)
	f.StringVar(&o.token, "o2-token", "", "token for the O2 endpoint (default: the one saved by o2 login)")
	f.StringVar(&o.caFile, "o2-ca", "", "PEM CA bundle to trust for the O2 endpoint")
	f.StringVar(&o.serverName, "o2-server-name", "", "TLS server name to verify when reaching the endpoint by IP, such as through a port-forward")
	f.StringVar(&o.cachePath, "o2-token-cache", defaultTokenCache(), "where o2 login saved the token")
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
