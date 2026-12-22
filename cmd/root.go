// Package cmd implements the ocloud command line.
package cmd

import (
	"errors"
	"fmt"
	"runtime/debug"
	"strings"
	"time"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/cobrautil"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/trace"
)

// options holds the flags shared by every command.
type options struct {
	output      string
	kubeconfig  string
	kubeContext string
	caFile      string
	verbose     bool

	allHubs     bool
	hubNames    []string
	hubSelector string
	fleetFile   string
	maxParallel int
	hubTimeout  time.Duration
}

// NewRootCommand builds the command tree. It's a constructor, not a global,
// so tests get fresh flag state.
func NewRootCommand(version string) *cobra.Command {
	root, _ := newRootCommand(version)
	return root
}

func newRootCommand(version string) (*cobra.Command, *options) {
	opts := &options{}
	root := &cobra.Command{
		Use:   "ocloud",
		Short: "Drive Red Hat O-Cloud Manager (oran-o2ims)",
		Long: `ocloud drives Red Hat O-Cloud Manager.

It inspects the O-Cloud Manager installation on an OpenShift hub and, in later
releases, onboards servers, validates ClusterTemplates and provisions clusters
through ProvisioningRequests.`,
		Example:       `  ocloud hub info`,
		SilenceErrors: true,
		SilenceUsage:  true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if err := preRun(cmd, opts); err != nil {
				return reportError(cmd, opts, err)
			}
			return nil
		},
		PersistentPostRunE: func(cmd *cobra.Command, _ []string) error {
			if err := finishOutput(cmd, opts); err != nil {
				return reportError(cmd, opts, err)
			}
			return nil
		},
	}
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return reportErrorAs(cmd, opts, err)
	})

	pf := root.PersistentFlags()
	pf.StringVar(&opts.kubeconfig, "kubeconfig", "", "path to the kubeconfig (default: $KUBECONFIG, then ~/.kube/config)")
	pf.StringVar(&opts.kubeContext, "context", "", "kubeconfig context to use")
	pf.StringVar(&opts.caFile, "ca-file", "", "PEM CA bundle to use instead of the kubeconfig's certificate authority")
	pf.StringVarP(&opts.output, "output", "o", "", "output format: yaml or json (omit for the human-readable report)")
	pf.BoolVarP(&opts.verbose, "verbose", "v", false, "trace the API requests ocloud makes on stderr")
	pf.BoolVar(&opts.allHubs, "all-hubs", false, "run supported read-only commands on all registered hubs")
	pf.StringArrayVar(&opts.hubNames, "hub", nil, "registered hub to target (repeatable)")
	pf.StringVar(&opts.hubSelector, "selector", "", "label selector for registered hubs")
	pf.StringVar(&opts.fleetFile, "fleet-file", "", "hub registry file (default ~/.config/ocloud/fleet.yaml)")
	pf.IntVar(&opts.maxParallel, "max-parallel", 4, "maximum hubs to contact concurrently")
	pf.DurationVar(&opts.hubTimeout, "hub-timeout", 2*time.Minute, "per-hub timeout for fan-out commands")

	cobrautil.SetVersion(root, version)
	root.AddCommand(
		newVersionCommand(version),
		newHubCommand(opts),
		newInfraCommand(opts),
		newServerCommand(opts),
		newTemplateCommand(opts),
		newProvisionCommand(opts, version),
		newDiagnoseCommand(opts),
		newFleetCommand(opts),
		newTeardownCommand(opts),
		newZTPCommand(opts),
		newNARCommand(opts),
		newNodeCommand(opts),
		newHardwareProfileCommand(opts),
		newLabCommand(opts),
		newO2Command(opts),
		newFirmwareCommand(opts),
		newDriftCommand(opts),
		newRolloutCommand(opts),
		newMustGatherCommand(opts, version),
		newGitOpsCommand(opts, version),
		newBundleExportCommand(opts, version, false),
		newBundleImportCommand(opts, false),
		newSchemaCommand(),
		newMCPCommand(opts, version),
		newSpokeCommand(opts),
		newVerifyCommand(opts),
		newQECommand(opts),
		newTestCommand(opts, version),
		cobrautil.NewCompletionCommand(root, "ocloud"),
	)
	markTextOnly(root)
	requireSubcommand(root)
	explainErrors(root, opts)
	return root, opts
}

// preRun validates the output contract and installs the guard that keeps a
// command from silently ignoring -o.
func preRun(cmd *cobra.Command, opts *options) error {
	// The human-readable report is the absence of a flag, not a value.
	// "-o table" used to be accepted and printed exactly what no flag
	// does, so it suggested an output format that did not exist.
	if opts.output != "" {
		if err := cliout.ValidateFormat(opts.output, cliout.FormatYAML, cliout.FormatJSON); err != nil {
			return err
		}
	}
	opts.output = strings.ToLower(opts.output)
	if err := checkTextOnly(cmd, opts.output); err != nil {
		return err
	}
	if opts.verbose {
		trace.Enable(cmd.ErrOrStderr())
	} else {
		trace.Disable()
	}
	resetStructured(cmd)
	installOutputGuard(cmd, opts.output)
	return nil
}

// requireSubcommand makes every command that has subcommands and no action of
// its own reject an unknown subcommand. Without it cobra prints the parent's
// help and exits 0, so a typo in a script or a CI step looks like success.
func requireSubcommand(cmd *cobra.Command) {
	if cmd.HasSubCommands() && !cmd.Runnable() && cmd.Args == nil {
		cmd.Args = noUnknownSubcommand
		// cobra only validates args for a runnable command, so the parent
		// needs an action; with no args it does what it did before and prints
		// its help.
		cmd.RunE = func(cmd *cobra.Command, _ []string) error { return cmd.Help() }
	}
	for _, sub := range cmd.Commands() {
		requireSubcommand(sub)
	}
}

// noUnknownSubcommand rejects any positional argument on a parent command,
// naming it and suggesting a close subcommand, as a typo should not exit 0.
func noUnknownSubcommand(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	message := fmt.Sprintf("unknown command %q for %q", args[0], cmd.CommandPath())
	// SuggestionsFor only compares when the distance is set; cobra's own
	// findSuggestions defaults it the same way.
	if cmd.SuggestionsMinimumDistance <= 0 {
		cmd.SuggestionsMinimumDistance = 2
	}
	if suggestions := cmd.SuggestionsFor(args[0]); len(suggestions) > 0 {
		message += "\n\nDid you mean this?\n"
		for _, suggestion := range suggestions {
			message += fmt.Sprintf("\t%v\n", suggestion)
		}
	}
	return errors.New(message)
}

// Execute runs the CLI with signal-aware cancellation.
func Execute(version string) error {
	defer trace.Flush()
	root, opts := newRootCommand(buildVersion(version, debug.ReadBuildInfo))
	err := cobrautil.Execute(root)
	if err == nil {
		return nil
	}
	var cli *CLIError
	if errors.As(err, &cli) {
		return reportError(root, opts, err)
	}
	// Cobra reports unknown commands and argument validation before a
	// command's RunE; those are usage errors.
	return reportErrorAs(root, opts, err)
}

// buildVersion prefers the version the build stamped in. `go install` passes
// no ldflags, so then it is the module version Go recorded in the binary.
func buildVersion(stamped string, read func() (*debug.BuildInfo, bool)) string {
	if stamped != "dev" {
		return stamped
	}
	if info, ok := read(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return stamped
}
