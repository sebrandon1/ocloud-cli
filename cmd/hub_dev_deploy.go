package cmd

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newHubDevDeployCommand(opts *options) *cobra.Command {
	var (
		image          string
		bundle         string
		namespace      string
		backupDir      string
		repo           string
		commit         string
		branch         string
		dryRun         bool
		rollback       bool
		status         bool
		build          bool
		smoke          bool
		rollbackOnFail bool
		force          bool
		noWait         bool
		timeout        time.Duration
		interval       time.Duration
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

--repo builds the bundle from an oran-o2ims checkout (make bundle), and with
--build also runs docker-build and docker-push for --image, so one command goes
from a branch to a running build. The commit and branch are recorded on the CSV
for --status. --smoke runs the same checks as ` + "`ocloud o2 smoke`" + ` after the
rollout (it needs an ` + "`ocloud o2 login`" + ` token), and --rollback-on-fail
restores the release when the rollout or that check fails. --status prints
what is running now, without changing anything.

This is not supported for production. A Subscription that manages the CSV
would revert the edit, so dev-deploy refuses unless --force. An existing
database also keeps its schema, so a branch that edits baseline migrations
needs a fresh one.`,
		Example: `  ocloud hub dev-deploy --status
  ocloud hub dev-deploy --repo ~/src/oran-o2ims --image quay.io/me/oran-o2ims:dev --build --smoke --rollback-on-fail
  ocloud hub dev-deploy --image quay.io/me/oran-o2ims:dev --bundle ./bundle
  ocloud hub dev-deploy --rollback --namespace oran-o2ims`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			if status {
				info, err := ocloud.DevDeployStatus(cmd.Context(), clients, namespace, backupDir)
				if err != nil {
					return err
				}
				for _, warning := range info.Warnings {
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", warning)
				}
				return printDevDeployStatus(cmd, info)
			}
			_, _ = fmt.Fprintln(cmd.ErrOrStderr(),
				"warning: dev-deploy replaces the installed operator CSV; not supported for production")
			logLine := func(line string) {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s %s\n", time.Now().Format(time.TimeOnly), line)
			}
			var results []ocloud.DevDeployResult
			if rollback {
				results, err = ocloud.DevRollback(cmd.Context(), clients, backupDir, namespace, dryRun)
			} else {
				deployOpts := ocloud.DevDeployOptions{
					Namespace:      namespace,
					Image:          image,
					BundleDir:      bundle,
					BackupDir:      backupDir,
					Commit:         commit,
					Branch:         branch,
					DryRun:         dryRun,
					Force:          force,
					NoWait:         noWait,
					Timeout:        timeout,
					Interval:       interval,
					Log:            logLine,
					RollbackOnFail: rollbackOnFail,
				}
				if repo != "" {
					if bundle != "" {
						return errors.New("--repo builds the bundle itself; do not also pass --bundle")
					}
					built, err := ocloud.BuildDevBundle(cmd.Context(), ocloud.DevBuildOptions{
						RepoDir: repo, Image: image, Build: build, Log: logLine,
					})
					if err != nil {
						return err
					}
					deployOpts.BundleDir = built.BundleDir
					if deployOpts.Commit == "" {
						deployOpts.Commit = built.Commit
					}
					if deployOpts.Branch == "" {
						deployOpts.Branch = built.Branch
					}
				} else if build {
					return errors.New("--build needs --repo")
				}
				if smoke {
					if noWait {
						return errors.New("--smoke needs a wait; drop --no-wait")
					}
					deployOpts.Verify = func(context.Context) error { return runDevDeploySmoke(cmd, opts) }
				}
				results, err = ocloud.DevDeploy(cmd.Context(), clients, deployOpts)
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
	cmd.Flags().BoolVar(&status, "status", false, "report what this hub runs and exit, changing nothing")
	cmd.Flags().StringVar(&repo, "repo", "", "an oran-o2ims checkout to build the bundle from with make bundle")
	cmd.Flags().BoolVar(&build, "build", false, "with --repo, also run docker-build and docker-push for --image")
	cmd.Flags().StringVar(&commit, "commit", "", "commit recorded on the CSV as the build's identity")
	cmd.Flags().StringVar(&branch, "branch", "", "branch recorded on the CSV as the build's identity")
	cmd.Flags().BoolVar(&smoke, "smoke", false, "run the o2 smoke checks after the rollout")
	cmd.Flags().BoolVar(&rollbackOnFail, "rollback-on-fail", false, "restore the release when the rollout or --smoke fails")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "server-side apply with --dry-run, writing nothing")
	cmd.Flags().BoolVar(&rollback, "rollback", false, "restore the saved CSV and CRDs and remove the supplemental RBAC")
	cmd.Flags().BoolVar(&force, "force", false, "proceed even when a Subscription manages the CSV")
	cmd.Flags().BoolVar(&noWait, "no-wait", false, "do not wait for the CSV and the deployments")
	cmd.Flags().DurationVar(&timeout, "timeout", 10*time.Minute, "how long to wait for the CSV and the deployments")
	cmd.Flags().DurationVar(&interval, "interval", 5*time.Second, "how often to poll while waiting")
	return cmd
}

// runDevDeploySmoke runs the same probes as `ocloud o2 smoke` for --smoke.
func runDevDeploySmoke(cmd *cobra.Command, opts *options) error {
	client, err := newO2Client(cmd.Context(), o2Options{
		endpoint: o2Endpoint, token: o2Token, cachePath: o2CachePath,
		caFile: o2CA, serverName: o2ServerName, hub: opts,
	})
	if err != nil {
		return fmt.Errorf("--smoke needs an O2 token, as `ocloud o2 login` saves: %w", err)
	}
	report := runSmoke(cmd.Context(), client, smokeServices(smokeAlarmsVersion(cmd, opts)), false)
	if err := printSmoke(cmd, report); err != nil {
		return err
	}
	if failed := smokeFailures(report); failed > 0 {
		return fmt.Errorf("%d of %d smoke checks failed", failed, len(report.Checks))
	}
	return nil
}

// printDevDeployStatus prints what the hub runs.
func printDevDeployStatus(cmd *cobra.Command, info *ocloud.DevDeployStatusInfo) error {
	out := cmd.OutOrStdout()
	switch outputFormat(cmd) {
	case cliout.FormatJSON:
		return cliout.PrintJSON(out, info)
	case cliout.FormatYAML:
		return yamlx.Print(out, info)
	}
	kind := "release"
	if info.Dev {
		kind = "dev build"
	}
	backup := fmt.Sprintf("%s (no release backup)", info.BackupDir)
	if info.BackupFound {
		backup = fmt.Sprintf("%s (release backup saved)", info.BackupDir)
	}
	rows := [][]string{
		{"csv", info.CSV},
		{"namespace", info.Namespace},
		{"build", kind},
		{"image", dash(info.Image)},
		{"digest", dash(info.Digest)},
		{"running digest", dash(info.RunningDigest)},
		{"branch", dash(info.Branch)},
		{"commit", dash(info.Commit)},
		{"deployed", dash(info.DeployedAt)},
		{"pods", fmt.Sprintf("%d/%d ready", info.PodsReady, info.PodsTotal)},
		{"backup", backup},
	}
	return cliout.PrintTable(out, []string{"FIELD", "VALUE"}, rows)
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
