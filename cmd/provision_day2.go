package cmd

import (
	"errors"
	"fmt"
	"time"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

// loadTemplateParameters reads only templateParameters from a values file.
func loadTemplateParameters(path string) (map[string]any, error) {
	var v struct {
		TemplateParameters map[string]any `yaml:"templateParameters"`
	}
	if err := yamlx.LoadFile(path, &v); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if len(v.TemplateParameters) == 0 {
		return nil, fmt.Errorf("%s: templateParameters is required", path)
	}
	return v.TemplateParameters, nil
}

func newProvisionUpdateCommand(opts *options, cliVersion string) *cobra.Command {
	var (
		file           string
		dryRun         bool
		watch          bool
		timeout        time.Duration
		checkpointDir  string
		checkpointNote string
	)
	cmd := &cobra.Command{
		Use:   "update UUID -f FILE",
		Short: "Change a request's templateParameters",
		Long: `Merge the given templateParameters into the request's (maps merge, lists and
scalars replace, null removes a key), show what changes, warn about changes
the operator refuses after install (the cluster instance parameters), and
check the result against the template's schema before patching. --dry-run does
all but the patch.

--watch waits until O-Cloud Manager has seen the change and reports the
request fulfilled, and fails if it reports it failed.`,
		Example: `  ocloud provision update <uuid> -f params.yaml --dry-run
  ocloud provision update <uuid> -f params.yaml`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			params, err := loadTemplateParameters(file)
			if err != nil {
				return err
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ocmVersion := ""
			if !dryRun {
				ocmVersion = detectedOCMVersion(cmd.Context(), clients.Dyn)
			}
			diff, warnings, action, err := ocloud.UpdateProvision(cmd.Context(), clients.Dyn, args[0], params, dryRun, ocloud.CheckpointOptions{
				Enabled:    true,
				Dir:        checkpointDir,
				Operation:  "update",
				Note:       checkpointNote,
				CLIVersion: cliVersion,
				OCMVersion: ocmVersion,
			})
			printDiff(cmd, diff)
			printWarnings(cmd, warnings)
			if err != nil {
				return err
			}
			result := day2Result{ProvisioningRequest: args[0], Action: action, Changes: diff, Warnings: warnings}
			return finishDay2(cmd, clients, result, watch, nil, timeout)
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "values file with the new templateParameters")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "print the diff without changing anything")
	cmd.Flags().BoolVar(&watch, "watch", false, "wait until the request is fulfilled or failed")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Minute, "how long --watch waits")
	cmd.Flags().StringVar(&checkpointDir, "checkpoint-dir", "", "checkpoint directory (default .ocloud/checkpoints)")
	cmd.Flags().StringVar(&checkpointNote, "checkpoint-note", "", "note recorded in the automatic checkpoint")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

func newProvisionUpgradeCommand(opts *options, cliVersion string) *cobra.Command {
	var (
		version        string
		dryRun         bool
		watch          bool
		timeout        time.Duration
		checkpointDir  string
		checkpointNote string
	)
	cmd := &cobra.Command{
		Use:   "upgrade UUID --template-version VERSION",
		Short: "Move a request to a newer ClusterTemplate version",
		Long: `Move spec.templateVersion to another ClusterTemplate version, such as one
for a newer OpenShift release. The target template must exist and be
validated. O-Cloud Manager upgrades only when the template's release is higher
than the cluster's version, and then needs upgradeDefaults on the template or
upgradeParameters on the request; the command refuses a move without them and
warns when one upgrades nothing.

--watch waits until O-Cloud Manager has seen the change and reports the
request fulfilled, which for an upgrade is after it completes, and fails if it
reports it failed, such as on a precondition check.`,
		Example: `  ocloud provision upgrade <uuid> --template-version v4-22-2
  ocloud provision upgrade <uuid> --template-version v4-22-2 --dry-run`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			profile := hubProfile(cmd.Context(), cmd, clients.Dyn)
			diff, warnings, action, err := ocloud.UpgradeProvision(cmd.Context(), clients.Dyn,
				profile, args[0], version, dryRun, ocloud.CheckpointOptions{
					Enabled:    true,
					Dir:        checkpointDir,
					Operation:  "upgrade",
					Note:       checkpointNote,
					CLIVersion: cliVersion,
					OCMVersion: profile.Release,
				})
			printDiff(cmd, diff)
			printWarnings(cmd, warnings)
			if err != nil {
				return err
			}
			result := day2Result{ProvisioningRequest: args[0], Action: action, Changes: diff, Warnings: warnings}
			return finishDay2(cmd, clients, result, watch, nil, timeout)
		},
	}
	cmd.Flags().StringVar(&version, "template-version", "", "ClusterTemplate version to move to")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "print the diff without changing anything")
	cmd.Flags().BoolVar(&watch, "watch", false, "wait until the request is fulfilled or failed")
	cmd.Flags().DurationVar(&timeout, "timeout", 2*time.Hour, "how long --watch waits")
	cmd.Flags().StringVar(&checkpointDir, "checkpoint-dir", "", "checkpoint directory (default .ocloud/checkpoints)")
	cmd.Flags().StringVar(&checkpointNote, "checkpoint-note", "", "note recorded in the automatic checkpoint")
	_ = cmd.MarkFlagRequired("template-version")
	return cmd
}

func newProvisionHardwareProfileCommand(opts *options, cliVersion string) *cobra.Command {
	var (
		group          string
		profile        string
		dryRun         bool
		watch          bool
		timeout        time.Duration
		checkpointDir  string
		checkpointNote string
	)
	cmd := &cobra.Command{
		Use:   "hwprofile-change UUID --node-group GROUP --hwprofile PROFILE",
		Short: "Change the hardware profile of a node group",
		Long: `Set the group's hwProfile in the request's
templateParameters.hwMgmtParameters.nodeGroupData, keeping everything else.
O-Cloud Manager then applies the profile's BIOS settings and firmware, which
reboots the nodes. The HardwareProfile must exist, and the result must match
the template's schema. --dry-run prints the diff and writes nothing.

--watch waits until O-Cloud Manager has seen the change, reports the hardware
configured and the request fulfilled, and fails if it reports it failed.`,
		Example: `  ocloud provision hwprofile-change <uuid> --node-group controller --hwprofile example-sno --dry-run`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ocmVersion := ""
			if !dryRun {
				ocmVersion = detectedOCMVersion(cmd.Context(), clients.Dyn)
			}
			diff, warnings, action, err := ocloud.ChangeHardwareProfile(cmd.Context(), clients.Dyn, args[0], group, profile, dryRun, ocloud.CheckpointOptions{
				Enabled:    true,
				Dir:        checkpointDir,
				Operation:  "hwprofile-change",
				Note:       checkpointNote,
				CLIVersion: cliVersion,
				OCMVersion: ocmVersion,
			})
			printDiff(cmd, diff)
			printWarnings(cmd, warnings)
			if err != nil {
				return err
			}
			result := day2Result{ProvisioningRequest: args[0], Action: action, Changes: diff, Warnings: warnings}
			return finishDay2(cmd, clients, result, watch, ocloud.HardwareConfigured, timeout)
		},
	}
	f := cmd.Flags()
	f.StringVar(&group, "node-group", "", "node group to change, such as controller or worker")
	f.StringVar(&profile, "hwprofile", "", "HardwareProfile to apply")
	f.BoolVar(&dryRun, "dry-run", false, "print the diff without changing anything")
	f.BoolVar(&watch, "watch", false, "wait until the hardware is configured and the request fulfilled")
	f.DurationVar(&timeout, "timeout", time.Hour, "how long --watch waits")
	f.StringVar(&checkpointDir, "checkpoint-dir", "", "checkpoint directory (default .ocloud/checkpoints)")
	f.StringVar(&checkpointNote, "checkpoint-note", "", "note recorded in the automatic checkpoint")
	_ = cmd.MarkFlagRequired("node-group")
	_ = cmd.MarkFlagRequired("hwprofile")
	return cmd
}

// day2Result is what a day-2 command reports under --output.
type day2Result struct {
	ProvisioningRequest string   `json:"provisioningRequest" yaml:"provisioningRequest"`
	Action              string   `json:"action" yaml:"action"`
	Changes             []string `json:"changes,omitempty" yaml:"changes,omitempty"`
	Warnings            []string `json:"warnings,omitempty" yaml:"warnings,omitempty"`
	Watched             bool     `json:"watched" yaml:"watched"`
}

// reportDay2 writes the document --output asks for, keeping waitErr: the
// change has been made even when the wait for it failed.
func reportDay2(cmd *cobra.Command, r day2Result, waitErr error) error {
	_, err := printStructured(cmd, r)
	return errors.Join(waitErr, err)
}

// printDiff prints the diff of the human report; --output carries it in the
// document instead.
func printDiff(cmd *cobra.Command, diff []string) {
	if outputFormat(cmd) != cliout.FormatTable {
		return
	}
	for _, line := range diff {
		_, _ = fmt.Fprintln(cmd.OutOrStdout(), line)
	}
}

func printWarnings(cmd *cobra.Command, warnings []string) {
	for _, w := range warnings {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", w)
	}
}

func finishDay2(cmd *cobra.Command, clients *kube.Clients, r day2Result, watch bool, done func(*unstructured.Unstructured) bool, timeout time.Duration) error {
	printDay2Action(cmd, r.Action)
	if !watch || r.Action != "updated" {
		return reportDay2(cmd, r, nil)
	}
	id := r.ProvisioningRequest
	if err := ocloud.WaitRequest(cmd.Context(), ocloud.ProvisionGetter(clients.Dyn, id), "ProvisioningRequest "+id,
		done, 10*time.Second, timeout, day2Reporter(cmd)); err != nil {
		return reportDay2(cmd, r, err)
	}
	r.Watched = true
	printDay2Action(cmd, "watched")
	return reportDay2(cmd, r, nil)
}

func printDay2Action(cmd *cobra.Command, action string) {
	if action != "" {
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), action)
	}
}

func day2Reporter(cmd *cobra.Command) func(string) {
	return func(line string) {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s %s\n", time.Now().Format(time.TimeOnly), line)
	}
}
