package cmd

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

type rolloutCLIOptions struct {
	dir             string
	id              string
	fleetLabel      string
	targetsFile     string
	templateVersion string
	valuesFile      string
	waves           string
	maxFailures     int
	dryRun          bool
	confirm         bool
}

func newRolloutCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "rollout",
		Short:   "Run canary rollouts across a fleet",
		Example: `  ocloud rollout upgrade --fleet prod --template-version v5-0-3 --waves 3,20%,100% --max-failures 1 --dry-run`,
	}
	cmd.AddCommand(
		newRolloutUpgradeCommand(opts),
		newRolloutStatusCommand(opts),
		newRolloutAbortCommand(opts),
		newRolloutResumeCommand(opts),
	)
	return cmd
}

func rolloutFlags(cmd *cobra.Command, ro *rolloutCLIOptions) {
	cmd.Flags().StringVar(&ro.fleetLabel, "fleet", "", "hub label value for fleet=<value> selection")
	cmd.Flags().StringVar(&ro.targetsFile, "targets-file", "", "ordered file of hub names, one per line")
	cmd.Flags().StringVar(&ro.templateVersion, "template-version", "", "ClusterTemplate version for an upgrade rollout")
	cmd.Flags().StringVarP(&ro.valuesFile, "file", "f", "", "values file with templateParameters for an update rollout")
	cmd.Flags().StringVar(&ro.waves, "waves", "100%", "wave sizes as counts or percentages, such as 3,20%,100%")
	cmd.Flags().IntVar(&ro.maxFailures, "max-failures", 0, "stop scheduling after this many failures")
	cmd.Flags().BoolVar(&ro.dryRun, "dry-run", false, "render every target's wave and plan without writing")
	cmd.Flags().BoolVar(&ro.confirm, "confirm", false, "confirm applying the rollout")
	cmd.Flags().StringVar(&ro.dir, "rollout-dir", "", "rollout state directory (default .ocloud/rollouts)")
	cmd.Flags().StringVar(&ro.id, "id", "", "rollout ID (default: generated)")
}

func rolloutOperation(ro rolloutCLIOptions) (string, error) {
	switch {
	case ro.templateVersion != "" && ro.valuesFile != "":
		return "", fmt.Errorf("use only one of --template-version and -f")
	case ro.templateVersion != "":
		return "upgrade", nil
	case ro.valuesFile != "":
		return "update", nil
	default:
		return "", fmt.Errorf("one of --template-version or -f is required")
	}
}

func newRolloutUpgradeCommand(opts *options) *cobra.Command {
	var ro rolloutCLIOptions
	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "Roll a template-version or values change across a fleet",
		Long: `Select hubs, expand them into waves, preview a Day 2 plan per target, and
apply in controlled waves. --dry-run writes no state and makes no cluster
changes. A real run requires --confirm and stores mode-0600 state under
.ocloud/rollouts/<id>/.

The failure budget stops scheduling new targets once it is exceeded;
already in-flight targets finish and remaining targets are aborted. A
rollout does not roll back applied changes.`,
		Example: `  ocloud rollout upgrade --fleet prod --template-version v5-0-3 --waves 3,20%,100% --max-failures 1 --dry-run
  ocloud rollout upgrade --selector tier=prod -f params.yaml --waves 2,100% --confirm`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			operation, err := rolloutOperation(ro)
			if err != nil {
				return err
			}
			fleet, err := ocloud.LoadFleet(fleetPath(opts))
			if err != nil {
				return err
			}
			targets, err := ocloud.SelectRolloutTargets(fleet, opts.hubSelector, ro.fleetLabel, ro.targetsFile)
			if err != nil {
				return err
			}
			waves, err := ocloud.ExpandWaves(ro.waves, targets)
			if err != nil {
				return err
			}
			if ro.dryRun {
				return rolloutDryRun(cmd, opts, ro, operation, targets, waves)
			}
			if !ro.confirm {
				return fmt.Errorf("refusing to run a rollout without --confirm (or use --dry-run)")
			}
			id := ro.id
			if id == "" {
				id = uuid.NewString()
			}
			dir := rolloutDir(ro)
			now := time.Now().UTC()
			rollout := &ocloud.Rollout{
				Schema:          ocloud.RolloutSchema,
				ID:              id,
				Operation:       operation,
				TemplateVersion: ro.templateVersion,
				ValuesFile:      ro.valuesFile,
				Status:          ocloud.RolloutStatusPending,
				MaxFailures:     ro.maxFailures,
				CreatedAt:       now,
				UpdatedAt:       now,
				Waves:           waves,
				Targets:         map[string]*ocloud.RolloutTarget{},
			}
			for _, wave := range waves {
				for _, hub := range wave.Targets {
					rollout.Targets[hub] = &ocloud.RolloutTarget{Hub: hub, Wave: wave.Index, State: ocloud.RolloutPending}
				}
			}
			unlock, err := ocloud.LockRollout(dir, id)
			if err != nil {
				return err
			}
			defer unlock()
			if err := ocloud.SaveRollout(rolloutStateDir(dir), rollout); err != nil {
				return err
			}
			return executeRollout(cmd, opts, ro, rollout, false)
		},
	}
	rolloutFlags(cmd, &ro)
	return cmd
}

func rolloutDir(ro rolloutCLIOptions) string {
	return rolloutStateDir(ro.dir)
}

func rolloutStateDir(dir string) string {
	if dir != "" {
		return dir
	}
	return ocloud.RolloutDir()
}

func rolloutDryRun(cmd *cobra.Command, opts *options, ro rolloutCLIOptions, operation string, targets []string, waves []ocloud.RolloutWave) error {
	rollout := &ocloud.Rollout{
		Schema:      ocloud.RolloutSchema,
		ID:          ro.id,
		Operation:   operation,
		Status:      ocloud.RolloutStatusPending,
		MaxFailures: ro.maxFailures,
		Waves:       waves,
		Targets:     map[string]*ocloud.RolloutTarget{},
	}
	for _, wave := range waves {
		for _, hub := range wave.Targets {
			rollout.Targets[hub] = &ocloud.RolloutTarget{Hub: hub, Wave: wave.Index, State: ocloud.RolloutPending}
		}
	}
	hubs, err := rolloutHubs(opts, targets)
	if err != nil {
		return err
	}
	fanout := ocloud.Fanout(cmd.Context(), hubs, ocloud.FanoutOptions{
		MaxParallel: opts.maxParallel,
		Timeout:     opts.hubTimeout,
		Retries:     2,
	}, func(_ context.Context, hub ocloud.Hub) (*kube.Clients, error) {
		return newClients(hub.Kubeconfig, hub.Context, hub.CAFile)
	}, func(ctx context.Context, hub ocloud.Hub, clients *kube.Clients) ocloud.TargetResult {
		target, err := ocloud.PlanRolloutTarget(ctx, clients.Dyn, hub.Name, ocloud.RolloutOptions{
			Operation:       operation,
			TemplateVersion: ro.templateVersion,
			ValuesFile:      ro.valuesFile,
		})
		if err != nil {
			return ocloud.TargetResult{Hub: hub.Name, Status: ocloud.ResultError, Error: err.Error(), Err: err}
		}
		return ocloud.TargetResult{Hub: hub.Name, Status: ocloud.ResultPass, Data: target}
	})
	for name, result := range fanout.Results {
		if target, ok := result.Data.(*ocloud.RolloutTarget); ok {
			rollout.Targets[name] = target
			continue
		}
		rollout.Targets[name].State = ocloud.RolloutFailed
		rollout.Targets[name].Error = ocloud.RedactRolloutError(errors.New(result.Error))
	}
	result := &ocloud.RolloutResult{Rollout: rollout, DryRun: true}
	if err := printRollout(cmd, result); err != nil {
		return err
	}
	if fanout.Summary.Errors > 0 {
		return fmt.Errorf("%d target(s) could not be planned", fanout.Summary.Errors)
	}
	return nil
}

func rolloutHubs(opts *options, names []string) ([]ocloud.Hub, error) {
	path := fleetPath(opts)
	fleet, err := ocloud.LoadFleet(path)
	if err != nil {
		return nil, err
	}
	hubs := make([]ocloud.Hub, 0, len(names))
	for _, name := range names {
		hub, ok := fleet.Get(name)
		if !ok {
			return nil, fmt.Errorf("hub %q is not registered", name)
		}
		hub.Kubeconfig = ocloud.ResolveHubPath(path, hub.Kubeconfig)
		hub.CAFile = ocloud.ResolveHubPath(path, hub.CAFile)
		hubs = append(hubs, hub)
	}
	return hubs, nil
}

func executeRollout(cmd *cobra.Command, opts *options, ro rolloutCLIOptions, rollout *ocloud.Rollout, resume bool) error {
	dir := rolloutDir(ro)
	// Plan (or re-plan) the targets. Resume checks the stored plan hash so a
	// changed live object cannot be mutated under an old review.
	planTargets := map[string]bool{}
	for name, target := range rollout.Targets {
		if resume {
			if target.State == ocloud.RolloutPending || target.State == ocloud.RolloutAborted {
				planTargets[name] = true
			}
			continue
		}
		planTargets[name] = true
	}
	if len(planTargets) > 0 {
		hubs, err := rolloutHubs(opts, rolloutTargetNames(rollout, planTargets))
		if err != nil {
			return err
		}
		fanout := ocloud.Fanout(cmd.Context(), hubs, ocloud.FanoutOptions{
			MaxParallel: opts.maxParallel,
			Timeout:     opts.hubTimeout,
			Retries:     2,
		}, func(_ context.Context, hub ocloud.Hub) (*kube.Clients, error) {
			return newClients(hub.Kubeconfig, hub.Context, hub.CAFile)
		}, func(ctx context.Context, hub ocloud.Hub, clients *kube.Clients) ocloud.TargetResult {
			target, err := ocloud.PlanRolloutTarget(ctx, clients.Dyn, hub.Name, ocloud.RolloutOptions{
				Operation:       rollout.Operation,
				TemplateVersion: rollout.TemplateVersion,
				ValuesFile:      rollout.ValuesFile,
			})
			if err != nil {
				return ocloud.TargetResult{Hub: hub.Name, Status: ocloud.ResultError, Error: err.Error(), Err: err}
			}
			return ocloud.TargetResult{Hub: hub.Name, Status: ocloud.ResultPass, Data: target}
		})
		for name := range planTargets {
			result := fanout.Results[name]
			target := rollout.Targets[name]
			if planned, ok := result.Data.(*ocloud.RolloutTarget); ok {
				if resume && target.PlanHash != "" && planned.PlanHash != target.PlanHash {
					target.State = ocloud.RolloutFailed
					target.Error = "live plan no longer matches the reviewed plan"
					continue
				}
				target.Plan = planned.Plan
				target.PlanHash = planned.PlanHash
				target.State = ocloud.RolloutPending
				continue
			}
			target.State = ocloud.RolloutFailed
			target.Error = ocloud.RedactRolloutError(errors.New(result.Error))
		}
		if err := ocloud.SaveRollout(rolloutStateDir(dir), rollout); err != nil {
			return err
		}
		if fanout.Summary.Errors > 0 {
			rollout.Status = ocloud.RolloutStatusFailed
			_ = ocloud.SaveRollout(dir, rollout)
			return fmt.Errorf("%d target(s) could not be planned", fanout.Summary.Errors)
		}
	}

	rollout.Status = ocloud.RolloutStatusRunning
	if err := ocloud.SaveRollout(rolloutStateDir(dir), rollout); err != nil {
		return err
	}
	for i := range rollout.Waves {
		wave := &rollout.Waves[i]
		if current, err := ocloud.LoadRollout(dir, rollout.ID); err == nil && current.Status == ocloud.RolloutStatusAborted {
			rollout.Status = ocloud.RolloutStatusAborted
			abortPendingTargets(rollout)
			break
		}
		names := make([]string, 0, len(wave.Targets))
		for _, name := range wave.Targets {
			if rollout.Targets[name] != nil && rollout.Targets[name].State == ocloud.RolloutPending {
				names = append(names, name)
			}
		}
		if len(names) == 0 {
			wave.Status = ocloud.RolloutPassed
			continue
		}
		waveHubs, err := rolloutHubs(opts, names)
		if err != nil {
			return err
		}
		ocloud.Fanout(cmd.Context(), waveHubs, ocloud.FanoutOptions{
			MaxParallel: opts.maxParallel,
			Timeout:     opts.hubTimeout,
		}, func(_ context.Context, hub ocloud.Hub) (*kube.Clients, error) {
			return newClients(hub.Kubeconfig, hub.Context, hub.CAFile)
		}, func(ctx context.Context, hub ocloud.Hub, clients *kube.Clients) ocloud.TargetResult {
			target := rollout.Targets[hub.Name]
			now := time.Now().UTC()
			target.State = ocloud.RolloutApplying
			target.StartedAt = &now
			err := ocloud.ApplyRolloutTarget(ctx, clients.Dyn, target, ocloud.RolloutOptions{
				Operation:       rollout.Operation,
				TemplateVersion: rollout.TemplateVersion,
				ValuesFile:      rollout.ValuesFile,
			})
			finished := time.Now().UTC()
			target.FinishedAt = &finished
			if err != nil {
				target.State = ocloud.RolloutFailed
				target.Error = ocloud.RedactRolloutError(err)
				return ocloud.TargetResult{Hub: hub.Name, Status: ocloud.ResultFail, Error: target.Error}
			}
			return ocloud.TargetResult{Hub: hub.Name, Status: ocloud.ResultPass}
		})
		waveFailed := false
		for _, name := range names {
			if rollout.Targets[name].State == ocloud.RolloutFailed {
				waveFailed = true
			}
		}
		if waveFailed {
			wave.Status = ocloud.RolloutFailed
		} else {
			wave.Status = ocloud.RolloutPassed
		}
		failures := rolloutFailures(rollout)
		if rollout.MaxFailures >= 0 && failures > rollout.MaxFailures {
			abortPendingTargets(rollout)
			rollout.Status = ocloud.RolloutStatusFailed
			_ = ocloud.SaveRollout(dir, rollout)
			break
		}
		if err := ocloud.SaveRollout(rolloutStateDir(dir), rollout); err != nil {
			return err
		}
	}
	if rollout.Status == ocloud.RolloutStatusRunning {
		if rolloutFailures(rollout) > 0 {
			rollout.Status = ocloud.RolloutStatusFailed
		} else {
			rollout.Status = ocloud.RolloutStatusCompleted
		}
	}
	if err := ocloud.SaveRollout(rolloutStateDir(dir), rollout); err != nil {
		return err
	}
	return printRollout(cmd, &ocloud.RolloutResult{Rollout: rollout})
}

func rolloutTargetNames(rollout *ocloud.Rollout, include map[string]bool) []string {
	names := make([]string, 0, len(include))
	for name := range include {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		a, b := rollout.Targets[names[i]], rollout.Targets[names[j]]
		if a.Wave != b.Wave {
			return a.Wave < b.Wave
		}
		return a.Hub < b.Hub
	})
	return names
}

func rolloutFailures(rollout *ocloud.Rollout) int {
	failures := 0
	for _, target := range rollout.Targets {
		if target.State == ocloud.RolloutFailed {
			failures++
		}
	}
	return failures
}

func abortPendingTargets(rollout *ocloud.Rollout) {
	for _, target := range rollout.Targets {
		if target.State == ocloud.RolloutPending || target.State == ocloud.RolloutPlanning {
			target.State = ocloud.RolloutAborted
		}
	}
}

func newRolloutStatusCommand(_ *options) *cobra.Command {
	var dir string
	cmd := &cobra.Command{
		Use:     "status ID",
		Short:   "Show a rollout's durable state",
		Example: `  ocloud rollout status <id> -o json`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			rollout, err := ocloud.LoadRollout(rolloutStateDir(dir), args[0])
			if err != nil {
				return err
			}
			return printRollout(cmd, &ocloud.RolloutResult{Rollout: rollout})
		},
	}
	cmd.Flags().StringVar(&dir, "rollout-dir", "", "rollout state directory (default .ocloud/rollouts)")
	return cmd
}

func newRolloutAbortCommand(_ *options) *cobra.Command {
	var dir string
	cmd := &cobra.Command{
		Use:   "abort ID",
		Short: "Durably stop a rollout before its next wave",
		Long: `Mark the rollout aborted and its pending targets aborted. A running
controller observes the abort before scheduling the next wave; targets already
in flight finish.`,
		Example: `  ocloud rollout abort <id>`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			rollout, err := ocloud.LoadRollout(rolloutStateDir(dir), args[0])
			if err != nil {
				return err
			}
			rollout.Status = ocloud.RolloutStatusAborted
			abortPendingTargets(rollout)
			if err := ocloud.SaveRollout(rolloutStateDir(dir), rollout); err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "rollout %s aborted\n", args[0])
			return err
		},
	}
	cmd.Flags().StringVar(&dir, "rollout-dir", "", "rollout state directory (default .ocloud/rollouts)")
	return cmd
}

func newRolloutResumeCommand(opts *options) *cobra.Command {
	var (
		dir     string
		confirm bool
	)
	cmd := &cobra.Command{
		Use:   "resume ID",
		Short: "Resume pending or aborted targets after an interruption",
		Long: `Resume only pending or aborted targets. Each target's live Day 2 plan is
recomputed and must match the stored plan hash; a changed plan is refused.
Requires --confirm.`,
		Example: `  ocloud rollout resume <id> --confirm`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !confirm {
				return fmt.Errorf("refusing to resume without --confirm")
			}
			rollout, err := ocloud.LoadRollout(rolloutStateDir(dir), args[0])
			if err != nil {
				return err
			}
			unlock, err := ocloud.LockRollout(rolloutStateDir(dir), args[0])
			if err != nil {
				return err
			}
			defer unlock()
			ro := rolloutCLIOptions{
				dir:             dir,
				id:              args[0],
				templateVersion: rollout.TemplateVersion,
				valuesFile:      rollout.ValuesFile,
				maxFailures:     rollout.MaxFailures,
				confirm:         true,
			}
			return executeRollout(cmd, opts, ro, rollout, true)
		},
	}
	cmd.Flags().StringVar(&dir, "rollout-dir", "", "rollout state directory (default .ocloud/rollouts)")
	cmd.Flags().BoolVar(&confirm, "confirm", false, "confirm resuming the rollout")
	return cmd
}

func printRollout(cmd *cobra.Command, result *ocloud.RolloutResult) error {
	if done, err := printStructured(cmd, result); done {
		return err
	}
	rollout := result.Rollout
	out := cmd.OutOrStdout()
	_, _ = fmt.Fprintf(out, "rollout %s: %s (%s)\n", rollout.ID, rollout.Status, rollout.Operation)
	rows := make([][]string, 0, len(rollout.Targets))
	for _, name := range ocloud.RolloutTargetOrder(rollout) {
		target := rollout.Targets[name]
		rows = append(rows, []string{
			fmt.Sprint(target.Wave), target.Hub, string(target.State),
			fmt.Sprint(target.Attempts), dash(target.Error),
		})
	}
	if len(rows) == 0 {
		rows = append(rows, []string{"-", "(none)", "-", "0", "-"})
	}
	if err := cliout.PrintTable(out, []string{"WAVE", "HUB", "STATE", "ATTEMPTS", "ERROR"}, rows); err != nil {
		return err
	}
	if result.DryRun {
		for _, name := range ocloud.RolloutTargetOrder(rollout) {
			target := rollout.Targets[name]
			if target.Plan == nil {
				continue
			}
			_, _ = fmt.Fprintf(out, "\nplan for %s:\n", name)
			if err := printPlan(cmd, target.Plan); err != nil {
				return err
			}
		}
	}
	return nil
}
