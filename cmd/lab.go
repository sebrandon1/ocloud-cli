package cmd

import (
	"fmt"
	"strings"
	"time"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

// spokeDynamic builds the spoke client; tests replace it.
var spokeDynamic = func(cfg *rest.Config) (dynamic.Interface, error) { return dynamic.NewForConfig(cfg) }

func newLabCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "lab",
		Short: "Helpers for lab clusters that reuse multi-node DNS records (lab-only)",
		Long: `These commands work around lab DNS that was written for a multi-node install.
The clean fix is proper DNS records for the SNO; these are lab-only helpers.`,
		Example: `  ocloud lab dns-check --cluster example-sno --domain example.com`,
	}
	cmd.AddCommand(newLabDNSCheckCommand(opts), newLabExtraIPsCommand(opts))
	return cmd
}

func newLabDNSCheckCommand(_ *options) *cobra.Command {
	var (
		cluster string
		domain  string
		nodeIP  string
	)
	cmd := &cobra.Command{
		Use:   "dns-check",
		Short: "Check what api, api-int and the console name resolve to",
		Long: `Resolve api.<cluster>.<domain>, api-int.<cluster>.<domain> and
console-openshift-console.apps.<cluster>.<domain>.

With --node-ip (an SNO), each must resolve to the node: an SNO has no VIPs,
so a record still pointing at an old install sends clients to the wrong
cluster. The certificate served on the name is also compared with the node's,
which catches an old load balancer still holding the VIP.

Without --node-ip (multi-node), VIPs are expected and any answer is accepted.`,
		Example: `  ocloud lab dns-check --cluster example-sno --domain example.com
  ocloud lab dns-check --cluster example-sno --domain example.com --node-ip 192.0.2.10`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cluster == "" || domain == "" {
				return fmt.Errorf("--cluster and --domain are required")
			}
			ctx := cmd.Context()
			checks := ocloud.DNSCheck(ctx, cluster, domain, nodeIP, nil)
			return printChecks(cmd, checks)
		},
	}
	cmd.Flags().StringVar(&cluster, "cluster", "", "cluster name")
	cmd.Flags().StringVar(&domain, "domain", "", "base domain, such as example.com")
	cmd.Flags().StringVar(&nodeIP, "node-ip", "", "the SNO's node IP, to require the names to point at it")
	return cmd
}

func newLabExtraIPsCommand(opts *options) *cobra.Command {
	var (
		cluster  string
		ips      string
		day0     bool
		apply    bool
		wait     bool
		serverIP string
		timeout  time.Duration
	)
	cmd := &cobra.Command{
		Use:   "extra-ips",
		Short: "Render or apply the MachineConfig that re-adds extra addresses on br-ex",
		Long: `OVN-Kubernetes moves only the primary address to br-ex after install, so
extra addresses in the node network config are dropped. This renders a master
MachineConfig with a oneshot unit, ordered after ovs-configuration.service,
that re-adds each address as a /32 on br-ex and ARPs for it.

  (default)  print the MachineConfig
  --day0     print a ConfigMap for the ClusterTemplate's extraManifestsRefs (no reboot)
  --apply    create it on the spoke and wait for the master pool (one reboot)

--apply reads the spoke's admin kubeconfig from the hub, whose server is the
API DNS name. When that name or its VIP is what is broken, pass --server-ip
with the node's address: the server is rewritten to https://<ip>:6443 and
tls-server-name keeps the certificate checked against the DNS name, the same
rewrite as "ocloud spoke kubeconfig --server-ip" does.

This is a lab workaround; the clean fix is proper DNS records.`,
		Example: `  ocloud lab extra-ips --cluster example-sno --ips 192.0.2.10,192.0.2.11
  ocloud lab extra-ips --cluster example-sno --ips 192.0.2.10 --day0`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cluster == "" || ips == "" {
				return fmt.Errorf("--cluster and --ips are required")
			}
			mc, err := ocloud.ExtraIPMachineConfig(cluster, strings.Split(ips, ","))
			if err != nil {
				return err
			}
			if day0 {
				cm, err := ocloud.ExtraManifestConfigMap(cluster, mc)
				if err != nil {
					return err
				}
				if outputFormat(cmd) == cliout.FormatJSON {
					return cliout.PrintJSON(cmd.OutOrStdout(), cm.Object)
				}
				return yamlx.Print(cmd.OutOrStdout(), cm.Object)
			}
			if !apply {
				if outputFormat(cmd) == cliout.FormatJSON {
					return cliout.PrintJSON(cmd.OutOrStdout(), mc.Object)
				}
				return yamlx.Print(cmd.OutOrStdout(), mc.Object)
			}
			hub, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			data, err := ocloud.SpokeKubeconfig(cmd.Context(), hub.Kube, cluster)
			if err != nil {
				return err
			}
			if serverIP != "" {
				if data, err = ocloud.RewriteServer(data, serverIP); err != nil {
					return err
				}
			}
			cfg, err := clientcmd.RESTConfigFromKubeConfig(data)
			if err != nil {
				return fmt.Errorf("reading the spoke kubeconfig: %w", err)
			}
			kube.Traced(cfg)
			spoke, err := spokeDynamic(cfg)
			if err != nil {
				return err
			}
			res, err := ocloud.ApplyExtraIPs(cmd.Context(), spoke, mc, wait, 10*time.Second, timeout,
				func(line string) {
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s %s\n", time.Now().Format(time.TimeOnly), line)
				})
			if perr := printInfraResults(cmd, []ocloud.Result{res}); perr != nil && err == nil {
				err = perr
			}
			return err
		},
	}
	f := cmd.Flags()
	f.StringVar(&cluster, "cluster", "", "cluster name")
	f.StringVar(&ips, "ips", "", "extra addresses, comma-separated")
	f.BoolVar(&day0, "day0", false, "print a ConfigMap for extraManifestsRefs instead of the MachineConfig")
	f.BoolVar(&apply, "apply", false, "create the MachineConfig on the spoke")
	f.StringVar(&serverIP, "server-ip", "",
		"with --apply, reach the spoke at this node IP instead of its API DNS name (keeps tls-server-name)")
	f.BoolVar(&wait, "wait", false, "with --apply, wait for the master MachineConfigPool")
	f.DurationVar(&timeout, "timeout", time.Hour, "how long --wait waits")
	return cmd
}
