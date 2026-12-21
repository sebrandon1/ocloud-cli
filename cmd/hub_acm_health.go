/*
SPDX-FileCopyrightText: Red Hat

SPDX-License-Identifier: Apache-2.0
*/

package cmd

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newHubACMHealthCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "acm-health",
		Short: "Check that ACM and its observability are healthy on this hub",
		Long: `Check the ACM stack end to end and print OK/WARN/FAIL with a one-line
detail for each:

  - the MultiClusterHub phase and Complete condition
  - the ACM and MCE operators and their Subscriptions
  - pod readiness across the ACM and MCE namespaces
  - each ManagedCluster's Joined and Available conditions
  - MultiClusterObservability readiness, collector mode and interval
  - which clusters are reporting to hub Thanos

The command is read-only and exits non-zero on any FAIL. Use -o json or
-o yaml for machine-readable output.`,
		Example: `  ocloud hub acm-health
  ocloud hub acm-health -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if fanoutRequested(opts) {
				report, err := runFanout(cmd, opts, func(ctx context.Context, _ ocloud.Hub, clients *kube.Clients) ocloud.TargetResult {
					return checkTargetResult(ocloud.ACMHealth(ctx, clients))
				})
				if err != nil {
					return err
				}
				return finishFanout(cmd, report)
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			return printChecks(cmd, ocloud.ACMHealth(cmd.Context(), clients))
		},
	}
	return cmd
}
