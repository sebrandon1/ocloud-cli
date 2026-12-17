package cmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

// newClients is a test seam.
var newClients = kube.New

func newHubCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "hub",
		Short:   "Inspect the O-Cloud Manager hub",
		Example: `  ocloud hub info`,
	}
	cmd.AddCommand(newHubInfoCommand(opts), newHubDoctorCommand(opts), newHubCACommand(opts),
		newHubInventoryCommand(opts), newHubImagesCommand(opts), newHubInstallCommand(opts),
		newHubDevDeployCommand(opts), newHubLogsCommand(opts), newHubACMHealthCommand(opts))
	return cmd
}

func newHubInfoCommand(opts *options) *cobra.Command {
	var (
		namespace string
		completed bool
	)
	cmd := &cobra.Command{
		Use:   "info",
		Short: "Report the O-Cloud Manager CSV, ACM/MCE, pods and the Inventory CR",
		Example: `  ocloud hub info
  ocloud hub info -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			info, err := ocloud.GatherHub(cmd.Context(), clients, namespace)
			if err != nil {
				return err
			}
			for _, warning := range info.Warnings {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", warning)
			}
			if err := printHubInfo(cmd, info, completed); err != nil {
				return err
			}
			if info.Inventory == nil {
				if ok, err := kube.HasAPIGroup(clients.Discovery, kube.GVRInventory.Group); err == nil && !ok {
					return notHubError(clients, kube.GVRInventory.Group)
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&namespace, "namespace", ocloud.DefaultOCMNamespace, "namespace of the O-Cloud Manager operator")
	cmd.Flags().BoolVar(&completed, "completed", false, "also list pods that have completed, such as cleanup jobs")
	return cmd
}
