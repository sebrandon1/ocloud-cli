// Package cmd implements the ocloud command line.
package cmd

import (
	"runtime/debug"
	"strings"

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
}

// NewRootCommand builds the command tree. It's a constructor, not a global,
// so tests get fresh flag state.
func NewRootCommand(version string) *cobra.Command {
	opts := &options{}
	root := &cobra.Command{
		Use:   "ocloud",
		Short: "Drive Red Hat O-Cloud Manager (oran-o2ims)",
		Long: `ocloud drives Red Hat O-Cloud Manager.

It inspects the O-Cloud Manager installation on an OpenShift hub and, in later
releases, onboards servers, validates ClusterTemplates and provisions clusters
through ProvisioningRequests.`,
		SilenceUsage: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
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
			return nil
		},
	}

	pf := root.PersistentFlags()
	pf.StringVar(&opts.kubeconfig, "kubeconfig", "", "path to the kubeconfig (default: $KUBECONFIG, then ~/.kube/config)")
	pf.StringVar(&opts.kubeContext, "context", "", "kubeconfig context to use")
	pf.StringVar(&opts.caFile, "ca-file", "", "PEM CA bundle to use instead of the kubeconfig's certificate authority")
	pf.StringVarP(&opts.output, "output", "o", "", "output format: yaml or json (omit for the human-readable report)")
	pf.BoolVarP(&opts.verbose, "verbose", "v", false, "trace the API requests ocloud makes on stderr")

	cobrautil.SetVersion(root, version)
	root.AddCommand(
		newVersionCommand(version),
		newHubCommand(opts),
		newInfraCommand(opts),
		newServerCommand(opts),
		newTemplateCommand(opts),
		newProvisionCommand(opts),
		newZTPCommand(opts),
		newNARCommand(opts),
		newNodeCommand(opts),
		newHardwareProfileCommand(opts),
		newLabCommand(opts),
		newO2Command(opts),
		newFirmwareCommand(opts),
		newSpokeCommand(opts),
		newVerifyCommand(opts),
		newQECommand(opts),
		cobrautil.NewCompletionCommand(root, "ocloud"),
	)
	explainErrors(root, opts)
	markTextOnly(root)
	return root
}

// Execute runs the CLI with signal-aware cancellation.
func Execute(version string) error {
	defer trace.Flush()
	return cobrautil.Execute(NewRootCommand(buildVersion(version, debug.ReadBuildInfo)))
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
