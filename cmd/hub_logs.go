package cmd

import (
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newHubLogsCommand(opts *options) *cobra.Command {
	var (
		namespace string
		since     time.Duration
		tail      int64
		grep      string
		list      bool
		previous  bool
		follow    bool
	)
	cmd := &cobra.Command{
		Use:   "logs [COMPONENT]",
		Short: "Read or follow the O-Cloud Manager pods' logs",
		Long: `Read the logs of the O-Cloud Manager pods in one place, without finding the
right pod and container with oc first.

COMPONENT is one of the short names the pods are known by — controller,
hardware, alarms, artifacts, cluster, provisioning or resource — or any part
of a pod name or its app label. With no COMPONENT every pod in the namespace is
read, including postgres and redis. --list shows what this hub runs.

Each line is prefixed with pod/container. --grep keeps only the lines that
contain the text, and --follow streams new lines until Ctrl-C. -o json|yaml
prints the records instead, without --follow.`,
		Example: `  ocloud hub logs --list
  ocloud hub logs controller --since 15m
  ocloud hub logs controller --follow --grep error`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			if namespace == "" {
				namespace = clients.Namespace
			}
			if list {
				components, err := ocloud.LogComponents(cmd.Context(), clients.Kube, namespace)
				if err != nil {
					return err
				}
				return printLogComponents(cmd, components)
			}
			component := ""
			if len(args) == 1 {
				component = args[0]
			}
			targets, err := ocloud.SelectLogTargets(cmd.Context(), clients.Kube, namespace, component)
			if err != nil {
				return err
			}
			readOpts := ocloud.LogReadOptions{Since: since, Tail: tail, Previous: previous, Grep: grep}
			if follow {
				if outputFormat(cmd) != cliout.FormatTable {
					return fmt.Errorf("--follow prints plain lines; drop -o %s", outputFormat(cmd))
				}
				ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
				defer stop()
				return ocloud.FollowLogs(ctx, clients.Kube, targets, readOpts, cmd.OutOrStdout())
			}
			lines, notes, err := ocloud.ReadLogs(cmd.Context(), clients.Kube, targets, readOpts)
			for _, note := range notes {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "note: %s\n", note)
			}
			if err != nil {
				return err
			}
			return printLogLines(cmd, lines)
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the O-Cloud Manager pods (the context's namespace when empty)")
	cmd.Flags().DurationVar(&since, "since", 15*time.Minute, "how far back to read")
	cmd.Flags().Int64Var(&tail, "tail", 200, "lines to keep from the end of each container's log")
	cmd.Flags().StringVar(&grep, "grep", "", "keep only lines that contain this text")
	cmd.Flags().BoolVar(&list, "list", false, "list the components this hub runs and exit")
	cmd.Flags().BoolVar(&previous, "previous", false, "read the previous container instance, after a restart")
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "stream new lines until Ctrl-C")
	return cmd
}

// printLogComponents lists the pods grouped by component.
func printLogComponents(cmd *cobra.Command, components []ocloud.LogComponentInfo) error {
	out := cmd.OutOrStdout()
	switch outputFormat(cmd) {
	case cliout.FormatJSON:
		return cliout.PrintJSON(out, components)
	case cliout.FormatYAML:
		return yamlx.Print(out, components)
	}
	rows := make([][]string, 0, len(components))
	for _, info := range components {
		rows = append(rows, []string{info.Component, fmt.Sprint(info.Pods), fmt.Sprint(info.Ready)})
	}
	if len(rows) == 0 {
		rows = append(rows, []string{"(none)", "0", "0"})
	}
	return cliout.PrintTable(out, []string{"COMPONENT", "PODS", "READY"}, rows)
}

// printLogLines writes the log records as lines or as structured output.
func printLogLines(cmd *cobra.Command, lines []ocloud.LogLine) error {
	out := cmd.OutOrStdout()
	switch outputFormat(cmd) {
	case cliout.FormatJSON:
		return cliout.PrintJSON(out, lines)
	case cliout.FormatYAML:
		return yamlx.Print(out, lines)
	}
	for _, line := range lines {
		if _, err := fmt.Fprintf(out, "%s/%s: %s\n", line.Pod, line.Container, line.Line); err != nil {
			return err
		}
	}
	return nil
}
