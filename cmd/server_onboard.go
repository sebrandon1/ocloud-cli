package cmd

import (
	"fmt"
	"strings"
	"time"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newServerOnboardCommand(opts *options) *cobra.Command {
	var (
		file        string
		hostsFile   string
		pool        string
		pipeline    string
		evidence    string
		resume      bool
		runID       string
		dryRun      bool
		allowReboot bool
		confirm     bool
		maxParallel int
		stateDir    string
		timeout     time.Duration
		bootTarget  string
	)
	cmd := &cobra.Command{
		Use:   "onboard -f FILE [--pool POOL]",
		Short: "Run a resumable Redfish-to-O2IMS onboarding pipeline",
		Long: `Run add, inspect, firmware, boot and onboard stages over one server or a
whole pool. Each server gets a PASS/FAIL/SKIP result per stage, and a failed
stage skips the rest of that server's pipeline.

The host file uses the same servers: list as lab.yaml. It may also use hosts:
and may set pool:; --pool overrides it. Each server may set hardwareProfile,
bootImage and firmwareImage. credentialsFile paths resolve relative to the
host file.

--resume reuses the latest run in --state-dir (default .ocloud/onboarding),
skipping stages that already passed. A changed host file or pipeline starts a
new run instead.

Start with --dry-run: it is the only mode that leaves the hub and BMCs
untouched. A real run with the add stage writes BareMetalHosts and Secrets.
The boot stage changes
the one-time boot source without rebooting. A firmware image is destructive:
it inserts virtual media, sets a one-time boot override and force-restarts the
host. That stage requires both --allow-reboot and --confirm, and fails before
contacting Redfish when either is missing.`,
		Example: `  ocloud server onboard -f servers.yaml --pipeline add,inspect,firmware,boot,onboard --dry-run
  ocloud server onboard -f servers.yaml --pool example-pool
  ocloud server onboard --hosts-file servers.yaml --pipeline add,inspect,firmware,boot,onboard --evidence ./evidence --resume --allow-reboot --confirm`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if file != "" && hostsFile != "" && file != hostsFile {
				return fmt.Errorf("use only one of -f and --hosts-file")
			}
			if file == "" {
				file = hostsFile
			}
			if file == "" {
				return fmt.Errorf("-f or --hosts-file is required")
			}
			stages, err := parsePipeline(pipeline)
			if err != nil {
				return err
			}
			cfg, servers, hash, err := ocloud.LoadOnboardServers(file, pool)
			if err != nil {
				return err
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			report, err := ocloud.RunOnboarding(cmd.Context(), clients, cfg, servers, hash, ocloud.OnboardOptions{
				Pipeline:    stages,
				EvidenceDir: evidence,
				Resume:      resume,
				DryRun:      dryRun,
				AllowReboot: allowReboot,
				Confirm:     confirm,
				MaxParallel: maxParallel,
				StateDir:    stateDir,
				RunID:       runID,
				Timeout:     timeout,
				BootTarget:  bootTarget,
			})
			if err != nil {
				return err
			}
			if err := printOnboardReport(cmd, report); err != nil {
				return err
			}
			if report.Failed() {
				return fmt.Errorf("one or more onboarding stages failed")
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "host file with a servers: list")
	cmd.Flags().StringVar(&hostsFile, "hosts-file", "", "alias for --file")
	cmd.Flags().StringVar(&pool, "pool", "", "ResourcePool for the hosts (overrides the file's pool)")
	cmd.Flags().StringVar(&pipeline, "pipeline", "add,inspect,onboard", "comma-separated stages: add, inspect, firmware, boot, onboard")
	cmd.Flags().StringVar(&evidence, "evidence", "", "directory for per-server stage evidence")
	cmd.Flags().BoolVar(&resume, "resume", false, "resume the latest run, skipping completed stages")
	cmd.Flags().StringVar(&runID, "run-id", "", "run ID to resume or create (default: timestamp)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report what would happen without changing the cluster")
	cmd.Flags().BoolVar(&allowReboot, "allow-reboot", false, "allow a firmware image to reboot the host")
	cmd.Flags().BoolVar(&confirm, "confirm", false, "confirm firmware actions that reboot the host")
	cmd.Flags().IntVar(&maxParallel, "max-parallel", 4, "maximum servers to onboard concurrently")
	cmd.Flags().StringVar(&stateDir, "state-dir", "", "directory for run state (default .ocloud/onboarding)")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Minute, "how long the inspect stage waits per server")
	cmd.Flags().StringVar(&bootTarget, "boot-target", "", "boot source override for the boot stage, such as Pxe")
	return cmd
}

func parsePipeline(text string) ([]string, error) {
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("--pipeline must name at least one stage")
	}
	var stages []string
	for _, stage := range strings.Split(text, ",") {
		stage = strings.TrimSpace(stage)
		if stage == "" {
			return nil, fmt.Errorf("empty stage in --pipeline")
		}
		stages = append(stages, stage)
	}
	return stages, nil
}

func printOnboardReport(cmd *cobra.Command, report *ocloud.OnboardReport) error {
	if done, err := printStructured(cmd, report); done {
		return err
	}
	rows := make([][]string, 0, len(report.Results))
	for _, result := range report.Results {
		rows = append(rows, []string{result.Server, result.Stage, string(result.Result), dash(result.Detail)})
	}
	if len(rows) == 0 {
		rows = append(rows, []string{"(none)", "-", "-", "-"})
	}
	return cliout.PrintTable(cmd.OutOrStdout(), []string{"SERVER", "STAGE", "RESULT", "DETAIL"}, rows)
}
