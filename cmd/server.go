package cmd

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newServerCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "server",
		Short:   "Manage bare-metal servers (BareMetalHosts)",
		Example: `  ocloud server list --pool example-pool`,
	}
	cmd.AddCommand(
		newServerAddCommand(opts),
		newServerListCommand(opts),
		newServerShowCommand(opts),
		newServerInspectWaitCommand(opts),
		newServerRemoveCommand(opts),
		newServerImportCommand(opts),
		newServerOnboardCommand(opts),
		newServerBMCCommand(opts),
	)
	return cmd
}

func newServerAddCommand(opts *options) *cobra.Command {
	var (
		file   string
		names  []string
		dryRun bool
	)
	cmd := &cobra.Command{
		Use:   "add",
		Short: "Onboard servers from lab.yaml",
		Example: `  ocloud server add -f lab.yaml --dry-run
  ocloud server add -f lab.yaml`,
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
			results, err := ocloud.AddServers(cmd.Context(), clients, cfg, names, dryRun)
			if err != nil {
				return err
			}
			return printInfraResults(cmd, results)
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "path to the lab.yaml")
	cmd.Flags().StringArrayVar(&names, "name", nil, "only onboard this server (repeatable)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report what would change without changing the cluster")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

func newServerListCommand(opts *options) *cobra.Command {
	var pool string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List BareMetalHosts across namespaces",
		Example: `  ocloud server list
  ocloud server list --pool example-pool`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			servers, err := ocloud.ListServers(cmd.Context(), clients.Dyn, pool)
			if err != nil {
				return err
			}
			return printServers(cmd, servers)
		},
	}
	cmd.Flags().StringVar(&pool, "pool", "", "only servers in this ResourcePool")
	return cmd
}

func newServerShowCommand(opts *options) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:     "show [NAMESPACE/]NAME",
		Short:   "Show one BareMetalHost",
		Example: `  ocloud server show example-server-1`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			u, server, err := ocloud.GetServer(cmd.Context(), clients.Dyn, namespace, args[0])
			if err != nil {
				return err
			}
			switch outputFormat(cmd) {
			case cliout.FormatJSON:
				return cliout.PrintJSON(cmd.OutOrStdout(), u.Object)
			case cliout.FormatYAML:
				return yamlx.Print(cmd.OutOrStdout(), u.Object)
			default:
				return printServers(cmd, []ocloud.Server{server})
			}
		},
	}
	cmd.Flags().StringVar(&namespace, "namespace", "", "namespace of the BareMetalHost (searched if empty)")
	return cmd
}

func newServerInspectWaitCommand(opts *options) *cobra.Command {
	var (
		namespace string
		timeout   time.Duration
	)
	cmd := &cobra.Command{
		Use:     "inspect-wait [NAMESPACE/]NAME",
		Short:   "Wait until the BareMetalHost is available and inspected",
		Example: `  ocloud server inspect-wait example-server-1`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			_, current, err := ocloud.GetServer(cmd.Context(), clients.Dyn, namespace, args[0])
			if err != nil {
				return err
			}
			if namespace == "" {
				namespace = current.Namespace
			}
			server, err := ocloud.WaitForAvailable(cmd.Context(), clients.Dyn, namespace, args[0], timeout,
				func(s ocloud.Server) {
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "state: %s\n", dash(s.State))
				})
			if err != nil {
				return err
			}
			hw, err := ocloud.GetHardwareSummary(cmd.Context(), clients.Dyn, namespace, args[0])
			if err != nil {
				// The host is usable without the summary, so only warn.
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "warning: %v\n", err)
				return printServers(cmd, []ocloud.Server{server})
			}
			return printInspected(cmd, server, hw)
		},
	}
	cmd.Flags().StringVar(&namespace, "namespace", "", "namespace of the BareMetalHost (searched if empty)")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Minute, "how long to wait")
	return cmd
}

func newServerRemoveCommand(opts *options) *cobra.Command {
	var (
		file    string
		names   []string
		dryRun  bool
		confirm bool
	)
	cmd := &cobra.Command{
		Use:   "remove",
		Short: "Remove servers and their secrets",
		Example: `  ocloud server remove -f lab.yaml --dry-run
  ocloud server remove -f lab.yaml --confirm`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := ocloud.LoadLab(file)
			if err != nil {
				return err
			}
			if !dryRun && !confirm {
				return fmt.Errorf("refusing to remove servers without --confirm")
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			results, err := ocloud.RemoveServers(cmd.Context(), clients, cfg, names, dryRun)
			if err != nil {
				return err
			}
			return printInfraResults(cmd, results)
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "path to the lab.yaml")
	cmd.Flags().StringArrayVar(&names, "name", nil, "only remove this server (repeatable)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report what would be deleted without deleting")
	cmd.Flags().BoolVar(&confirm, "confirm", false, "confirm the removal")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

func newServerImportCommand(opts *options) *cobra.Command {
	var (
		from        string
		backup      string
		pool        string
		serverType  string
		insecureTLS bool
		dryRun      bool
	)
	cmd := &cobra.Command{
		Use:   "import",
		Short: "Onboard the nodes of an existing ClusterInstance",
		Long: `Onboard the nodes of a ClusterInstance as servers in a ResourcePool.

--from-clusterinstance reads the ClusterInstance on the hub. To reuse the hosts
of a GitOps ZTP spoke, use --from-backup instead: a server cannot be onboarded
while the spoke's BareMetalHost still holds its BMC, and ztp teardown deletes
the ClusterInstance along with it. Run ztp backup, ztp teardown and
ztp power-off first.`,
		Example: `  ocloud server import --from-clusterinstance cluster-a/my-cluster --pool example-pool
  ocloud server import --from-backup ./backup --pool example-pool`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			importOpts := ocloud.ImportOptions{
				Pool:        pool,
				ServerType:  serverType,
				InsecureTLS: insecureTLS,
				DryRun:      dryRun,
			}
			if backup == "" {
				namespace, name, ok := strings.Cut(from, "/")
				if !ok || namespace == "" || name == "" {
					return fmt.Errorf("--from-clusterinstance must be namespace/name, got %q", from)
				}
				importOpts.ClusterInstanceNamespace, importOpts.ClusterInstanceName = namespace, name
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			var results []ocloud.Result
			if backup != "" {
				results, err = ocloud.ImportFromBackup(cmd.Context(), clients, backup, importOpts)
			} else {
				results, err = ocloud.ImportFromClusterInstance(cmd.Context(), clients, importOpts)
			}
			if err != nil {
				return err
			}
			return printInfraResults(cmd, results)
		},
	}
	cmd.Flags().StringVar(&from, "from-clusterinstance", "", "ClusterInstance to import, as namespace/name")
	cmd.Flags().StringVar(&backup, "from-backup", "", "ztp backup directory to import, for a spoke that is torn down")
	cmd.Flags().StringVar(&pool, "pool", "", "target ResourcePool (also the namespace)")
	cmd.Flags().StringVar(&serverType, "server-type", "", "server-type label to set on the imported hosts")
	cmd.Flags().BoolVar(&insecureTLS, "bmc-insecure-tls", false, "disable BMC certificate verification")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report what would change without changing the cluster")
	cmd.MarkFlagsOneRequired("from-clusterinstance", "from-backup")
	cmd.MarkFlagsMutuallyExclusive("from-clusterinstance", "from-backup")
	_ = cmd.MarkFlagRequired("pool")
	return cmd
}

func printServers(cmd *cobra.Command, servers []ocloud.Server) error {
	out := cmd.OutOrStdout()
	switch outputFormat(cmd) {
	case cliout.FormatJSON:
		return cliout.PrintJSON(out, servers)
	case cliout.FormatYAML:
		return yamlx.Print(out, servers)
	}
	rows := make([][]string, 0, len(servers))
	for _, s := range servers {
		rows = append(rows, []string{
			s.Namespace, s.Name, dash(s.State), strconv.FormatBool(s.Online), strconv.FormatBool(s.PoweredOn),
			dash(s.Pool), dash(s.Type), dash(s.Error),
		})
	}
	if len(rows) == 0 {
		rows = append(rows, []string{"(none)", "-", "-", "-", "-", "-", "-", "-"})
	}
	return cliout.PrintTable(out, []string{"NAMESPACE", "NAME", "STATE", "ONLINE", "POWER", "POOL", "TYPE", "ERROR"}, rows)
}

// inspected is the structured output of `server inspect-wait`.
type inspected struct {
	Server   ocloud.Server          `json:"server" yaml:"server"`
	Hardware ocloud.HardwareSummary `json:"hardware" yaml:"hardware"`
}

func printInspected(cmd *cobra.Command, server ocloud.Server, hw ocloud.HardwareSummary) error {
	out := cmd.OutOrStdout()
	switch outputFormat(cmd) {
	case cliout.FormatJSON:
		return cliout.PrintJSON(out, inspected{Server: server, Hardware: hw})
	case cliout.FormatYAML:
		return yamlx.Print(out, inspected{Server: server, Hardware: hw})
	}
	if err := printServers(cmd, []ocloud.Server{server}); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "\nCPU: %s, %d threads\nRAM: %d GiB\n\n", dash(hw.CPUModel), hw.CPUThreads, hw.RAMGiB)
	disks := make([][]string, 0, len(hw.Disks))
	for _, d := range hw.Disks {
		disks = append(disks, []string{d.Name, dash(d.ByPath), strconv.FormatInt(d.SizeGiB, 10), strconv.FormatBool(d.Rotational), dash(d.Model)})
	}
	if err := cliout.PrintTable(out, []string{"DISK", "BY-PATH", "GIB", "ROTATIONAL", "MODEL"}, disks); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(out)
	nics := make([][]string, 0, len(hw.NICs))
	for _, n := range hw.NICs {
		nics = append(nics, []string{n.Name, n.MAC, dash(n.IP)})
	}
	return cliout.PrintTable(out, []string{"NIC", "MAC", "IP"}, nics)
}
