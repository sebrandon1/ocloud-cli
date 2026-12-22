package cmd

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/o2"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

func mustGatherProfile(ctx *cobra.Command, clients *kube.Clients) version.Profile {
	comp, _ := ocloud.DetectOCM(ctx.Context(), clients.Dyn)
	if profile, ok := version.ProfileFor(comp.Version); ok {
		return profile
	}
	return version.Profiles[version.Default]
}

func newMustGatherCommand(opts *options, cliVersion string) *cobra.Command {
	var (
		dest    string
		cluster string
		since   time.Duration
		noLogs  bool
	)
	cmd := &cobra.Command{
		Use:   "must-gather",
		Short: "Write a redacted support bundle for a hub or cluster",
		Long: `Collect an allowlisted set of hub and spoke artifacts, bounded logs,
doctor, ACM health and diagnose results into a redacted support bundle.
Secrets and kubeconfigs are excluded by default. The bundle contains a
summary.md, a manifest.json with per-file hashes, and a .tar.gz archive.

--cluster scopes namespaced artifacts to one cluster while retaining
hub-level templates and profiles. --since bounds logs, Events and alarms.
--no-logs disables log collection.`,
		Example: `  ocloud must-gather --dest ./support
  ocloud must-gather --cluster example-cluster --since 24h
  ocloud must-gather --no-logs -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			profile := mustGatherProfile(cmd, clients)
			var o2Client *o2.Client
			if client, err := o2ClientForMustGather(cmd, clients); err == nil {
				o2Client = client
			}
			result, err := ocloud.CollectMustGather(cmd.Context(), clients, ocloud.MustGatherOptions{
				Dest:       dest,
				Cluster:    cluster,
				Since:      since,
				NoLogs:     noLogs,
				CLIVersion: cliVersion,
				Profile:    profile,
				O2:         o2Client,
				O2Version:  profile.AlarmsAPIVersion,
			})
			if err != nil {
				return err
			}
			if done, err := printStructured(cmd, result.Manifest); done {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "must-gather written to %s\narchive: %s\n", result.Dir, result.Archive)
			if err == nil && !result.Manifest.Complete {
				_, err = fmt.Fprintln(cmd.ErrOrStderr(), "warning: one or more collectors failed; see manifest.json")
			}
			return err
		},
	}
	cmd.Flags().StringVar(&dest, "dest", ".", "directory for the support bundle and archive")
	cmd.Flags().StringVar(&cluster, "cluster", "", "scope namespaced artifacts to this cluster")
	cmd.Flags().DurationVar(&since, "since", 24*time.Hour, "how far back to collect logs, Events and alarms")
	cmd.Flags().BoolVar(&noLogs, "no-logs", false, "disable log collection")
	return cmd
}

// o2ClientForMustGather is a seam for tests and best-effort O2 collection.
var o2ClientForMustGather = func(cmd *cobra.Command, _ *kube.Clients) (*o2.Client, error) {
	return o2Client(cmd.Context(), "")
}
