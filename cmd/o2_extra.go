package cmd

import (
	"fmt"
	"sort"
	"strings"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/o2"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newO2ClustersCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "clusters",
		Short:   "List O2 clusters and their resources",
		Example: `  ocloud o2 clusters`,
		Args:    cobra.NoArgs,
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
		Use:     "types",
		Short:   "List node cluster types",
		Example: `  ocloud o2 clusters types`,
		Args:    cobra.NoArgs,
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
		Use:     "provisioning",
		Short:   "List O2 provisioning requests",
		Example: `  ocloud o2 provisioning list`,
	}
	cmd.AddCommand(
		&cobra.Command{
			Use:     "list",
			Short:   "List provisioning requests",
			Example: `  ocloud o2 provisioning list`,
			Args:    cobra.NoArgs,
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
			Use:     "get ID",
			Short:   "Show one provisioning request",
			Example: `  ocloud o2 provisioning get <id>`,
			Args:    cobra.ExactArgs(1),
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
	list := &cobra.Command{
		Use:     "alarms",
		Short:   "List active alarms (monitoring v1 on 4.22, v2 on 5.x)",
		Example: `  ocloud o2 alarms`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, version, err := o2AlarmsClient(cmd, opts)
			if err != nil {
				return err
			}
			items, err := client.Alarms(cmd.Context(), version)
			if err != nil {
				return err
			}
			return printO2(cmd, []string{"ALARM ID", "RESOURCE", "RAISED", "ACKNOWLEDGED"}, items, func(a o2.AlarmEventRecord) []string {
				return []string{a.AlarmEventRecordID, dash(a.ResourceID), dash(a.AlarmRaisedTime), boolValue(a.AlarmAcknowledged)}
			})
		},
	}
	ack := &cobra.Command{
		Use:     "ack ID",
		Short:   "Acknowledge one alarm",
		Example: `  ocloud o2 alarms ack <alarm-id>`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, version, err := o2AlarmsClient(cmd, opts)
			if err != nil {
				return err
			}
			if err := client.AcknowledgeAlarm(cmd.Context(), version, args[0]); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "acknowledged alarm %s\n", args[0])
			return nil
		},
	}
	list.AddCommand(ack)
	return list
}

// o2AlarmsClient builds the client and the monitoring version from the hub
// profile.
func o2AlarmsClient(cmd *cobra.Command, opts *options) (*o2.Client, string, error) {
	client, err := o2Client(cmd.Context(), o2CachePath)
	if err != nil {
		return nil, "", err
	}
	hub, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
	if err != nil {
		return nil, "", err
	}
	version := hubProfile(cmd.Context(), cmd, hub.Dyn).AlarmsAPIVersion
	if version == "" {
		version = "v1"
	}
	return client, version, nil
}

func newO2AlarmConfigCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "alarm-config",
		Short:   "Show or change the alarm service configuration",
		Example: `  ocloud o2 alarm-config show`,
	}
	show := &cobra.Command{
		Use:     "show",
		Short:   "Print the alarm service configuration",
		Example: `  ocloud o2 alarm-config show`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, version, err := o2AlarmsClient(cmd, opts)
			if err != nil {
				return err
			}
			cfg, err := client.AlarmServiceConfiguration(cmd.Context(), version)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if outputFormat(cmd) == cliout.FormatJSON {
				return cliout.PrintJSON(out, cfg)
			}
			return yamlx.Print(out, cfg)
		},
	}
	var (
		file   string
		dryRun bool
	)
	set := &cobra.Command{
		Use:   "set -f FILE [--dry-run]",
		Short: "Merge-patch the alarm service configuration",
		Long: `Merge-patch the alarm service configuration with the fields in FILE. A
dry run prints what would change and writes nothing.`,
		Example: `  ocloud o2 alarm-config set -f patch.yaml --dry-run
  ocloud o2 alarm-config set -f patch.yaml`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			patch, err := loadYAMLMap(file)
			if err != nil {
				return err
			}
			client, version, err := o2AlarmsClient(cmd, opts)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			current, err := client.AlarmServiceConfiguration(ctx, version)
			if err != nil {
				return err
			}
			diff := diffMaps("", current, patch)
			if len(diff) == 0 {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), "unchanged")
				return nil
			}
			for _, line := range diff {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), line)
			}
			if dryRun {
				return nil
			}
			return client.PatchAlarmServiceConfiguration(ctx, version, patch)
		},
	}
	set.Flags().StringVarP(&file, "file", "f", "", "YAML file with the fields to change")
	set.Flags().BoolVar(&dryRun, "dry-run", false, "print the changes without patching")
	_ = set.MarkFlagRequired("file")
	cmd.AddCommand(show, set)
	return cmd
}

// loadYAMLMap reads a YAML mapping.
func loadYAMLMap(path string) (map[string]any, error) {
	var out map[string]any
	if err := yamlx.LoadFile(path, &out); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s is empty", path)
	}
	return out, nil
}

// diffMaps lists the leaf changes a merge patch would make. Leaves that
// already hold the patched value are left out; a null removes a key.
func diffMaps(prefix string, current, patch map[string]any) []string {
	var out []string
	for key, value := range patch {
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		old, exists := current[key]
		switch nested, isMap := value.(map[string]any); {
		case value == nil:
			if exists {
				out = append(out, fmt.Sprintf("- remove %s: %v", path, old))
			}
		case isMap:
			child, _ := old.(map[string]any)
			out = append(out, diffMaps(path, child, nested)...)
		case !sameLeaf(old, value):
			out = append(out, fmt.Sprintf("~ set %s: %v -> %v", path, old, value))
		}
	}
	sort.Strings(out)
	return out
}

func newO2SubscriptionsCommand() *cobra.Command {
	list := &cobra.Command{
		Use:     "subscriptions",
		Short:   "List inventory subscriptions",
		Example: `  ocloud o2 subscriptions`,
		Args:    cobra.NoArgs,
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
		Use:     "create --callback URL",
		Short:   "Create an inventory subscription",
		Example: `  ocloud o2 subscriptions create --callback https://smo.example.com/events --event-types CREATE`,
		Args:    cobra.NoArgs,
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
			if done, err := printStructured(cmd, created); done {
				return err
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
		Use:     "delete ID",
		Short:   "Delete an inventory subscription",
		Example: `  ocloud o2 subscriptions delete <id> --confirm`,
		Args:    cobra.ExactArgs(1),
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
		Use:     "artifacts",
		Short:   "List managed infrastructure templates",
		Example: `  ocloud o2 artifacts`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := o2Client(cmd.Context(), o2CachePath)
			if err != nil {
				return err
			}
			items, err := client.ManagedInfrastructureTemplates(cmd.Context())
			if err != nil {
				return err
			}
			return printO2(cmd, []string{"TEMPLATE ID", "NAME", "STATUS"}, items, func(m o2.ManagedInfrastructureTemplate) []string {
				return []string{m.ArtifactResourceID, dash(m.Name), dash(artifactStatus(m))}
			})
		},
	}
	defaults := &cobra.Command{
		Use:     "defaults ID",
		Short:   "Print a template's defaults document",
		Example: `  ocloud o2 artifacts defaults <template-id>`,
		Args:    cobra.ExactArgs(1),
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

// artifactStatus is the template's validation extension, when present.
func artifactStatus(m o2.ManagedInfrastructureTemplate) string {
	s, _ := m.Extensions["status"].(string)
	return s
}

func boolValue(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// sameLeaf reports whether a patch leaf already holds the current value. A
// value that cannot be compared counts as a change, so it is shown.
func sameLeaf(current, patched any) bool {
	same, err := ocloud.SameJSON(current, patched)
	return err == nil && same
}
