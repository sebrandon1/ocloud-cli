package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

var errFleetChecksFailed = errors.New("one or more hubs failed checks")

func newFleetCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "fleet",
		Short:   "Register hubs and run read-only checks across them",
		Example: `  ocloud fleet list`,
	}
	cmd.AddCommand(
		newFleetAddCommand(opts),
		newFleetListCommand(opts),
		newFleetShowCommand(opts),
		newFleetRemoveCommand(opts),
		newFleetStatusCommand(opts),
		newFleetDoctorCommand(opts),
		newFleetACMHealthCommand(opts),
	)
	return cmd
}

func fleetPath(opts *options) string {
	if opts.fleetFile != "" {
		return opts.fleetFile
	}
	return ocloud.DefaultFleetPath()
}

func newFleetAddCommand(opts *options) *cobra.Command {
	var labels string
	cmd := &cobra.Command{
		Use:     "add NAME --kubeconfig PATH",
		Short:   "Register a hub",
		Example: `  ocloud fleet add hub-a --kubeconfig ~/.kube/hub-a --labels region=east,tier=prod`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.kubeconfig == "" {
				return fmt.Errorf("--kubeconfig is required")
			}
			parsed, err := ocloud.ParseLabels(labels)
			if err != nil {
				return err
			}
			path := fleetPath(opts)
			resolved := ocloud.ResolveHubPath(path, opts.kubeconfig)
			if _, err := os.Stat(resolved); err != nil {
				return fmt.Errorf("kubeconfig %s: %w", resolved, err)
			}
			fleet, err := ocloud.LoadFleet(path)
			if err != nil {
				return err
			}
			if err := fleet.Add(ocloud.Hub{
				Name: args[0], Kubeconfig: opts.kubeconfig, Context: opts.kubeContext, CAFile: opts.caFile, Labels: parsed,
			}); err != nil {
				return err
			}
			if err := fleet.Save(path); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "registered hub %s\n", args[0])
			return err
		},
	}
	cmd.Flags().StringVar(&labels, "labels", "", "comma-separated labels, such as region=east,tier=prod")
	return cmd
}

func newFleetListCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List registered hubs",
		Example: `  ocloud fleet list`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			fleet, err := ocloud.LoadFleet(fleetPath(opts))
			if err != nil {
				return err
			}
			if done, err := printStructured(cmd, fleet.Hubs); done {
				return err
			}
			rows := make([][]string, 0, len(fleet.Hubs))
			for _, hub := range fleet.Hubs {
				rows = append(rows, []string{hub.Name, hub.Kubeconfig, dash(hub.Context), formatLabels(hub.Labels)})
			}
			if len(rows) == 0 {
				rows = append(rows, []string{"(none)", "-", "-", "-"})
			}
			return cliout.PrintTable(cmd.OutOrStdout(), []string{"NAME", "KUBECONFIG", "CONTEXT", "LABELS"}, rows)
		},
	}
}

func newFleetShowCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:     "show NAME",
		Short:   "Show one registered hub",
		Example: `  ocloud fleet show hub-a`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			fleet, err := ocloud.LoadFleet(fleetPath(opts))
			if err != nil {
				return err
			}
			hub, ok := fleet.Get(args[0])
			if !ok {
				return fmt.Errorf("hub %q is not registered", args[0])
			}
			if done, err := printStructured(cmd, hub); done {
				return err
			}
			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(out, "name: %s\nkubeconfig: %s\ncontext: %s\ncaFile: %s\nlabels: %s\n",
				hub.Name, hub.Kubeconfig, dash(hub.Context), dash(hub.CAFile), formatLabels(hub.Labels))
			return nil
		},
	}
}

func newFleetRemoveCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:     "remove NAME",
		Short:   "Remove a registered hub",
		Example: `  ocloud fleet remove hub-a`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path := fleetPath(opts)
			fleet, err := ocloud.LoadFleet(path)
			if err != nil {
				return err
			}
			if err := fleet.Remove(args[0]); err != nil {
				return err
			}
			if err := fleet.Save(path); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "removed hub %s\n", args[0])
			return err
		},
	}
}

func newFleetStatusCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show O-Cloud Manager and ACM status for selected hubs",
		Example: `  ocloud fleet status --selector tier=prod
  ocloud fleet status -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			report, err := runFanout(cmd, opts, func(ctx context.Context, _ ocloud.Hub, clients *kube.Clients) ocloud.TargetResult {
				info, err := ocloud.GatherHub(ctx, clients, ocloud.DefaultOCMNamespace)
				if err != nil {
					return ocloud.TargetResult{Status: ocloud.ResultError, Error: err.Error(), Err: err}
				}
				detail := fmt.Sprintf("ocm=%s acm=%s", dash(info.OCloudManager.Version), dash(info.ACM.Version))
				if info.Inventory != nil {
					detail += fmt.Sprintf(" inventoryReady=%t", info.Inventory.Ready)
				}
				return ocloud.TargetResult{Status: ocloud.ResultPass, Detail: detail, Data: info}
			})
			if err != nil {
				return err
			}
			return finishFanout(cmd, report)
		},
	}
}

func newFleetDoctorCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Run hub doctor checks on selected hubs",
		Example: `  ocloud fleet doctor --selector tier=prod
  ocloud fleet doctor --all-hubs --max-parallel 8`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			report, err := runFleetDoctor(cmd, opts, "")
			if err != nil {
				return err
			}
			return finishFanout(cmd, report)
		},
	}
}

func newFleetACMHealthCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:     "acm-health",
		Short:   "Run ACM health checks on selected hubs",
		Example: `  ocloud fleet acm-health --selector tier=prod`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			report, err := runFanout(cmd, opts, func(ctx context.Context, _ ocloud.Hub, clients *kube.Clients) ocloud.TargetResult {
				return checkTargetResult(ocloud.ACMHealth(ctx, clients))
			})
			if err != nil {
				return err
			}
			return finishFanout(cmd, report)
		},
	}
}

func runFleetDoctor(cmd *cobra.Command, opts *options, namespace string) (ocloud.FanoutResult, error) {
	return runFanout(cmd, opts, func(ctx context.Context, _ ocloud.Hub, clients *kube.Clients) ocloud.TargetResult {
		return checkTargetResult(ocloud.Doctor(ctx, clients, ocloud.DoctorOptions{OCMNamespace: namespace}))
	})
}

func checkTargetResult(checks []ocloud.Check) ocloud.TargetResult {
	fails, warns := ocloud.CheckCounts(checks)
	status := ocloud.ResultPass
	if fails > 0 {
		status = ocloud.ResultFail
	}
	return ocloud.TargetResult{
		Status: status,
		Checks: checks,
		Detail: fmt.Sprintf("%d checks, %d fail, %d warn", len(checks), fails, warns),
	}
}

func fanoutRequested(opts *options) bool {
	return opts.allHubs || len(opts.hubNames) > 0 || opts.hubSelector != ""
}

func selectedHubs(opts *options) ([]ocloud.Hub, string, error) {
	path := fleetPath(opts)
	fleet, err := ocloud.LoadFleet(path)
	if err != nil {
		return nil, path, err
	}
	hubs, err := fleet.Select(opts.hubSelector)
	if err != nil {
		return nil, path, err
	}
	if len(opts.hubNames) > 0 {
		wanted := map[string]bool{}
		for _, name := range opts.hubNames {
			wanted[name] = true
			if _, ok := fleet.Get(name); !ok {
				return nil, path, fmt.Errorf("hub %q is not registered", name)
			}
		}
		filtered := hubs[:0]
		for _, hub := range hubs {
			if wanted[hub.Name] {
				filtered = append(filtered, hub)
			}
		}
		hubs = filtered
	}
	if len(hubs) == 0 {
		return nil, path, fmt.Errorf("no hubs selected")
	}
	for i := range hubs {
		hubs[i].Kubeconfig = ocloud.ResolveHubPath(path, hubs[i].Kubeconfig)
		hubs[i].CAFile = ocloud.ResolveHubPath(path, hubs[i].CAFile)
	}
	return hubs, path, nil
}

func runFanout(cmd *cobra.Command, opts *options, fn func(context.Context, ocloud.Hub, *kube.Clients) ocloud.TargetResult) (ocloud.FanoutResult, error) {
	hubs, _, err := selectedHubs(opts)
	if err != nil {
		return ocloud.FanoutResult{}, err
	}
	return ocloud.Fanout(cmd.Context(), hubs, ocloud.FanoutOptions{
		MaxParallel: opts.maxParallel,
		Timeout:     opts.hubTimeout,
		Retries:     2,
	}, func(_ context.Context, hub ocloud.Hub) (*kube.Clients, error) {
		return newClients(hub.Kubeconfig, hub.Context, hub.CAFile)
	}, func(ctx context.Context, hub ocloud.Hub, clients *kube.Clients) ocloud.TargetResult {
		return fn(ctx, hub, clients)
	}), nil
}

func finishFanout(cmd *cobra.Command, report ocloud.FanoutResult) error {
	if err := printFanout(cmd, report); err != nil {
		return err
	}
	switch report.ExitCode() {
	case 1:
		return fmt.Errorf("%d hub(s) could not be reached", report.Summary.Errors)
	case 2:
		cmd.Root().SilenceErrors = true
		return &exitError{code: 2, err: errFleetChecksFailed}
	}
	return nil
}

func printFanout(cmd *cobra.Command, report ocloud.FanoutResult) error {
	if done, err := printStructured(cmd, report); done {
		return err
	}
	rows := make([][]string, 0, len(report.Results))
	for _, name := range report.SortedHubNames() {
		result := report.Results[name]
		detail := result.Detail
		if result.Error != "" {
			detail = result.Error
		}
		rows = append(rows, []string{name, result.Status, dash(detail)})
	}
	if len(rows) == 0 {
		rows = append(rows, []string{"(none)", "-", "-"})
	}
	if err := cliout.PrintTable(cmd.OutOrStdout(), []string{"HUB", "STATUS", "DETAIL"}, rows); err != nil {
		return err
	}
	_, err := fmt.Fprintf(cmd.ErrOrStderr(), "aggregate: %d passed, %d failed, %d errors\n",
		report.Summary.Passed, report.Summary.Failed, report.Summary.Errors)
	return err
}

func formatLabels(labels map[string]string) string {
	if len(labels) == 0 {
		return "-"
	}
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, key+"="+labels[key])
	}
	return strings.Join(parts, ",")
}
