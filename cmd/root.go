// Package cmd implements the ocloud command line.
package cmd

import (
	"strings"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/cobrautil"
	"github.com/spf13/cobra"
)

// options holds the flags shared by every command.
type options struct {
	output      string
	kubeconfig  string
	kubeContext string
	caFile      string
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
		PersistentPreRunE: func(*cobra.Command, []string) error {
			if err := cliout.ValidateFormat(opts.output, cliout.FormatTable, cliout.FormatYAML, cliout.FormatJSON); err != nil {
				return err
			}
			opts.output = strings.ToLower(opts.output)
			return nil
		},
	}

	pf := root.PersistentFlags()
	pf.StringVar(&opts.kubeconfig, "kubeconfig", "", "path to the kubeconfig (default: $KUBECONFIG, then ~/.kube/config)")
	pf.StringVar(&opts.kubeContext, "context", "", "kubeconfig context to use")
	pf.StringVar(&opts.caFile, "ca-file", "", "PEM CA bundle to use instead of the kubeconfig's certificate authority")
	pf.StringVarP(&opts.output, "output", "o", cliout.FormatTable, "output format: table, yaml or json")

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
		cobrautil.NewCompletionCommand(root, "ocloud"),
	)
	return root
}

// Execute runs the CLI with signal-aware cancellation.
func Execute(version string) error {
	return cobrautil.Execute(NewRootCommand(version))
}
