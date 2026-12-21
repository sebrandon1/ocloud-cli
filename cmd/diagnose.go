package cmd

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

// errTerminalBlocker is returned after the report is printed when diagnose
// finds a condition that will not clear without intervention.
var errTerminalBlocker = errors.New("terminal provisioning blocker")

// newDiagnoseAlarms is a test seam. O2 is optional: a failure here becomes a
// collection error in the report rather than a failed diagnosis.
var newDiagnoseAlarms = func(ctx context.Context, opts *options) (ocloud.AlarmLister, error) {
	return newO2Client(ctx, o2Options{cachePath: defaultTokenCache(), hub: opts})
}

func newDiagnoseCommand(opts *options) *cobra.Command {
	var (
		since    time.Duration
		timeline bool
		noLogs   bool
	)
	cmd := &cobra.Command{
		Use:   "diagnose <cluster|uuid>",
		Short: "Explain why a ProvisioningRequest is stuck",
		Long: `Walk the ProvisioningRequest, NodeAllocationRequest, ClusterInstance,
Agents, BareMetalHosts, ManagedCluster, ACM policies, Kubernetes Events and O2
alarms, then print ranked findings with the raw evidence and a next step.

The command is read-only. Missing optional inputs (Events RBAC, O2 credentials,
logs) are reported as collection errors and do not hide the evidence that was
available. Exit status is 0 when no terminal blocker is found, 2 when a
terminal blocker is found, and 1 for command/setup errors.`,
		Example: `  ocloud diagnose <uuid>
  ocloud diagnose <cluster> --since 24h --timeline
  ocloud diagnose <uuid> -o json`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			target := ""
			if len(args) == 1 {
				target = args[0]
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			profile := hubProfile(cmd.Context(), cmd, clients.Dyn)
			result, err := ocloud.Diagnose(cmd.Context(), clients, target, diagnoseOptions(cmd, opts, profile, since, timeline, noLogs))
			if err != nil {
				return err
			}
			if err := printDiagnosis(cmd, result); err != nil {
				return err
			}
			if result.HasTerminalBlocker() {
				// The report is the output; Cobra must not add an error line or
				// usage text before main exits with the documented status.
				cmd.Root().SilenceErrors = true
				return &exitError{code: 2, err: errTerminalBlocker}
			}
			return nil
		},
	}
	cmd.Flags().DurationVar(&since, "since", 24*time.Hour, "how far back to collect Events, logs and alarms")
	cmd.Flags().BoolVar(&timeline, "timeline", false, "include the merged condition/Event/alarm timeline")
	cmd.Flags().BoolVar(&noLogs, "no-logs", false, "skip pod log collection")
	return cmd
}

func diagnoseOptions(cmd *cobra.Command, opts *options, profile version.Profile, since time.Duration, timeline, noLogs bool) ocloud.DiagnoseOptions {
	alarms, alarmErr := newDiagnoseAlarms(cmd.Context(), opts)
	return ocloud.DiagnoseOptions{
		Profile:         profile,
		Since:           since,
		IncludeTimeline: timeline,
		NoLogs:          noLogs,
		Alarms:          alarms,
		AlarmVersion:    profile.AlarmsAPIVersion,
		AlarmErr:        alarmErr,
	}
}

func printDiagnosis(cmd *cobra.Command, d *ocloud.Diagnosis) error {
	if done, err := printStructured(cmd, d); done {
		return err
	}
	out := cmd.OutOrStdout()
	_, _ = fmt.Fprintf(out, "ProvisioningRequest %s", d.UUID)
	if d.Cluster != "" {
		_, _ = fmt.Fprintf(out, " (cluster %s)", d.Cluster)
	}
	_, _ = fmt.Fprintln(out)
	if len(d.Findings) == 0 {
		_, _ = fmt.Fprintln(out, "No findings.")
	}
	for _, finding := range d.Findings {
		_, _ = fmt.Fprintf(out, "\nFINDING %s severity=%s confidence=%s", finding.ID, finding.Severity, finding.Confidence)
		if finding.Terminal {
			_, _ = fmt.Fprint(out, " terminal=true")
		}
		_, _ = fmt.Fprintln(out)
		_, _ = fmt.Fprintf(out, "  cause: %s\n", finding.Cause)
		_, _ = fmt.Fprintln(out, "  evidence:")
		for _, evidence := range finding.Evidence {
			_, _ = fmt.Fprintf(out, "    - [%s] %s\n", evidence.Source, evidence.Raw)
		}
		_, _ = fmt.Fprintf(out, "  next: %s\n", finding.NextStep)
		if finding.Verify != "" {
			_, _ = fmt.Fprintf(out, "  verify: %s\n", finding.Verify)
		}
		if finding.KCS != "" {
			_, _ = fmt.Fprintf(out, "  kcs: %s\n", finding.KCS)
		}
	}
	if len(d.Timeline) > 0 {
		_, _ = fmt.Fprintln(out, "\nTimeline:")
		if err := printTimelineEntries(cmd, d.Timeline); err != nil {
			return err
		}
	}
	printCollectionErrors(cmd, d.CollectionErrors)
	return nil
}

func printTimelineResult(cmd *cobra.Command, result *ocloud.TimelineResult) error {
	if done, err := printStructured(cmd, result); done {
		return err
	}
	out := cmd.OutOrStdout()
	_, _ = fmt.Fprintf(out, "ProvisioningRequest %s", result.UUID)
	if result.Cluster != "" {
		_, _ = fmt.Fprintf(out, " (cluster %s)", result.Cluster)
	}
	_, _ = fmt.Fprintln(out)
	if len(result.Entries) == 0 {
		_, _ = fmt.Fprintln(out, "No timeline entries.")
	}
	if err := printTimelineEntries(cmd, result.Entries); err != nil {
		return err
	}
	printCollectionErrors(cmd, result.CollectionErrors)
	return nil
}

func printTimelineEntries(cmd *cobra.Command, entries []ocloud.TimelineEntry) error {
	out := cmd.OutOrStdout()
	for _, entry := range entries {
		if _, err := fmt.Fprintf(out, "%s %-24s %-40s %s\n", entry.Offset, entry.Source, entry.Object, entry.Message); err != nil {
			return err
		}
	}
	return nil
}

func printCollectionErrors(cmd *cobra.Command, errs []ocloud.CollectionError) {
	for _, collectionErr := range errs {
		object := ""
		if collectionErr.Object != "" {
			object = " " + collectionErr.Object
		}
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "collection: %s%s: %s\n", collectionErr.Source, object, collectionErr.Message)
	}
}
