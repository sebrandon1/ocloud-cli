package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/o2"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newTestCommand(opts *options, cliVersion string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "test",
		Short: "Run a provisioning scenario end to end, and clean up after it",
		Example: `  ocloud test run -f examples/provision-values.yaml
  ocloud test cleanup --dry-run`,
	}
	cmd.AddCommand(newTestRunCommand(opts, cliVersion), newTestCleanupCommand(opts))
	return cmd
}

func newTestRunCommand(opts *options, cliVersion string) *cobra.Command {
	var (
		file     string
		save     string
		junit    string
		evidence string
		skipO2   bool
		sopts    ocloud.ScenarioOptions
		vflags   verifyFlags
		o2opts   o2Options
	)
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Provision a cluster, check it, and delete it again",
		Long: `Run the whole provisioning path from one values file (the same file
` + "`provision create -f`" + ` reads; it names the ClusterTemplate):

  1. create the ProvisioningRequest, labeled ` + ocloud.ScenarioLabel + `
  2. follow it through validation, hardware, install and post-provisioning
  3. run ` + "`verify cluster`" + ` and ` + "`o2 smoke`" + `
  4. delete the request and wait until its hosts are available again

It refuses a cluster that already has a request, so every run starts clean.
Each step prints PASS, FAIL or SKIP with its time. The run stops at the first
failure, leaves the request in place for debugging and exits non-zero; ` + "`test\ncleanup`" + ` removes it later. --keep leaves a passing cluster in place too.

--save FILE writes the report as YAML.`,
		Example: `  ocloud test run -f examples/provision-values.yaml
  ocloud test run -f examples/provision-values.yaml --keep --save run.yaml
  ocloud test run -f examples/provision-values.yaml --junit report.xml --evidence ./evidence
  ocloud test run -f examples/provision-values.yaml --skip-o2 --timeout 2h`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			values, err := ocloud.LoadProvisionValues(file)
			if err != nil {
				return err
			}
			vopts, err := vflags.options()
			if err != nil {
				return err
			}
			if !skipO2 {
				if err := checkScenarioToken(o2opts, time.Now(), sopts.Watch.Timeout); err != nil {
					return err
				}
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			sopts.Profile = hubProfile(ctx, cmd, clients.Dyn)
			hooks := ocloud.ScenarioHooks{
				Progress: day2Reporter(cmd),
				Verify: func(ctx context.Context, cluster string) []ocloud.Check {
					return ocloud.VerifyCluster(ctx, clients, cluster, sopts.Profile, vopts)
				},
			}
			if !skipO2 {
				o2opts.hub = opts
				hooks.Smoke = scenarioSmoke(o2opts, sopts.Profile.AlarmsAPIVersion)
			}
			report := ocloud.RunScenario(ctx, clients.Dyn, values, sopts, hooks)
			if err := printScenario(cmd, report); err != nil {
				return err
			}
			if save != "" {
				body, err := yamlx.Marshal(report)
				if err != nil {
					return err
				}
				if err := os.WriteFile(save, body, 0o644); err != nil {
					return fmt.Errorf("writing --save %s: %w", save, err)
				}
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "saved the report in %s\n", save)
			}
			if junit != "" {
				if err := ocloud.WriteJUnit(junit, report); err != nil {
					return fmt.Errorf("%w: %w", errArtifact, err)
				}
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "wrote JUnit report to %s\n", junit)
			}
			if evidence != "" {
				var evidenceO2 *o2.Client
				if !skipO2 {
					o2opts.hub = opts
					if client, err := newO2Client(ctx, o2opts); err == nil {
						evidenceO2 = client
					}
				}
				_, err := writeEvidence(ctx, ocloud.EvidenceOptions{
					Dir:           evidence,
					Report:        report,
					Values:        values,
					Profile:       sopts.Profile,
					Clients:       clients,
					O2:            evidenceO2,
					O2Version:     sopts.Profile.AlarmsAPIVersion,
					IncludeBundle: report.Failed(),
					CLIVersion:    cliVersion,
				})
				if err != nil {
					var collection *ocloud.EvidenceCollectionError
					if errors.As(err, &collection) {
						return err
					}
					return fmt.Errorf("%w: %w", errArtifact, err)
				}
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "wrote evidence to %s\n", evidence)
			}
			if report.Failed() {
				return errScenarioFailed
			}
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVarP(&file, "file", "f", "", "path to the provision values file")
	f.BoolVar(&sopts.Keep, "keep", false, "leave the cluster in place after a pass")
	f.StringVar(&save, "save", "", "write the report to a YAML file")
	f.StringVar(&junit, "junit", "", "write JUnit XML for CI test reporting")
	f.StringVar(&evidence, "evidence", "", "write a CI evidence directory")
	f.BoolVar(&skipO2, "skip-o2", false, "do not run the O2 smoke checks")
	f.DurationVar(&sopts.Watch.Interval, "interval", 30*time.Second, "how often to poll the request")
	f.DurationVar(&sopts.Watch.Grace, "grace", 15*time.Minute, "how long a failed request may recover before the run fails")
	f.DurationVar(&sopts.Watch.Timeout, "timeout", 3*time.Hour, "how long the request may take to be fulfilled")
	f.DurationVar(&sopts.DeleteInterval, "delete-interval", 15*time.Second, "how often the teardown polls")
	f.DurationVar(&sopts.DeleteTimeout, "delete-timeout", time.Hour, "how long the teardown may take")
	vflags.add(f)
	addO2Flags(f, &o2opts, "O2 endpoint for the smoke checks (default: the one saved by o2 login, else discovered on the hub)")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

// checkScenarioToken refuses a run whose O2 smoke step would be rejected.
// That step comes after install, often an hour or more in, so the saved token
// must still be valid when timeout ends. An --o2-token is not checked. The
// error names a login whose --duration covers the run: o2 login's default
// lifetime is shorter than test run's default --timeout.
func checkScenarioToken(o2opts o2Options, now time.Time, timeout time.Duration) error {
	if o2opts.token != "" {
		return nil
	}
	cache, err := o2.LoadTokenCache(o2opts.cachePath)
	if err != nil {
		return err
	}
	endpoint := o2opts.endpoint
	if endpoint == "" {
		endpoint = cache.Endpoint
	}
	login := fmt.Sprintf("%s --duration %dh", cache.RenewCommand(), int(scenarioTokenDuration(timeout).Hours()))
	if cache.TokenFor(endpoint) == "" {
		return fmt.Errorf("no saved O2 token for the smoke checks: run `%s`, pass --o2-token, or pass --skip-o2", login)
	}
	if !cache.ExpiresAt.IsZero() && cache.ExpiresAt.Before(now.Add(timeout)) {
		return fmt.Errorf("the saved O2 token expires at %s, before this run's --timeout ends: run `%s`, or pass --skip-o2",
			cache.ExpiresAt.UTC().Format(time.RFC3339), login)
	}
	return nil
}

// scenarioTokenDuration is a token lifetime that outlasts a run: timeout plus
// an hour for verify and teardown, in whole hours, at most the longest token
// o2 login mints without --allow-long-token.
func scenarioTokenDuration(timeout time.Duration) time.Duration {
	return min((timeout + time.Hour).Round(time.Hour), o2.MaxTokenDuration)
}

// scenarioSmoke runs the `o2 smoke` checks for `test run`. alarms is the
// monitoring API version the hub serves; empty means v1.
func scenarioSmoke(o2opts o2Options, alarms string) func(context.Context) (int, int, error) {
	if alarms == "" {
		alarms = "v1"
	}
	return func(ctx context.Context) (int, int, error) {
		client, err := newO2Client(ctx, o2opts)
		if err != nil {
			return 0, 0, fmt.Errorf("%w (log in with `ocloud o2 login`, or pass --skip-o2)", err)
		}
		report := runSmoke(ctx, client, smokeServices(alarms), false)
		return smokeFailures(report), len(report.Checks), nil
	}
}

// errScenarioFailed makes `test run` exit non-zero after printing its report.
var errScenarioFailed = errors.New("the scenario failed")

// errArtifact marks a JUnit/evidence write failure so CI can distinguish it
// from a scenario failure.
var errArtifact = errors.New("artifact write failed")

// writeEvidence is replaceable in tests so collection and write failures can
// be exercised without a live hub.
var writeEvidence = ocloud.WriteEvidence

func printScenario(cmd *cobra.Command, r *ocloud.ScenarioReport) error {
	out := cmd.OutOrStdout()
	switch outputFormat(cmd) {
	case cliout.FormatJSON:
		return cliout.PrintJSON(out, r)
	case cliout.FormatYAML:
		return yamlx.Print(out, r)
	}
	w := &errWriter{w: out}
	w.printf("Scenario %s (template %s)\n", r.Cluster, r.Template)
	if r.UUID != "" {
		w.printf("  request: %s\n", r.UUID)
	}
	w.printf("\n")
	rows := make([][]string, 0, len(r.Steps))
	for _, s := range r.Steps {
		rows = append(rows, []string{s.Name, string(s.Result), dash(s.Elapsed), dash(s.Detail)})
	}
	if w.err == nil {
		w.err = cliout.PrintTable(out, []string{"STEP", "RESULT", "ELAPSED", "DETAIL"}, rows)
	}
	result := "PASSED"
	if r.Failed() {
		result = "FAILED"
	}
	w.printf("\n%s in %s\n", result, r.Elapsed)
	return w.err
}

func newTestCleanupCommand(opts *options) *cobra.Command {
	var (
		confirm bool
		copts   ocloud.CleanupOptions
	)
	cmd := &cobra.Command{
		Use:   "cleanup",
		Short: "Delete what earlier test runs left on the hub",
		Long: `Find and delete what earlier test runs left behind:

  - ProvisioningRequests labeled ` + ocloud.ScenarioLabel + ` by ` + "`test run`" + `,
    and with --prefix, those whose cluster name starts with it
  - NodeAllocationRequests whose ProvisioningRequest is gone
  - AllocatedNodes whose NodeAllocationRequest is gone
  - with --prefix, ClusterTemplates whose name starts with it and that no
    remaining request uses

Deleting a request deletes its cluster, so this needs --confirm; --dry-run
lists everything first. Objects already being deleted are reported and left
alone. Nothing is forced: finalizers are left to O-Cloud Manager.`,
		Example: `  ocloud test cleanup --dry-run
  ocloud test cleanup --confirm --wait
  ocloud test cleanup --prefix ci- --dry-run`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !copts.DryRun && !confirm {
				return fmt.Errorf("refusing to delete test leftovers without --confirm; list them first with --dry-run")
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			results, err := ocloud.CleanupScenarios(ctx, clients.Dyn, hubProfile(ctx, cmd, clients.Dyn), copts, day2Reporter(cmd))
			if perr := printInfraResults(cmd, results); perr != nil && err == nil {
				err = perr
			}
			return err
		},
	}
	f := cmd.Flags()
	f.StringVar(&copts.Prefix, "prefix", "", "also delete requests whose cluster name, and ClusterTemplates whose name, starts with this")
	f.BoolVar(&confirm, "confirm", false, "confirm deleting the leftovers and their clusters")
	f.BoolVar(&copts.DryRun, "dry-run", false, "list what would be deleted")
	f.BoolVar(&copts.Wait, "wait", false, "wait until each deleted request is gone and its hosts are available")
	f.DurationVar(&copts.Interval, "interval", 15*time.Second, "how often --wait polls")
	f.DurationVar(&copts.Timeout, "timeout", time.Hour, "how long --wait waits for each request")
	return cmd
}
