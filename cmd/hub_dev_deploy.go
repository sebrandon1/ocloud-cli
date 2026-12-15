package cmd

import (
	"fmt"
	"time"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newHubDevDeployCommand(opts *options) *cobra.Command {
	var (
		image     string
		bundle    string
		namespace string
		backupDir string
		dryRun    bool
		rollback  bool
		force     bool
		noWait    bool
		timeout   time.Duration
		interval  time.Duration
	)
	cmd := &cobra.Command{
		Use:   "dev-deploy",
		Short: "Run a custom operator image on an installed hub",
		Long: `Swap the installed O-Cloud Manager CSV for one built from a branch bundle,
running an image you pushed, without deleting the CRDs — so every
ProvisioningRequest, template and inventory object survives.

The installed CSV's name and labels are kept; the bundle's spec.install,
webhookdefinitions and relatedImages are used; the operator container's image
and IMAGE env point at --image, and the installed POSTGRES_IMAGE is kept so the
database pod is not restarted. The CRDs and the CSV are applied server-side
with --dry-run first, and applying anything that would stop serving a CRD
version, move its storage version, or change a deployment's immutable selector
is refused.

The permission entries the new CSV adds are granted with supplemental Roles
and bindings labelled ` + "`ocloud-dev-deploy=<csv>`" + `, because replacing the CSV
directly skips the InstallPlan that OLM would use to create them.

The installed CSV is found by package name, or by owning one of the bundle's
CRDs when a product build installed it under another name. The installed CSV
and CRDs are saved under --backup-dir, and --rollback restores them and
removes the supplemental RBAC. A second dev-deploy keeps the first one's
backup of the release.

This is not supported for production. A Subscription that manages the CSV
would revert the edit, so dev-deploy refuses unless --force. An existing
database also keeps its schema, so a branch that edits baseline migrations
needs a fresh one.`,
		Example: `  ocloud hub dev-deploy --image quay.io/me/oran-o2ims:dev --bundle ./bundle --dry-run
  ocloud hub dev-deploy --image quay.io/me/oran-o2ims:dev --bundle ./bundle
  ocloud hub dev-deploy --rollback --namespace oran-o2ims`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintln(cmd.ErrOrStderr(),
				"warning: dev-deploy replaces the installed operator CSV; not supported for production")
			var results []ocloud.DevDeployResult
			if rollback {
				results, err = ocloud.DevRollback(cmd.Context(), clients, backupDir, namespace, dryRun)
			} else {
				results, err = ocloud.DevDeploy(cmd.Context(), clients, ocloud.DevDeployOptions{
					Namespace: namespace,
					Image:     image,
					BundleDir: bundle,
					BackupDir: backupDir,
					DryRun:    dryRun,
					Force:     force,
					NoWait:    noWait,
					Timeout:   timeout,
					Interval:  interval,
					Log: func(line string) {
						_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s %s\n", time.Now().Format(time.TimeOnly), line)
					},
				})
			}
			if printErr := printDevDeployResults(cmd, results); printErr != nil {
				return printErr
			}
			return err
		},
	}
	cmd.Flags().StringVar(&image, "image", "", "operator image to run, such as quay.io/me/oran-o2ims:dev")
	cmd.Flags().StringVar(&bundle, "bundle", "", "directory of the branch build's bundle manifests")
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the installed CSV (found from the bundle when empty)")
	cmd.Flags().StringVar(&backupDir, "backup-dir", ocloud.DefaultDevBackupDir(), "where the installed CSV and CRDs are saved")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "server-side apply with --dry-run, writing nothing")
	cmd.Flags().BoolVar(&rollback, "rollback", false, "restore the saved CSV and CRDs and remove the supplemental RBAC")
	cmd.Flags().BoolVar(&force, "force", false, "proceed even when a Subscription manages the CSV")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "do not wait for the CSV and the deployments")
	cmd.Flags().DurationVar(&timeout, "timeout", 10*time.Minute, "how long to wait for the CSV and the deployments")
	cmd.Flags().DurationVar(&interval, "interval", 5*time.Second, "how often to poll while waiting")
	return cmd
}

// printDevDeployResults lists each step of a dev deployment.
func printDevDeployResults(cmd *cobra.Command, results []ocloud.DevDeployResult) error {
	out := cmd.OutOrStdout()
	switch outputFormat(cmd) {
	case cliout.FormatJSON:
		return cliout.PrintJSON(out, results)
	case cliout.FormatYAML:
		return yamlx.Print(out, results)
	}
	rows := make([][]string, 0, len(results))
	for _, r := range results {
		rows = append(rows, []string{r.Step, dash(r.Detail)})
	}
	if len(rows) == 0 {
		rows = append(rows, []string{"-", "(none)"})
	}
	return cliout.PrintTable(out, []string{"STEP", "DETAIL"}, rows)
}
