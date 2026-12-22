package cmd

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/spf13/cobra"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

var errDriftDetected = errors.New("drift detected")

func newDriftCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "drift",
		Short:   "Detect desired-vs-live and cross-hub drift",
		Example: `  ocloud drift hubs --baseline hub-a --selector tier=prod`,
	}
	cmd.AddCommand(newDriftHubsCommand(opts))
	return cmd
}

func newDriftHubsCommand(opts *options) *cobra.Command {
	var (
		baseline string
		ignore   []string
	)
	cmd := &cobra.Command{
		Use:   "hubs",
		Short: "Compare hub inventory and configuration against a baseline hub",
		Long: `Collect a normalized snapshot from each selected hub and compare it with
the named baseline. Site-local paths (context, serverVersion,
inventory.ingressHost and spokes) are ignored by default; --ignore adds more.

Exit status is 0 when no drift is found, 2 when drift is found, and 1 when a
hub cannot be collected.`,
		Example: `  ocloud drift hubs --baseline hub-a --selector tier=prod
  ocloud drift hubs --baseline hub-a --ignore inventory.cloudID -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			path := fleetPath(opts)
			fleet, err := ocloud.LoadFleet(path)
			if err != nil {
				return err
			}
			baselineHub, ok := fleet.Get(baseline)
			if !ok {
				return fmt.Errorf("baseline hub %q is not registered", baseline)
			}
			baselineClients, err := newClients(
				ocloud.ResolveHubPath(path, baselineHub.Kubeconfig),
				baselineHub.Context,
				ocloud.ResolveHubPath(path, baselineHub.CAFile),
			)
			if err != nil {
				return err
			}
			baselineValues, err := ocloud.CollectHubSnapshot(cmd.Context(), baselineClients)
			if err != nil {
				return fmt.Errorf("collecting baseline hub %s: %w", baseline, err)
			}
			fanout, err := runFanout(cmd, opts, func(ctx context.Context, _ ocloud.Hub, clients *kube.Clients) ocloud.TargetResult {
				snapshot, err := ocloud.CollectHubSnapshot(ctx, clients)
				if err != nil {
					return ocloud.TargetResult{Status: ocloud.ResultFail, Error: err.Error()}
				}
				return ocloud.TargetResult{Status: ocloud.ResultPass, Data: snapshot}
			})
			if err != nil {
				return err
			}
			targets := map[string]map[string]string{}
			errorsByHub := map[string]string{}
			for name, result := range fanout.Results {
				if snapshot, ok := result.Data.(map[string]string); ok {
					targets[name] = snapshot
					continue
				}
				if result.Error != "" {
					errorsByHub[name] = result.Error
				}
			}
			report := ocloud.CompareHubSnapshots(baseline, baselineValues, targets, ignore)
			for name, message := range errorsByHub {
				report.Results[name] = ocloud.DriftResult{
					Hub:              name,
					Ignored:          append([]string(nil), report.Results[baseline].Ignored...),
					CollectionErrors: []string{message},
				}
			}
			report = ocloud.NewDriftReport(report.Results)
			if err := printDriftReport(cmd, report, "HUB"); err != nil {
				return err
			}
			return driftExit(cmd, report)
		},
	}
	cmd.Flags().StringVar(&baseline, "baseline", "", "registered hub to compare against (required)")
	cmd.Flags().StringSliceVar(&ignore, "ignore", nil, "additional logical paths to ignore (repeatable or comma-separated)")
	_ = cmd.MarkFlagRequired("baseline")
	return cmd
}

func newProvisionDriftCommand(opts *options) *cobra.Command {
	var (
		file    string
		all     bool
		fix     bool
		confirm bool
		ignore  []string
	)
	cmd := &cobra.Command{
		Use:   "drift [UUID]",
		Short: "Report desired-vs-live drift for one or all ProvisioningRequests",
		Long: `Compare a request with a desired values file or full manifest, and check
live template, hardware-profile and infrastructure references. With --all,
check every request on the hub without a desired file.

--fix is limited to metadata labels/annotations and hardware-profile
references, shows a Day 2 plan and requires --confirm. It never changes
clusterInstanceParameters or other provisioning parameters.

Exit status is 0 when no drift is found, 2 when drift is found, and 1 for
collection or command errors.`,
		Example: `  ocloud provision drift <uuid> -f desired.yaml
  ocloud provision drift <uuid> -f desired.yaml --fix --confirm
  ocloud provision drift --all -o json`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if all && len(args) > 0 {
				return fmt.Errorf("--all takes no UUID")
			}
			if !all && len(args) == 0 {
				return fmt.Errorf("a UUID is required unless --all is set")
			}
			if all && file != "" {
				return fmt.Errorf("--all cannot use a desired file")
			}
			if fix && (all || file == "") {
				return fmt.Errorf("--fix requires one UUID and a desired file")
			}
			if confirm && !fix {
				return fmt.Errorf("--confirm requires --fix")
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			if all {
				report, err := allRequestDrift(cmd, clients, opts, ignore)
				if err != nil {
					return err
				}
				if err := printDriftReport(cmd, report, "REQUEST"); err != nil {
					return err
				}
				return driftExit(cmd, report)
			}

			id := args[0]
			var desired *unstructured.Unstructured
			if file != "" {
				desired, err = ocloud.LoadDesiredRequest(file, id)
				if err != nil {
					return err
				}
			}
			result := ocloud.CollectLocalDrift(cmd.Context(), clients.Dyn, id, desired, ignore)
			report := ocloud.NewDriftReport(map[string]ocloud.DriftResult{id: result})
			if fix {
				plan, fixErr := ocloud.ApplyFixPlan(cmd.Context(), clients.Dyn, id, desired, result.ResourceVersion, ignore, confirm)
				if plan != nil {
					report.FixPlan = plan
				}
				if fixErr != nil {
					if err := printDriftReport(cmd, report, "REQUEST"); err != nil {
						return err
					}
					return fixErr
				}
				if plan != nil && plan.HasChanges() {
					result = ocloud.CollectLocalDrift(cmd.Context(), clients.Dyn, id, desired, ignore)
					report = ocloud.NewDriftReport(map[string]ocloud.DriftResult{id: result})
					report.FixPlan = plan
				}
			}
			if err := printDriftReport(cmd, report, "REQUEST"); err != nil {
				return err
			}
			return driftExit(cmd, report)
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "desired pr-values.yaml or ProvisioningRequest manifest")
	cmd.Flags().BoolVar(&all, "all", false, "check every ProvisioningRequest on the hub")
	cmd.Flags().BoolVar(&fix, "fix", false, "apply safe fixes (labels, annotations, hardware-profile references)")
	cmd.Flags().BoolVar(&confirm, "confirm", false, "confirm applying --fix")
	cmd.Flags().StringSliceVar(&ignore, "ignore", nil, "logical paths to ignore (repeatable or comma-separated)")
	return cmd
}

func allRequestDrift(cmd *cobra.Command, clients *kube.Clients, opts *options, ignore []string) (ocloud.DriftReport, error) {
	list, err := clients.Dyn.Resource(kube.GVRProvisioningRequest).List(cmd.Context(), metav1.ListOptions{})
	if err != nil {
		return ocloud.DriftReport{}, fmt.Errorf("listing ProvisioningRequests: %w", err)
	}
	hubs := make([]ocloud.Hub, 0, len(list.Items))
	for i := range list.Items {
		hubs = append(hubs, ocloud.Hub{Name: list.Items[i].GetName()})
	}
	fanout := ocloud.Fanout(cmd.Context(), hubs, ocloud.FanoutOptions{
		MaxParallel: opts.maxParallel,
		Timeout:     opts.hubTimeout,
	}, func(context.Context, ocloud.Hub) (*kube.Clients, error) {
		return clients, nil
	}, func(ctx context.Context, hub ocloud.Hub, _ *kube.Clients) ocloud.TargetResult {
		result := ocloud.CollectLocalDrift(ctx, clients.Dyn, hub.Name, nil, ignore)
		status := ocloud.ResultPass
		if len(result.Findings) > 0 {
			status = ocloud.ResultFail
		}
		return ocloud.TargetResult{
			Hub:    hub.Name,
			Status: status,
			Data:   result,
			Error:  strings.Join(result.CollectionErrors, "; "),
		}
	})
	results := make(map[string]ocloud.DriftResult, len(fanout.Results))
	for name, target := range fanout.Results {
		if result, ok := target.Data.(ocloud.DriftResult); ok {
			results[name] = result
			continue
		}
		results[name] = ocloud.DriftResult{
			Request:          name,
			CollectionErrors: []string{target.Error},
		}
	}
	return ocloud.NewDriftReport(results), nil
}

func printDriftReport(cmd *cobra.Command, report ocloud.DriftReport, keyHeader string) error {
	if done, err := printStructured(cmd, report); done {
		return err
	}
	if report.FixPlan != nil {
		if err := printPlan(cmd, report.FixPlan); err != nil {
			return err
		}
	}
	var rows [][]string
	for _, key := range report.SortedResultKeys() {
		result := report.Results[key]
		for _, finding := range result.Findings {
			rows = append(rows, []string{
				key,
				finding.Object,
				finding.Path,
				displayValue(finding.Desired),
				displayValue(finding.Live),
				finding.Severity,
			})
		}
		for _, message := range result.CollectionErrors {
			rows = append(rows, []string{key, "collection", "-", "-", message, "error"})
		}
	}
	if len(rows) == 0 {
		rows = append(rows, []string{"(none)", "-", "-", "-", "-", "-"})
	}
	return cliout.PrintTable(cmd.OutOrStdout(), []string{keyHeader, "OBJECT", "PATH", "DESIRED", "LIVE", "SEVERITY"}, rows)
}

func displayValue(value any) string {
	if value == nil {
		return "-"
	}
	return fmt.Sprint(value)
}

func driftExit(cmd *cobra.Command, report ocloud.DriftReport) error {
	switch report.ExitCode() {
	case 1:
		return fmt.Errorf("%d target(s) had collection errors", report.Summary.Errors)
	case 2:
		cmd.Root().SilenceErrors = true
		return &exitError{code: 2, err: errDriftDetected}
	default:
		return nil
	}
}
