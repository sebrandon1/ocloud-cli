package cmd

import (
	"fmt"
	"strings"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/o2"
)

func newO2ClustersCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "clusters",
		Short: "List O2 clusters and their resources",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := o2Client(cmd.Context(), o2CachePath)
			if err != nil {
				return err
			}
			items, err := client.NodeClusters(cmd.Context())
			if err != nil {
				return err
			}
			return printO2(cmd, []string{"CLUSTER ID", "NAME", "TYPE"}, items, func(n o2.NodeCluster) []string {
				return []string{n.NodeClusterID, dash(n.Name), dash(n.NodeClusterTypeID)}
			})
		},
	}
	types := &cobra.Command{
		Use:   "types",
		Short: "List node cluster types",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := o2Client(cmd.Context(), o2CachePath)
			if err != nil {
				return err
			}
			items, err := client.NodeClusterTypes(cmd.Context())
			if err != nil {
				return err
			}
			return printO2(cmd, []string{"TYPE ID", "NAME", "DESCRIPTION"}, items, func(n o2.NodeClusterType) []string {
				return []string{n.NodeClusterTypeID, dash(n.Name), dash(n.Description)}
			})
		},
	}
	cmd.AddCommand(types)
	return cmd
}

func newO2ProvisioningCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "provisioning",
		Short: "List O2 provisioning requests",
	}
	cmd.AddCommand(
		&cobra.Command{
			Use:   "list",
			Short: "List provisioning requests",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				client, err := o2Client(cmd.Context(), o2CachePath)
				if err != nil {
					return err
				}
				items, err := client.ProvisioningRequests(cmd.Context())
				if err != nil {
					return err
				}
				return printO2(cmd, []string{"REQUEST ID", "NAME", "TEMPLATE", "UPDATED"}, items, func(p o2.ProvisioningRequest) []string {
					return []string{p.ProvisioningRequestID, dash(p.Name), dash(p.TemplateName + "." + p.TemplateVersion), dash(p.UpdateTime)}
				})
			},
		},
		&cobra.Command{
			Use:   "get ID",
			Short: "Show one provisioning request",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				client, err := o2Client(cmd.Context(), o2CachePath)
				if err != nil {
					return err
				}
				item, err := client.ProvisioningRequest(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				out := cmd.OutOrStdout()
				switch outputFormat(cmd) {
				case cliout.FormatJSON:
					return cliout.PrintJSON(out, item)
				case cliout.FormatYAML:
					return yamlx.Print(out, item)
				}
				w := &errWriter{w: out}
				w.printf("ProvisioningRequest %s\n", item.ProvisioningRequestID)
				w.printf("  name:     %s\n  template: %s.%s\n  updated:  %s\n  message:  %s\n",
					dash(item.Name), dash(item.TemplateName), dash(item.TemplateVersion), dash(item.UpdateTime), dash(item.Message))
				return w.err
			},
		},
	)
	return cmd
}

func newO2AlarmsCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "alarms",
		Short: "List active alarms (monitoring v1 on 4.22, v2 on 5.x)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := o2Client(cmd.Context(), o2CachePath)
			if err != nil {
				return err
			}
			hub, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			version := hubProfile(cmd.Context(), cmd, hub.Dyn).AlarmsAPIVersion
			items, err := client.Alarms(cmd.Context(), version)
			if err != nil {
				return err
			}
			return printO2(cmd, []string{"ALARM ID", "RESOURCE", "RAISED", "ACKNOWLEDGED"}, items, func(a o2.AlarmEventRecord) []string {
				return []string{a.AlarmEventRecordID, dash(a.ResourceID), dash(a.AlarmRaisedTime), boolValue(a.AlarmAcknowledged)}
			})
		},
	}
}

func newO2SubscriptionsCommand() *cobra.Command {
	list := &cobra.Command{
		Use:   "subscriptions",
		Short: "List inventory subscriptions",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := o2Client(cmd.Context(), o2CachePath)
			if err != nil {
				return err
			}
			items, err := client.Subscriptions(cmd.Context())
			if err != nil {
				return err
			}
			return printO2(cmd, []string{"SUBSCRIPTION ID", "CALLBACK", "EVENTS"}, items, func(s o2.Subscription) []string {
				return []string{s.SubscriptionID, dash(s.Callback), dash(joinOrDash(s.EventTypes))}
			})
		},
	}
	var (
		callback   string
		consumerID string
		eventTypes string
	)
	create := &cobra.Command{
		Use:   "create --callback URL",
		Short: "Create an inventory subscription",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if callback == "" {
				return fmt.Errorf("--callback is required")
			}
			client, err := o2Client(cmd.Context(), o2CachePath)
			if err != nil {
				return err
			}
			sub := o2.Subscription{Callback: callback, ConsumerEndpoint: consumerID}
			if eventTypes != "" {
				sub.EventTypes = strings.Split(eventTypes, ",")
			}
			created, err := client.CreateSubscription(cmd.Context(), sub)
			if err != nil {
				return err
			}
			if outputFormat(cmd) == cliout.FormatJSON {
				return cliout.PrintJSON(cmd.OutOrStdout(), created)
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "created subscription %s\n", created.SubscriptionID)
			return nil
		},
	}
	create.Flags().StringVar(&callback, "callback", "", "callback URL for events")
	create.Flags().StringVar(&consumerID, "consumer-id", "", "consumer id for the subscription")
	create.Flags().StringVar(&eventTypes, "event-types", "", "comma-separated event types")
	var confirm bool
	remove := &cobra.Command{
		Use:   "delete ID",
		Short: "Delete an inventory subscription",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !confirm {
				return fmt.Errorf("refusing to delete subscription %s without --confirm", args[0])
			}
			client, err := o2Client(cmd.Context(), o2CachePath)
			if err != nil {
				return err
			}
			if err := client.DeleteSubscription(cmd.Context(), args[0]); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "deleted subscription %s\n", args[0])
			return nil
		},
	}
	remove.Flags().BoolVar(&confirm, "confirm", false, "confirm deleting the subscription")
	list.AddCommand(create, remove)
	return list
}

func newO2ArtifactsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "artifacts",
		Short: "List managed infrastructure templates",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := o2Client(cmd.Context(), o2CachePath)
			if err != nil {
				return err
			}
			items, err := client.ManagedInfrastructureTemplates(cmd.Context())
			if err != nil {
				return err
			}
			return printO2(cmd, []string{"TEMPLATE ID", "NAME", "VERSION"}, items, func(m o2.ManagedInfrastructureTemplate) []string {
				return []string{m.ManagedInfrastructureTemplateID, dash(m.Name), dash(m.Version)}
			})
		},
	}
	defaults := &cobra.Command{
		Use:   "defaults ID",
		Short: "Print a template's defaults document",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := o2Client(cmd.Context(), o2CachePath)
			if err != nil {
				return err
			}
			doc, err := client.TemplateDefaults(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if outputFormat(cmd) == cliout.FormatJSON {
				return cliout.PrintJSON(out, doc)
			}
			return yamlx.Print(out, doc)
		},
	}
	cmd.AddCommand(defaults)
	return cmd
}

func boolValue(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
