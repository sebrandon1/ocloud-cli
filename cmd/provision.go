package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newProvisionCommand(opts *options, cliVersion string) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "provision",
		Short:   "Create and follow ProvisioningRequests",
		Example: `  ocloud provision create -f examples/provision-values.yaml`,
	}
	cmd.AddCommand(
		newProvisionCreateCommand(opts),
		newProvisionListCommand(opts),
		newProvisionStatusCommand(opts),
		newProvisionTimelineCommand(opts),
		newProvisionDeleteCommand(opts),
		newProvisionLogsCommand(opts),
		newProvisionPlanCommand(opts),
		newProvisionUpdateCommand(opts, cliVersion),
		newProvisionUpgradeCommand(opts, cliVersion),
		newProvisionHardwareProfileCommand(opts, cliVersion),
		newProvisionCheckpointCommand(opts, cliVersion),
		newProvisionRollbackCommand(opts),
		newProvisionDriftCommand(opts),
	)
	return cmd
}

// provisionState remembers the UUID used for each cluster, so re-running
// create after a delete reuses it.
type provisionState struct {
	Requests map[string]string `yaml:"requests"`
}

func loadProvisionState(path string) (*provisionState, error) {
	st := &provisionState{}
	if err := yamlx.LoadFile(path, st); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if st.Requests == nil {
		st.Requests = map[string]string{}
	}
	return st, nil
}

func (st *provisionState) save(path string) error {
	b, err := yamlx.Marshal(st)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	return nil
}

func newProvisionCreateCommand(opts *options) *cobra.Command {
	var (
		file      string
		statePath string
		dryRun    bool
	)
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a ProvisioningRequest from a values file",
		Long: `Create a ProvisioningRequest from a values file (see examples/provision-values.yaml).

The request name must be a UUID. It is taken from the values file's uuid, else
from an existing request for the same cluster, else from the state file saved
by an earlier run (default .ocloud/state.yaml next to the values file), else a
new one is generated and saved.

The ClusterTemplate must be validated, and templateParameters are checked
against its templateParameterSchema before anything is created.`,
		Example: `  ocloud provision create -f examples/provision-values.yaml --dry-run
  ocloud provision create -f examples/provision-values.yaml`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			values, err := ocloud.LoadProvisionValues(file)
			if err != nil {
				return err
			}
			if statePath == "" {
				statePath = filepath.Join(filepath.Dir(file), ".ocloud", "state.yaml")
			}
			state, err := loadProvisionState(statePath)
			if err != nil {
				return err
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if err := ocloud.PrepareProvision(ctx, clients.Dyn, values); err != nil {
				return err
			}
			for _, warning := range ocloud.SNODNSPreflight(ctx, clients, values) {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", warning)
			}
			id, _, err := ocloud.ResolveUUID(ctx, clients.Dyn, values, state.Requests[values.Name])
			if err != nil {
				return err
			}
			res, err := ocloud.ApplyProvision(ctx, clients.Dyn, ocloud.ProvisionObject(id, values), dryRun)
			if err != nil {
				return err
			}
			if !dryRun && state.Requests[values.Name] != id {
				state.Requests[values.Name] = id
				if err := state.save(statePath); err != nil {
					return err
				}
			}
			if err := printInfraResults(cmd, []ocloud.Result{res}); err != nil {
				return err
			}
			if !dryRun {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "follow it with: ocloud provision status %s --watch\n", id)
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "path to the values file")
	cmd.Flags().StringVar(&statePath, "state", "", "where to remember request UUIDs (default .ocloud/state.yaml next to the values file)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "check everything and report what would be created")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

func newProvisionListCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List ProvisioningRequests",
		Example: `  ocloud provision list`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if fanoutRequested(opts) {
				report, err := runFanout(cmd, opts, func(ctx context.Context, _ ocloud.Hub, clients *kube.Clients) ocloud.TargetResult {
					prs, err := ocloud.ListProvisions(ctx, clients.Dyn)
					if err != nil {
						return ocloud.TargetResult{Status: ocloud.ResultError, Error: err.Error(), Err: err}
					}
					return ocloud.TargetResult{
						Status: ocloud.ResultPass,
						Detail: fmt.Sprintf("%d requests", len(prs)),
						Data:   prs,
					}
				})
				if err != nil {
					return err
				}
				return finishFanout(cmd, report)
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			prs, err := ocloud.ListProvisions(cmd.Context(), clients.Dyn)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			switch outputFormat(cmd) {
			case cliout.FormatJSON:
				return cliout.PrintJSON(out, prs)
			case cliout.FormatYAML:
				return yamlx.Print(out, prs)
			}
			rows := make([][]string, 0, len(prs))
			for _, p := range prs {
				rows = append(rows, []string{p.UUID, p.Cluster, p.Template, dash(string(p.Phase)), dash(p.Updated), dash(p.Details)})
			}
			if len(rows) == 0 {
				rows = append(rows, []string{"(none)", "-", "-", "-", "-", "-"})
			}
			return cliout.PrintTable(out, []string{"UUID", "CLUSTER", "TEMPLATE", "PHASE", "UPDATED", "DETAILS"}, rows)
		},
	}
}

func newProvisionStatusCommand(opts *options) *cobra.Command {
	var (
		watch bool
		wopts ocloud.WatchOptions
	)
	cmd := &cobra.Command{
		Use:   "status [UUID]",
		Short: "Show a ProvisioningRequest and everything it created",
		Long: `Show a ProvisioningRequest's phase and conditions, its nodes, the
NodeAllocationRequest, ClusterInstance, install progress, Agents and the
ManagedCluster. Without a UUID the only request on the hub is shown.

--watch prints a line whenever progress changes and exits 0 once the request
is fulfilled. O-Cloud Manager retries a failed request by itself once the
cause is fixed, so --watch only gives up (exit 1) after the request has been
failed for --grace.`,
		Example: `  ocloud provision status
  ocloud provision status <uuid> --watch`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			id, err := pickProvision(ctx, clients.Dyn, args)
			if err != nil {
				return err
			}
			p := hubProfile(ctx, cmd, clients.Dyn)
			if !watch {
				s, err := ocloud.GetProvisionStatus(ctx, clients.Dyn, id, p)
				if err != nil {
					return err
				}
				return printProvisionStatus(cmd, s)
			}
			wopts.Warn = day2Reporter(cmd)
			s, werr := ocloud.WatchProvision(ctx, clients.Dyn, id, p, wopts, func(s *ocloud.ProvisionStatus) {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s %s\n", time.Now().Format(time.TimeOnly), s.Progress())
			})
			if s != nil {
				if err := printProvisionStatus(cmd, s); err != nil {
					return err
				}
			}
			return werr
		},
	}
	f := cmd.Flags()
	f.BoolVarP(&watch, "watch", "w", false, "follow the request until it is fulfilled or has failed for --grace")
	f.DurationVar(&wopts.Interval, "interval", 30*time.Second, "how often --watch polls")
	f.DurationVar(&wopts.Grace, "grace", 15*time.Minute, "how long a failed request may recover before --watch gives up")
	f.DurationVar(&wopts.Timeout, "timeout", 0, "give up watching after this long (0 means no limit)")
	return cmd
}

// pickProvision returns the UUID argument, or the only request on the hub.
func pickProvision(ctx context.Context, dyn dynamic.Interface, args []string) (string, error) {
	if len(args) == 1 {
		return args[0], nil
	}
	prs, err := ocloud.ListProvisions(ctx, dyn)
	if err != nil {
		return "", err
	}
	if len(prs) != 1 {
		return "", fmt.Errorf("the hub has %d ProvisioningRequests; name one (see `ocloud provision list`)", len(prs))
	}
	return prs[0].UUID, nil
}

func printProvisionStatus(cmd *cobra.Command, s *ocloud.ProvisionStatus) error {
	out := cmd.OutOrStdout()
	switch outputFormat(cmd) {
	case cliout.FormatJSON:
		return cliout.PrintJSON(out, s)
	case cliout.FormatYAML:
		return yamlx.Print(out, s)
	}
	w := &errWriter{w: out}
	w.printf("ProvisioningRequest %s\n", s.UUID)
	w.printf("  cluster:  %s\n  template: %s\n", s.Cluster, s.Template)
	w.printf("  phase:    %s (%s)\n", dash(string(s.Phase)), dash(s.Details))
	if s.Updated != "" {
		w.printf("  updated:  %s\n", s.Updated)
	}
	if s.ZTPStatus != "" {
		w.printf("  ztp:      %s\n", s.ZTPStatus)
	}
	if s.NodeClusterID != "" {
		w.printf("  node cluster: %s\n", s.NodeClusterID)
	}
	w.section("Conditions", conditionTable(s.Conditions))

	if len(s.Nodes) > 0 {
		rows := make([][]string, 0, len(s.Nodes))
		for _, n := range s.Nodes {
			rows = append(rows, []string{n.Name, dash(n.Group), dash(n.BMH), dash(n.Hostname), dash(n.Phase), dash(n.Provisioned), dash(n.Message)})
		}
		w.section("Nodes", table{[]string{"NODE", "GROUP", "BMH", "HOSTNAME", "PHASE", "PROVISIONED", "MESSAGE"}, rows})
	}
	w.section("Node allocation request", conditionTable(s.NodeAllocation))
	w.section("Cluster instance", conditionTable(s.ClusterInstance))
	if s.Install != nil {
		w.printf("\nInstall: %s, %d%%", dash(s.Install.State), s.Install.Percent)
		if s.Install.StateInfo != "" {
			w.printf(" (%s)", s.Install.StateInfo)
		}
		w.printf("\n")
	}
	if len(s.Agents) > 0 {
		rows := make([][]string, 0, len(s.Agents))
		for _, a := range s.Agents {
			rows = append(rows, []string{a.Name, dash(a.Hostname), dash(a.State), dash(a.Stage)})
		}
		w.section("Agents", table{[]string{"AGENT", "HOSTNAME", "STATE", "STAGE"}, rows})
	}
	if mc := s.ManagedCluster; mc != nil {
		w.printf("\nManaged cluster: available=%s joined=%s templateId=%s\n", mc.Available, mc.Joined, dash(mc.TemplateID))
		if mc.ImportSucceeded != "" {
			w.printf("  import:    %s\n", mc.ImportSucceeded)
		}
		if mc.ImportFailed() {
			if mc.ImportMessage != "" {
				w.printf("  reason:    %s\n", mc.ImportMessage)
			}
			if mc.Guidance != "" {
				w.printf("  next step: %s\n", mc.Guidance)
			}
		}
	}
	for _, warning := range s.Warnings {
		w.printf("warning: %s\n", warning)
	}
	return w.err
}

type table struct {
	header []string
	rows   [][]string
}

func conditionTable(conds []ocloud.Condition) table {
	rows := make([][]string, 0, len(conds))
	for _, c := range conds {
		rows = append(rows, []string{c.Type, c.Status, dash(c.Reason), dash(c.Message)})
	}
	return table{[]string{"TYPE", "STATUS", "REASON", "MESSAGE"}, rows}
}

// errWriter keeps the first write error so the printer reads straight.
type errWriter struct {
	w   io.Writer
	err error
}

func (e *errWriter) printf(format string, args ...any) {
	if e.err == nil {
		_, e.err = fmt.Fprintf(e.w, format, args...)
	}
}

// section prints a titled table, or nothing when it has no rows.
func (e *errWriter) section(title string, t table) {
	if len(t.rows) == 0 {
		return
	}
	e.printf("\n%s:\n", title)
	if e.err == nil {
		e.err = cliout.PrintTable(e.w, t.header, t.rows)
	}
}
