package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
	"github.com/sebrandon1/ocloud-cli/internal/render"
)

func newTemplateCheckCommand(opts *options) *cobra.Command {
	var (
		file      string
		offline   bool
		skipImage bool
		topts     ocloud.TemplateCheckOptions
	)
	cmd := &cobra.Command{
		Use:   "check -f FILE",
		Short: "Check a values file before it reaches the hub",
		Long: `Check a values file for what would otherwise surface after the objects
exist, when a template version is already spent:

  - the values load, with no unknown keys, and are complete
  - the pull secret is JSON with auths, and the SSH key is a public key
  - extra IPs and --node-ip are addresses, and the node is in machineNetwork
  - with --from-dns, the cluster's names resolve, on a single node to
    --node-ip or an extra IP
  - on the hub: the image set exists and matches the release, its image is
    pullable with this pull secret, and the O-Cloud Manager release matches
    ocmVersion

The hub is only read. --offline skips it. The command exits non-zero on any
FAIL.`,
		Example: `  ocloud template check -f values.yaml --offline
  ocloud template check -f values.yaml --node-ip <node-ip> --from-dns`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			values, err := render.LoadValues(file)
			if err != nil {
				return printChecks(cmd, []ocloud.Check{{Name: "values", Status: ocloud.CheckFail, Detail: err.Error()}})
			}
			if topts.OCMVersion == "" {
				topts.OCMVersion = values.OCMVersion
			}
			var hubErr error
			if !offline {
				topts.Clients, hubErr = newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
				if !skipImage {
					topts.Images = imageChecker
				}
			}
			checks := ocloud.CheckTemplate(cmd.Context(), values, topts)
			if hubErr != nil {
				checks = append(checks, ocloud.Check{Name: "hub", Status: ocloud.CheckFail,
					Detail: fmt.Sprintf("%v; pass --offline to check the file alone", hubErr)})
			}
			return printChecks(cmd, checks)
		},
	}
	f := cmd.Flags()
	f.StringVarP(&file, "file", "f", "", "path to the values file")
	f.BoolVar(&offline, "offline", false, "check the file alone, without a hub")
	f.BoolVar(&skipImage, "skip-image-check", false, "do not contact the registry for the release image")
	f.StringVar(&topts.NodeIP, "node-ip", "", "the node's address, to compare with machineNetwork")
	f.BoolVar(&topts.FromDNS, "from-dns", false, "also resolve the cluster's names")
	f.StringVar(&topts.Cluster, "cluster", "", "with --from-dns, the cluster whose names to resolve (default: the values name)")
	f.StringVar(&topts.OCMVersion, "ocm-version", "", "O-Cloud Manager release the hub should run (default: ocmVersion in the file)")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}
