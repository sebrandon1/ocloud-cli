package cmd

import (
	"errors"
	"fmt"
	"time"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

// condition names the day-2 commands watch.
const (
	conditionRendered  = "ClusterInstanceRendered"
	conditionUpgrade   = "UpgradeCompleted"
	conditionProvision = "Provisioned"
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

func newProvisionUpdateCommand(opts *options) *cobra.Command {
	var (
		file    string
		dryRun  bool
		watch   bool
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "update UUID -f FILE",
		Short: "Change a request's templateParameters",
		Long: `Merge the given templateParameters into the request's (maps merge, lists and
scalars replace, null removes a key), show what changes, warn about changes
the operator refuses after install (the cluster instance parameters), and
check the result against the template's schema before patching. --dry-run does
all but the patch.

--watch waits for the operator to re-render the ClusterInstance.`,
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
			ctx := cmd.Context()
			before := time.Now().Add(-time.Second)
			diff, warnings, action, err := ocloud.UpdateProvision(ctx, clients.Dyn, args[0], params, dryRun)
			printDiff(cmd, diff)
			for _, w := range warnings {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", w)
			}
			if err != nil {
				return err
			}
			result := day2Result{ProvisioningRequest: args[0], Action: action, Changes: diff, Warnings: warnings}
			return finishDay2(cmd, clients, result, watch, conditionRendered, before, timeout)
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "values file with the new templateParameters")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "print the diff without changing anything")
	cmd.Flags().BoolVar(&watch, "watch", false, "wait for the operator to re-render the ClusterInstance")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Minute, "how long --watch waits")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

func newProvisionUpgradeCommand(opts *options) *cobra.Command {
	var (
		version string
		dryRun  bool
		watch   bool
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "upgrade UUID --template-version VERSION",
		Short: "Move a request to a newer ClusterTemplate version",
		Long: `Move spec.templateVersion to another ClusterTemplate version, such as one
for a newer OpenShift release. The target template must exist and be
validated.

--watch waits for the UpgradeCompleted condition.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			before := time.Now().Add(-time.Second)
			diff, action, err := ocloud.UpgradeProvision(ctx, clients.Dyn, args[0], version, dryRun)
			printDiff(cmd, diff)
			if err != nil {
				return err
			}
			result := day2Result{ProvisioningRequest: args[0], Action: action, Changes: diff}
			return finishDay2(cmd, clients, result, watch, conditionUpgrade, before, timeout)
		},
	}
	cmd.Flags().StringVar(&version, "template-version", "", "ClusterTemplate version to move to")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "print the diff without changing anything")
	cmd.Flags().BoolVar(&watch, "watch", false, "wait for the UpgradeCompleted condition")
	cmd.Flags().DurationVar(&timeout, "timeout", 2*time.Hour, "how long --watch waits")
	_ = cmd.MarkFlagRequired("template-version")
	return cmd
}

func newProvisionHardwareProfileCommand(opts *options) *cobra.Command {
	var (
		group   string
		profile string
		dryRun  bool
		watch   bool
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "hwprofile-change UUID --node-group GROUP --hwprofile PROFILE",
		Short: "Change the hardware profile of a node group",
		Long: `Set spec.hwProfile on every AllocatedNode of the group. The HardwareProfile
must exist. --dry-run prints the diff and writes nothing.

--watch waits for each changed node's Provisioned condition to be reported
again after the change, which is when the hardware manager has applied the
new BIOS settings and firmware.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			before := time.Now().Add(-time.Second)
			diff, nodes, action, err := ocloud.ChangeHardwareProfile(ctx, clients, args[0], group, profile, dryRun)
			printDiff(cmd, diff)
			if err != nil {
				return err
			}
			result := day2Result{ProvisioningRequest: args[0], Action: action, Changes: diff}
			if !watch || dryRun || action != "updated" {
				printDay2Action(cmd, action)
				return reportDay2(cmd, result, nil)
			}
			for _, n := range nodes {
				if _, err := ocloud.WaitCondition(ctx, ocloud.NodeGetter(clients.Dyn, n.Namespace, n.Name),
					"AllocatedNode "+n.Name, conditionProvision, before, 10*time.Second, timeout, day2Reporter(cmd)); err != nil {
					return reportDay2(cmd, result, err)
				}
			}
			result.Watched = true
			printDay2Action(cmd, action)
			return reportDay2(cmd, result, nil)
		},
	}
	f := cmd.Flags()
	f.StringVar(&group, "node-group", "", "node group to change, such as controller or worker")
	f.StringVar(&profile, "hwprofile", "", "HardwareProfile to apply")
	f.BoolVar(&dryRun, "dry-run", false, "print the diff without changing anything")
	f.BoolVar(&watch, "watch", false, "wait for each node's Provisioned condition to be reported again")
	f.DurationVar(&timeout, "timeout", time.Hour, "how long --watch waits")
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

func finishDay2(cmd *cobra.Command, clients *kube.Clients, r day2Result, watch bool, condType string, before time.Time, timeout time.Duration) error {
	printDay2Action(cmd, r.Action)
	if !watch || r.Action != "updated" {
		return reportDay2(cmd, r, nil)
	}
	id := r.ProvisioningRequest
	if _, err := ocloud.WaitCondition(cmd.Context(), ocloud.ProvisionGetter(clients.Dyn, id), "ProvisioningRequest "+id,
		condType, before, 10*time.Second, timeout, day2Reporter(cmd)); err != nil {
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
