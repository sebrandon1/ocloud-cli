package cmd

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/o2"
)

// smokeReport is what `o2 smoke` prints, saves with --save and compares with
// --compare.
type smokeReport struct {
	Endpoint  string     `json:"endpoint" yaml:"endpoint"`
	CheckedAt string     `json:"checkedAt" yaml:"checkedAt"`
	Checks    []smokeRow `json:"checks" yaml:"checks"`
}

// smokeResult is a check's outcome.
type smokeResult string

const (
	smokePass smokeResult = "PASS"
	smokeFail smokeResult = "FAIL"
)

// smokeRow is one PASS/FAIL line of the report.
type smokeRow struct {
	Service string      `json:"service" yaml:"service"`
	Check   string      `json:"check" yaml:"check"`
	Result  smokeResult `json:"result" yaml:"result"`
	Detail  string      `json:"detail,omitempty" yaml:"detail,omitempty"`
}

// smokeService is one O2 service: the root its api_versions lives under, and
// the list calls it should answer.
type smokeService struct {
	name  string
	root  string
	lists []smokeListCheck
}

// smokeListCheck runs one list call and returns how many items it held.
type smokeListCheck struct {
	name  string
	count func(context.Context, *o2.Client) (int, error)
}

// countOf turns a client method into a count check.
func countOf[T any](list func(*o2.Client, context.Context) ([]T, error)) func(context.Context, *o2.Client) (int, error) {
	return func(ctx context.Context, c *o2.Client) (int, error) {
		items, err := list(c, ctx)
		return len(items), err
	}
}

// smokeServices is every service to probe and the list call each exposes.
func smokeServices(alarmsVersion string) []smokeService {
	return []smokeService{
		{name: "inventory", root: o2.InventoryRoot, lists: []smokeListCheck{
			{name: "locations", count: countOf((*o2.Client).Locations)},
			{name: "sites", count: countOf((*o2.Client).OCloudSites)},
			{name: "pools", count: countOf((*o2.Client).ResourcePools)},
			{name: "resource types", count: countOf((*o2.Client).ResourceTypes)},
			{name: "resources", count: func(ctx context.Context, c *o2.Client) (int, error) {
				// Resources are listed per pool.
				pools, err := c.ResourcePools(ctx)
				if err != nil {
					return 0, err
				}
				total := 0
				for _, pool := range pools {
					resources, err := c.Resources(ctx, pool.ResourcePoolID)
					if err != nil {
						return 0, err
					}
					total += len(resources)
				}
				return total, nil
			}},
			{name: "subscriptions", count: countOf((*o2.Client).Subscriptions)},
		}},
		{name: "cluster", root: o2.ClusterRoot, lists: []smokeListCheck{
			{name: "clusters", count: countOf((*o2.Client).NodeClusters)},
			{name: "cluster types", count: countOf((*o2.Client).NodeClusterTypes)},
		}},
		{name: "artifacts", root: o2.ArtifactsRoot, lists: []smokeListCheck{
			{name: "templates", count: countOf((*o2.Client).ManagedInfrastructureTemplates)},
		}},
		{name: "provisioning", root: o2.ProvisioningRoot, lists: []smokeListCheck{
			{name: "provisioning requests", count: countOf((*o2.Client).ProvisioningRequests)},
		}},
		{name: "monitoring", root: o2.MonitoringRoot, lists: []smokeListCheck{
			{name: "alarms", count: func(ctx context.Context, c *o2.Client) (int, error) {
				alarms, err := c.Alarms(ctx, alarmsVersion)
				return len(alarms), err
			}},
		}},
	}
}

// runSmoke probes each service and collects one row per check, including the
// failures, so the whole table prints whatever is broken.
func runSmoke(ctx context.Context, client *o2.Client, services []smokeService, metrics bool) smokeReport {
	report := smokeReport{Endpoint: client.BaseURL, CheckedAt: time.Now().UTC().Format(time.RFC3339)}
	for _, svc := range services {
		report.Checks = append(report.Checks, smokeVersionRow(svc.name, client.ProbeAPIVersions(ctx, svc.root)))
		for _, check := range svc.lists {
			row := smokeRow{Service: svc.name, Check: check.name, Result: smokePass}
			n, err := check.count(ctx, client)
			if err != nil {
				row.Result, row.Detail = smokeFail, err.Error()
			} else {
				row.Detail = fmt.Sprintf("%d items", n)
			}
			report.Checks = append(report.Checks, row)
		}
	}
	if metrics {
		report.Checks = append(report.Checks, smokeMetricsRow(ctx, client))
	}
	return report
}

// smokeVersionRow is the api_versions line: the status, the Version header and
// what the document says.
func smokeVersionRow(service string, probe o2.APIVersionsReport) smokeRow {
	row := smokeRow{Service: service, Check: "api_versions", Result: smokePass}
	if !probe.OK() {
		row.Result = smokeFail
	}
	if probe.Error != "" {
		row.Detail = probe.Error
		return row
	}
	parts := []string{fmt.Sprintf("HTTP %d", probe.Status)}
	if probe.VersionHeader != "" {
		parts = append(parts, "Version: "+probe.VersionHeader)
	}
	if probe.URIPrefix != "" {
		parts = append(parts, "prefix "+probe.URIPrefix)
	}
	if len(probe.Versions) > 0 {
		parts = append(parts, "versions "+strings.Join(probe.Versions, ", "))
	}
	row.Detail = strings.Join(parts, " · ")
	return row
}

// smokeMetricsRow probes /metrics, which only answers a token with the
// Prometheus role.
func smokeMetricsRow(ctx context.Context, client *o2.Client) smokeRow {
	row := smokeRow{Service: "monitoring", Check: "metrics"}
	resp, err := client.GetRaw(ctx, "/metrics")
	switch {
	case err != nil:
		row.Result, row.Detail = smokeFail, err.Error()
	case resp.Status < 200 || resp.Status > 299:
		row.Result, row.Detail = smokeFail, fmt.Sprintf("HTTP %d", resp.Status)
	default:
		row.Result, row.Detail = smokePass, fmt.Sprintf("HTTP %d, %d bytes", resp.Status, len(resp.Body))
	}
	return row
}

// printSmoke writes the report as a table, or as JSON/YAML.
func printSmoke(cmd *cobra.Command, report smokeReport) error {
	out := cmd.OutOrStdout()
	switch outputFormat(cmd) {
	case cliout.FormatJSON:
		return cliout.PrintJSON(out, report)
	case cliout.FormatYAML:
		return yamlx.Print(out, report)
	}
	rows := make([][]string, 0, len(report.Checks))
	for _, c := range report.Checks {
		rows = append(rows, []string{c.Service, c.Check, string(c.Result), dash(c.Detail)})
	}
	if err := cliout.PrintTable(out, []string{"SERVICE", "CHECK", "RESULT", "DETAIL"}, rows); err != nil {
		return err
	}
	_, err := fmt.Fprintf(out, "\n%d of %d checks passed\n", len(report.Checks)-smokeFailures(report), len(report.Checks))
	return err
}

// smokeFailures counts the checks that did not pass.
func smokeFailures(report smokeReport) int {
	failed := 0
	for _, c := range report.Checks {
		if c.Result != smokePass {
			failed++
		}
	}
	return failed
}

// smokeDiff is one difference from the saved report.
type smokeDiff struct {
	Service string
	Check   string
	Change  string
	Before  string
	After   string
}

// smokeKey identifies a check across two reports.
func smokeKey(service, check string) string { return service + "/" + check }

// diffSmoke compares two reports by service and check, in a stable order.
func diffSmoke(before, after smokeReport) []smokeDiff {
	old := make(map[string]smokeRow, len(before.Checks))
	for _, c := range before.Checks {
		old[smokeKey(c.Service, c.Check)] = c
	}
	seen := make(map[string]bool, len(old))
	var diffs []smokeDiff
	for _, c := range after.Checks {
		key := smokeKey(c.Service, c.Check)
		seen[key] = true
		previous, ok := old[key]
		switch {
		case !ok:
			diffs = append(diffs, smokeDiff{c.Service, c.Check, "added", "", smokeCell(c)})
		case smokeCell(previous) != smokeCell(c):
			diffs = append(diffs, smokeDiff{c.Service, c.Check, "changed", smokeCell(previous), smokeCell(c)})
		}
	}
	for _, c := range before.Checks {
		if !seen[smokeKey(c.Service, c.Check)] {
			diffs = append(diffs, smokeDiff{c.Service, c.Check, "removed", smokeCell(c), ""})
		}
	}
	sort.Slice(diffs, func(i, j int) bool {
		if diffs[i].Service != diffs[j].Service {
			return diffs[i].Service < diffs[j].Service
		}
		return diffs[i].Check < diffs[j].Check
	})
	return diffs
}

// smokeCell is what a diff compares and shows for one check.
func smokeCell(c smokeRow) string { return string(c.Result) + ": " + c.Detail }

// printSmokeDiff writes the differences from a saved report.
func printSmokeDiff(cmd *cobra.Command, diffs []smokeDiff) error {
	out := cmd.OutOrStdout()
	if len(diffs) == 0 {
		_, err := fmt.Fprintln(out, "\nno change from the saved report")
		return err
	}
	if _, err := fmt.Fprintln(out, "\nchanges from the saved report"); err != nil {
		return err
	}
	rows := make([][]string, 0, len(diffs))
	for _, d := range diffs {
		rows = append(rows, []string{d.Service, d.Check, d.Change, dash(d.Before), dash(d.After)})
	}
	return cliout.PrintTable(out, []string{"SERVICE", "CHECK", "CHANGE", "BEFORE", "AFTER"}, rows)
}

// saveSmoke writes the report for a later --compare.
func saveSmoke(path string, report smokeReport) error {
	body, err := yamlx.Marshal(report)
	if err != nil {
		return err
	}
	return os.WriteFile(path, body, 0o644)
}

// loadSmoke reads a report saved by --save.
func loadSmoke(path string) (smokeReport, error) {
	var report smokeReport
	if err := yamlx.LoadFile(path, &report); err != nil {
		return smokeReport{}, fmt.Errorf("reading --compare %s: %w", path, err)
	}
	return report, nil
}

// smokeAlarmsVersion is the monitoring API version whose alarms to list: what
// the hub's release serves, or v1 when the hub cannot be read.
func smokeAlarmsVersion(cmd *cobra.Command, opts *options) string {
	hub, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
	if err != nil {
		return "v1"
	}
	if v := hubProfile(cmd.Context(), cmd, hub.Dyn).AlarmsAPIVersion; v != "" {
		return v
	}
	return "v1"
}

func newO2SmokeCommand(opts *options) *cobra.Command {
	var (
		save    string
		compare string
		metrics bool
	)
	cmd := &cobra.Command{
		Use:   "smoke",
		Short: "Check that every O2 service answers",
		Long: `Probe every O2 service after a deploy: each service's api_versions (the
HTTP status, the Version response header, and the uriPrefix and versions in
the body), then its list calls. Prints a PASS/FAIL table and exits non-zero
when any check fails.

--save FILE writes the report, and --compare FILE diffs against an earlier one,
so a deploy can be checked before and after.`,
		Example: `  ocloud o2 smoke
  ocloud o2 smoke --save before.yaml
  ocloud o2 smoke --compare before.yaml`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			client, err := o2Client(ctx, o2CachePath)
			if err != nil {
				return err
			}
			report := runSmoke(ctx, client, smokeServices(smokeAlarmsVersion(cmd, opts)), metrics)
			if err := printSmoke(cmd, report); err != nil {
				return err
			}
			if save != "" {
				if err := saveSmoke(save, report); err != nil {
					return err
				}
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "saved the report in %s\n", save)
			}
			if compare != "" {
				before, err := loadSmoke(compare)
				if err != nil {
					return err
				}
				if err := printSmokeDiff(cmd, diffSmoke(before, report)); err != nil {
					return err
				}
			}
			if failed := smokeFailures(report); failed > 0 {
				return fmt.Errorf("%d of %d checks failed", failed, len(report.Checks))
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&save, "save", "", "write the report to a file, for --compare later")
	cmd.Flags().StringVar(&compare, "compare", "", "diff the report against a file saved by --save")
	cmd.Flags().BoolVar(&metrics, "metrics", false, "also GET /metrics (needs a Prometheus-capable token)")
	return cmd
}
