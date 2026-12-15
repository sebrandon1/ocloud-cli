package cmd

import (
	"github.com/spf13/cobra"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newHubImagesCommand(opts *options) *cobra.Command {
	var (
		version string
		check   bool
	)
	cmd := &cobra.Command{
		Use:   "images",
		Short: "List the ClusterImageSets provisioning can name",
		Long: `List the ClusterImageSets on the hub with the release image each one
points at. The version is read from the image set's name, which is the
convention (img4.22.24-x86-64-appsub), or from the image tag when the name
carries none.

With --check, ask the registry whether each release image still exists,
using the hub's own pull secret. CI nightly tags are pruned on a rolling
basis, so a template naming one fails at install time; this catches that
first. Combine it with --version to check only the sets you might use.`,
		Example: `  ocloud hub images
  ocloud hub images --version 4.22 --check`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			iopts := ocloud.ImageSetOptions{Version: version}
			if check {
				iopts.Images = imageChecker
				if iopts.PullSecret, err = hubPullSecret(ctx, clients); err != nil {
					return err
				}
			}
			sets, err := ocloud.ImageSets(ctx, clients, iopts)
			if err != nil {
				return err
			}
			return printImageSets(cmd, sets, check)
		},
	}
	cmd.Flags().StringVar(&version, "version", "", "only image sets for this version prefix, such as 4.22")
	cmd.Flags().BoolVar(&check, "check", false, "also check that each release image is still pullable")
	return cmd
}

func printImageSets(cmd *cobra.Command, sets []ocloud.ImageSet, checked bool) error {
	out := cmd.OutOrStdout()
	switch outputFormat(cmd) {
	case cliout.FormatJSON:
		return cliout.PrintJSON(out, sets)
	case cliout.FormatYAML:
		return yamlx.Print(out, sets)
	}

	header := []string{"NAME", "VERSION", "RELEASE"}
	if checked {
		header = append(header, "STATE")
	}
	rows := make([][]string, 0, len(sets))
	for _, s := range sets {
		row := []string{s.Name, dash(s.Version), dash(s.ReleaseImage)}
		if checked {
			row = append(row, imageSetState(s.Pullable))
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		row := []string{"(none)", "-", "-"}
		if checked {
			row = append(row, "-")
		}
		rows = append(rows, row)
	}
	return cliout.PrintTable(out, header, rows)
}

// imageSetState is the STATE column: whether the registry still serves the
// release image, or "-" when it was not asked.
func imageSetState(pullable *bool) string {
	switch {
	case pullable == nil:
		return "-"
	case *pullable:
		return "pullable"
	default:
		return "pruned"
	}
}
