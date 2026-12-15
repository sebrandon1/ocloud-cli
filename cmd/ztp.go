package cmd

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
	"github.com/sebrandon1/ocloud-cli/internal/redfish"
)

func newZTPCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "ztp",
		Short:   "Free hosts held by a GitOps ZTP spoke, and undo it",
		Example: `  ocloud ztp backup <cluster> --out ./backup`,
	}
	cmd.AddCommand(
		newZTPBackupCommand(opts),
		newZTPTeardownCommand(opts),
		newZTPPowerOffCommand(opts),
		newZTPRestoreCommand(opts),
	)
	return cmd
}

// ztpAppFlags adds the Argo CD application selection flags.
func ztpAppFlags(cmd *cobra.Command, apps *[]string, namespace *string) {
	cmd.Flags().StringArrayVar(apps, "argo-app", nil, "Argo CD Application whose sync to change (repeatable; default: the ones managing the ClusterInstance)")
	cmd.Flags().StringVar(namespace, "argo-namespace", ocloud.DefaultArgoNamespace, "namespace of the Argo CD Applications")
}

func newZTPBackupCommand(opts *options) *cobra.Command {
	var (
		outDir string
		apps   []string
		argoNS string
	)
	cmd := &cobra.Command{
		Use:   "backup CLUSTER",
		Short: "Save what a ZTP spoke needs to be rebuilt or powered off (mode 700 dir, mode 600 files)",
		Long: `Save the ClusterInstance, its pull and BMC credential Secrets, its
BareMetalHosts, the ManagedCluster and the Argo CD Applications that manage it.

The backup holds credentials, so it is written to a directory at mode 700 with
files at mode 600. Keep it out of git. --out must not already hold YAML files.

The command fails when a node's BMC address or credentials could not be saved,
because the backup could not power the host off or import it again. The files
read so far are still written. A missing pull secret, ManagedCluster or
Application is only a note.`,
		Example: `  ocloud ztp backup <cluster> --out ./backup`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if outDir == "" {
				return fmt.Errorf("--out is required")
			}
			// LoadBackup reads every YAML file, so leftovers from an earlier run
			// would be taken as part of this one.
			old, err := filepath.Glob(filepath.Join(outDir, "*.yaml"))
			if err != nil {
				return fmt.Errorf("--out %s: %w", outDir, err)
			}
			if len(old) > 0 {
				return fmt.Errorf("--out %s already holds %d YAML file(s); use a new or empty directory", outDir, len(old))
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			objs, notes, err := ocloud.BackupZTP(cmd.Context(), clients, args[0], argoNS, apps)
			for _, n := range notes {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "note: %s\n", n)
			}
			if err != nil {
				return err
			}
			if err := writeObjects(outDir, objs, true); err != nil {
				return err
			}
			hadApps := false
			for _, o := range objs {
				hadApps = hadApps || o.GetKind() == "Application"
			}
			if !hadApps {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(),
					"note: no Argo CD Application in %s manages ClusterInstance %s/%s; pass --argo-app\n",
					argoNS, args[0], args[0])
			}
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "wrote %d objects to %s\n", len(objs), outDir)
			if _, err := (&ocloud.Backup{Objects: objs}).BMCTargets(args[0]); err != nil {
				return fmt.Errorf("the backup is incomplete, do not tear down: %w", err)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&outDir, "out", "", "directory to write the backup to")
	ztpAppFlags(cmd, &apps, &argoNS)
	return cmd
}

func newZTPTeardownCommand(opts *options) *cobra.Command {
	var (
		confirm bool
		apps    []string
		topts   ocloud.TeardownOptions
	)
	cmd := &cobra.Command{
		Use:   "teardown CLUSTER",
		Short: "Turn off Argo CD sync, then delete the ClusterInstance and ManagedCluster",
		Long: `Turn off auto-sync on the Argo CD Applications that manage the cluster, so
git does not rebuild it, and delete the ClusterInstance and ManagedCluster.

This destroys the cluster, so it needs --confirm. --dry-run shows the plan.

When no Application is found for the ClusterInstance, teardown stops before
changing anything. Name it with --argo-app or --argo-namespace, or pass
--no-argo for a cluster GitOps does not manage.

After teardown the Argo CD Application shows OutOfSync. That is expected; do
not sync it.

The old nodes keep running. If a new cluster reuses their DNS names, power
the old hosts off with ` + "`ztp power-off`" + `, or the new cluster's API is
reached through the old load balancer.

Nothing is forced: the finalizers do the cleanup in their own order.`,
		Example: `  ocloud ztp teardown <cluster> --dry-run
  ocloud ztp teardown <cluster> --confirm`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !topts.DryRun && !confirm {
				return fmt.Errorf("refusing to tear down cluster %s without --confirm", args[0])
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			topts.Apps = apps
			results, err := ocloud.TeardownZTP(cmd.Context(), clients, args[0], topts, func(line string) {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s %s\n", time.Now().Format(time.TimeOnly), line)
			})
			if err != nil && len(results) == 0 {
				return err
			}
			if perr := printInfraResults(cmd, results); perr != nil && err == nil {
				err = perr
			}
			return err
		},
	}
	f := cmd.Flags()
	f.BoolVar(&confirm, "confirm", false, "confirm tearing down the cluster")
	f.BoolVar(&topts.NoArgo, "no-argo", false, "delete although no Argo CD Application manages the cluster")
	f.BoolVar(&topts.DryRun, "dry-run", false, "show the plan without changing anything")
	f.BoolVar(&topts.Wait, "wait", false, "wait until the BareMetalHosts, ManagedCluster and namespace are gone")
	f.DurationVar(&topts.Interval, "interval", 10*time.Second, "how often --wait polls")
	f.DurationVar(&topts.Timeout, "timeout", 30*time.Minute, "how long --wait waits")
	ztpAppFlags(cmd, &apps, &topts.ArgoNamespace)
	return cmd
}

func newZTPPowerOffCommand(_ *options) *cobra.Command {
	var (
		backup      string
		confirm     bool
		dryRun      bool
		insecureTLS bool
	)
	cmd := &cobra.Command{
		Use:   "power-off CLUSTER --backup DIR",
		Short: "Force-power-off the hosts a ZTP spoke ran on, through their BMCs",
		Long: `Power off the hosts of the cluster in a backup (ztp backup). Only the BMCs of
those nodes are touched: a shared endpoint such as sushy-tools may serve other
clusters' machines too.

Deleting the ClusterInstance leaves the old nodes running, and they keep
holding the old API and ingress VIPs. Power them off before reusing their DNS
names.

This powers machines off, so it needs --confirm. Dry-run with --dry-run.`,
		Example: `  ocloud ztp power-off <cluster> --backup ./backup --dry-run
  ocloud ztp power-off <cluster> --backup ./backup --confirm`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !dryRun && !confirm {
				return fmt.Errorf("refusing to power off the hosts of %s without --confirm", args[0])
			}
			b, err := ocloud.LoadBackup(backup)
			if err != nil {
				return err
			}
			if ci, err := b.ClusterInstance(args[0]); err == nil {
				if err := ocloud.CheckNotProvisioned(ci); err != nil {
					return err
				}
			}
			targets, err := b.BMCTargets(args[0])
			if err != nil {
				return err
			}
			connect := func(t ocloud.BMCTarget) (ocloud.Power, error) {
				return redfish.New(t.Address, t.Username, t.Password, insecureTLS)
			}
			results, err := ocloud.PowerOff(cmd.Context(), targets, connect, dryRun)
			if perr := printInfraResults(cmd, results); perr != nil && err == nil {
				err = perr
			}
			return err
		},
	}
	cmd.Flags().StringVar(&backup, "backup", "", "directory written by ztp backup (required)")
	cmd.Flags().BoolVar(&confirm, "confirm", false, "confirm powering the hosts off")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report what would be powered off")
	cmd.Flags().BoolVar(&insecureTLS, "bmc-insecure-tls", false, "disable BMC certificate verification")
	_ = cmd.MarkFlagRequired("backup")
	return cmd
}

func newZTPRestoreCommand(opts *options) *cobra.Command {
	var (
		backup    string
		apps      []string
		automated bool
		dryRun    bool
	)
	cmd := &cobra.Command{
		Use:   "restore CLUSTER --backup DIR",
		Short: "Re-enable Argo CD sync so git rebuilds the ZTP spoke",
		Long: `Put back the sync policy each Argo CD Application had when ` + "`ztp backup`" + ` ran.

If the backup was taken after sync was already off, the Applications carry no
policy; --automated restores automated sync with prune and self-heal instead.`,
		Example: `  ocloud ztp restore <cluster> --backup ./backup
  ocloud ztp restore <cluster> --backup ./backup --dry-run`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			b, err := ocloud.LoadBackup(backup)
			if err != nil {
				return err
			}
			if _, err := b.ClusterInstance(args[0]); err != nil {
				return err
			}
			var fallback map[string]any
			if automated {
				fallback = map[string]any{"automated": map[string]any{"prune": true, "selfHeal": true}}
			}
			results, err := ocloud.RestoreSync(cmd.Context(), clients.Dyn, b, apps, fallback, dryRun)
			if perr := printInfraResults(cmd, results); perr != nil && err == nil {
				err = perr
			}
			return err
		},
	}
	cmd.Flags().StringVar(&backup, "backup", "", "directory written by ztp backup (required)")
	cmd.Flags().StringArrayVar(&apps, "argo-app", nil, "only this Argo CD Application (repeatable)")
	cmd.Flags().BoolVar(&automated, "automated", false, "restore automated sync with prune and self-heal when the backup has no policy")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report what would be restored")
	_ = cmd.MarkFlagRequired("backup")
	return cmd
}
