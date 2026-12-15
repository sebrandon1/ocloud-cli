package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/fileutil"
	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/o2"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

func newQECommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "qe",
		Short:   "Prepare a hub for the eco-gotests O-RAN suite",
		Example: `  ocloud qe precheck`,
	}
	cmd.AddCommand(newQEPrecheckCommand(opts), newQEInitCommand(opts), newQEEnvCommand(opts), newQETokenCommand(opts), newQETeardownCommand(opts))
	return cmd
}

// qePrecheckFlags are the precheck command's flags.
type qePrecheckFlags struct {
	namespace, template, affix, smoNamespace, testClient string
	spokeKubeconfig, endpoint, o2CA                      string
	skipO2, printEnv                                     bool
}

func newQEPrecheckCommand(opts *options) *cobra.Command {
	var f qePrecheckFlags
	cmd := &cobra.Command{
		Use:   "precheck",
		Short: "Check a hub for what the eco-gotests O-RAN suite needs",
		Long: `Check what the O-RAN suite in rh-ecosystem-edge/eco-gotests
(tests/cnf/ran/oran) depends on, and print OK/WARN/FAIL. A failing check names
the specs it breaks and how to fix it:

  - O-Cloud Manager and its operand pods
  - the test client service account the suite's token mode uses
  - Inventory spec.cloudID (globalCloudId)
  - SMO registration in the Inventory, and the mock SMO it points at
  - a Keycloak realm, for OAuth mode (WARN only: token mode works without)
  - the ClusterTemplate family <name>.<affix>-vN, inferred when there is one
  - installed Agents from a ClusterTemplate
  - the O2 IMS API as the test client, and unused ClusterResourceTypes
  - the spoke, with --spoke-kubeconfig

It only reads; the O2 check mints a short-lived token for the test client.
The O2 endpoint's certificate is verified against --o2-ca, or else the hub's
default router CA. --print-env prints the suite's environment variables
instead of the report. The command exits non-zero on any FAIL.`,
		Example: `  ocloud qe precheck
  ocloud qe precheck --print-env`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			qopts := ocloud.QEOptions{
				OCMNamespace:  f.namespace,
				TemplateName:  f.template,
				TemplateAffix: f.affix,
				SMONamespace:  f.smoNamespace,
				TestClient:    f.testClient,
			}
			if qopts.OCMNamespace == "" {
				qopts.OCMNamespace = ocloud.OCMNamespace(ctx, clients.Dyn)
			}
			if f.skipO2 {
				qopts.O2Skipped = "--skip-o2"
			} else if client, why := qeO2Client(ctx, cmd, clients, qopts.OCMNamespace, f); client != nil {
				qopts.O2 = client
			} else {
				qopts.O2Skipped = why
			}
			if f.spokeKubeconfig != "" {
				qopts.Spoke = func(context.Context) (string, error) {
					spoke, err := newClients(f.spokeKubeconfig, "", "")
					if err != nil {
						return "", err
					}
					return spoke.ServerVersion()
				}
			}
			result := ocloud.QEPrecheck(ctx, clients, qopts)
			if f.printEnv {
				return printQEEnv(cmd, opts, f, result.Env)
			}
			return printQEResult(cmd, result)
		},
	}
	fl := cmd.Flags()
	fl.StringVarP(&f.namespace, "namespace", "n", "", "O-Cloud Manager namespace (default: detected)")
	fl.StringVar(&f.template, "template", "", "ClusterTemplate name the suite uses (default: inferred)")
	fl.StringVar(&f.affix, "affix", "", "ClusterTemplate affix, ECO_CNF_RAN_CLUSTER_TEMPLATE_AFFIX (default: inferred)")
	fl.StringVar(&f.smoNamespace, "smo-namespace", ocloud.QEDefaultSMONamespace, "namespace of the mock SMO")
	fl.StringVar(&f.testClient, "test-client", ocloud.QEDefaultTestClient, "service account in the O-Cloud Manager namespace that token mode uses")
	fl.StringVar(&f.spokeKubeconfig, "spoke-kubeconfig", "", "the spoke kubeconfig the suite gets as KUBECONFIG")
	fl.StringVar(&f.endpoint, "endpoint", "", "O2 IMS endpoint (default: https:// and the Inventory ingress host, or o2ims.<apps domain>)")
	fl.StringVar(&f.o2CA, "o2-ca", "", "PEM CA bundle for the O2 endpoint (default: the hub's router CA)")
	fl.BoolVar(&f.skipO2, "skip-o2", false, "do not call the O2 IMS API")
	fl.BoolVar(&f.printEnv, "print-env", false, "print the suite's environment variables instead of the report")
	return cmd
}

func newQEInitCommand(opts *options) *cobra.Command {
	var (
		iopts   ocloud.QEInitOptions
		wait    bool
		timeout time.Duration
	)
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Add what the eco-gotests O-RAN suite needs to a lab hub",
		Long: `Fix what ` + "`qe precheck`" + ` reports, adding only what is missing:

  - Inventory spec.cloudID, a random UUID unless --cloud-id is given
  - the --test-client service account in the O-Cloud Manager namespace,
    bound to oran-o2ims-admin-role, that the suite's token mode uses
  - the ClusterTemplate <name>.<affix>-v1, copied from a validated template of
    the family (or --from-template) the way ` + "`template bump`" + ` does, with
    its own defaults ConfigMaps and a new templateId. A --from-template of
    namespace/name, with --template and --affix, starts the family from a
    template in another namespace: it creates <name>-<affix> and its policy
    namespace, and copies the ConfigMaps named in extraManifestsRefs
  - a mock SMO (oran-smo-server) in --smo-namespace, its RBAC, and a route at
    <--smo-subdomain>.<apps domain>
  - the SMO URL and registration endpoint in the Inventory, with a CA bundle
    ConfigMap holding the router CA so O2 IMS trusts the route

No Keycloak is needed: the mock SMO accepts unauthenticated calls, because
O2 IMS sends no credentials when the Inventory has no smo.oauth. It is a test
fixture for a lab hub; anyone who can reach its route can call it. The route
uses the router's default certificate, so no cluster-wide CA or Proxy change
is made. OAuth mode and the eco-ci-cd QE setup need Keycloak; this does not
install it.

Nothing that exists is changed: an Inventory that already names an SMO, an
existing mock SMO, or a template Argo CD manages is reported as skipped with
the reason. --dry-run reports the actions without changing the hub. --wait
waits for the Inventory to report the SMO registered.`,
		Example: `  ocloud qe init --wait
  ocloud qe init --dry-run`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			iopts.Profile = hubProfile(ctx, cmd, clients.Dyn)
			results, err := ocloud.QEInit(ctx, clients, iopts)
			if perr := printInfraResults(cmd, results); perr != nil && err == nil {
				err = perr
			}
			if err != nil || !wait || iopts.DryRun || iopts.SkipSMO {
				return err
			}
			namespace := iopts.OCMNamespace
			if namespace == "" {
				namespace = ocloud.OCMNamespace(ctx, clients.Dyn)
			}
			report := func(line string) { _, _ = fmt.Fprintln(cmd.ErrOrStderr(), "SMO registration", line) }
			smoURL := ocloud.QESMOURL(ctx, clients, iopts.SMOSubdomain)
			if err := ocloud.QEWaitSMORegistered(ctx, clients.Dyn, namespace, smoURL, 10*time.Second, timeout, report); err != nil {
				return err
			}
			_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "SMO registered; run `ocloud qe precheck` to check the rest")
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVarP(&iopts.OCMNamespace, "namespace", "n", "", "O-Cloud Manager namespace (default: detected)")
	f.StringVar(&iopts.CloudID, "cloud-id", "", "Inventory cloudID to set when it has none (default: a random UUID)")
	f.StringVar(&iopts.TemplateName, "template", "", "ClusterTemplate name the suite uses (default: inferred)")
	f.StringVar(&iopts.TemplateAffix, "affix", "", "ClusterTemplate affix (default: inferred)")
	f.StringVar(&iopts.FromTemplate, "from-template", "", "ClusterTemplate to copy to <name>.<affix>-v1, as name or namespace/name (default: the family's first validated one)")
	f.StringVar(&iopts.TestClient, "test-client", ocloud.QEDefaultTestClient, "service account in the O-Cloud Manager namespace for the suite's token mode")
	f.StringVar(&iopts.SMONamespace, "smo-namespace", ocloud.QEDefaultSMONamespace, "namespace for the mock SMO")
	f.StringVar(&iopts.SMOSubdomain, "smo-subdomain", ocloud.QEDefaultSMOSubdomain, "route host in front of the apps domain")
	f.StringVar(&iopts.SMOImage, "smo-image", ocloud.QEDefaultSMOImage, "mock SMO image")
	f.BoolVar(&iopts.SkipCloudID, "skip-cloud-id", false, "leave the Inventory cloudID alone")
	f.BoolVar(&iopts.SkipTestClient, "skip-test-client", false, "do not create the test client service account")
	f.BoolVar(&iopts.SkipTemplate, "skip-template", false, "do not add the v1 ClusterTemplate")
	f.BoolVar(&iopts.SkipSMO, "skip-smo", false, "do not deploy or register the mock SMO")
	f.BoolVar(&iopts.DryRun, "dry-run", false, "report what would change without changing the hub")
	f.BoolVar(&wait, "wait", false, "wait for the Inventory to report the SMO registered")
	f.DurationVar(&timeout, "timeout", 5*time.Minute, "how long --wait waits")
	return cmd
}

func newQETeardownCommand(opts *options) *cobra.Command {
	var topts ocloud.QEInitOptions
	cmd := &cobra.Command{
		Use:   "teardown",
		Short: "Remove the test client and mock SMO that `qe init` deployed",
		Long: `Undo the test client and mock SMO parts of ` + "`qe init`" + `: delete the test
client service account and its binding, unregister the mock SMO from the
Inventory, and delete its CA bundle ConfigMap, its cluster roles and
bindings, and its namespace.

Only what ` + "`qe init`" + ` created is removed. It labels each object
app.kubernetes.io/managed-by=ocloud-qe and records its registration in the
Inventory annotation qe.ocloud-cli/registered-smo; anything without those
marks, such as an SMO from the eco-ci-cd setup, is reported as skipped. Hubs
set up before ` + "`qe init`" + ` added the marks need --force; check with
--dry-run first, since --force deletes the whole --smo-namespace. --force
never deletes an unmarked test client: ` + "`qe init`" + ` has always marked its own.

The CA bundle ConfigMap is kept while the Inventory still names it. The
Inventory cloudID and the v1 ClusterTemplate, with any namespace created for
it, are kept: changing the cloudID changes the O-Cloud's global ID, and the
template may be in use.`,
		Example: `  ocloud qe teardown
  ocloud qe teardown --dry-run`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			results, err := ocloud.QETeardown(cmd.Context(), clients, topts)
			if perr := printInfraResults(cmd, results); perr != nil && err == nil {
				err = perr
			}
			return err
		},
	}
	f := cmd.Flags()
	f.StringVarP(&topts.OCMNamespace, "namespace", "n", "", "O-Cloud Manager namespace (default: detected)")
	f.StringVar(&topts.SMONamespace, "smo-namespace", ocloud.QEDefaultSMONamespace, "namespace of the mock SMO")
	f.StringVar(&topts.TestClient, "test-client", ocloud.QEDefaultTestClient, "test client service account qe init created")
	f.StringVar(&topts.SMOSubdomain, "smo-subdomain", ocloud.QEDefaultSMOSubdomain, "route host of the mock SMO in front of the apps domain")
	f.BoolVar(&topts.DryRun, "dry-run", false, "report what would be removed without changing the hub")
	f.BoolVar(&topts.Force, "force", false, "also remove objects and a registration qe init did not mark as its own")
	return cmd
}

// qeTestClientToken mints a token for the suite's test client with the
// audiences the hub's release expects.
func qeTestClientToken(ctx context.Context, cmd *cobra.Command, clients *kube.Clients, namespace, name string, d time.Duration) (string, error) {
	var audiences []string
	if hubProfile(ctx, cmd, clients.Dyn).TokenAudience == version.AudiencePerService {
		audiences = version.O2Services
	}
	token, _, err := o2.ServiceAccountToken(ctx, clients.Kube, namespace, name, audiences, d)
	if err != nil {
		return "", fmt.Errorf("minting a token for %s/%s: %w", namespace, name, err)
	}
	return token, nil
}

func newQETokenCommand(opts *options) *cobra.Command {
	var (
		namespace, testClient string
		duration              time.Duration
		allowLong             bool
	)
	cmd := &cobra.Command{
		Use:   "token",
		Short: "Print a token for the suite's test client (ECO_CNF_RAN_O2IMS_TOKEN)",
		Long: `Mint a token for the service account the suite's token mode uses, with the
audiences the hub's release expects, and print it. It is meant for
command substitution, as the env file from ` + "`qe env`" + ` does:

  export ECO_CNF_RAN_O2IMS_TOKEN="$(ocloud qe token)"`,
		Example: `  ocloud qe token`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := o2.CheckTokenDuration(duration, allowLong); err != nil {
				return err
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			if namespace == "" {
				namespace = ocloud.OCMNamespace(cmd.Context(), clients.Dyn)
			}
			token, err := qeTestClientToken(cmd.Context(), cmd, clients, namespace, testClient, duration)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), token)
			return err
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "O-Cloud Manager namespace (default: detected)")
	cmd.Flags().StringVar(&testClient, "test-client", ocloud.QEDefaultTestClient, "service account to mint the token for")
	addTokenDurationFlags(cmd, &duration, &allowLong, 2*time.Hour)
	return cmd
}

func newQEEnvCommand(opts *options) *cobra.Command {
	var (
		dir, request, spoke, template, affix, smoNamespace, testClient, spokeKubeconfig string
	)
	cmd := &cobra.Command{
		Use:   "env --dir DIR",
		Short: "Write everything the eco-gotests O-RAN suite reads into a directory",
		Long: `Write the suite's inputs into DIR:

  <spoke>.kubeconfig        the spoke's admin kubeconfig from the hub (mode 600),
                            the suite's KUBECONFIG; not written with
                            --spoke-kubeconfig, which is used as it is
  provisioningrequest.yaml  the spoke's ProvisioningRequest, reduced to its
                            name and spec: ECO_CNF_RAN_PROVISIONING_REQUEST_PATH
  oran.env                  the exports, to source before make run-tests

The ProvisioningRequest is the only one for the suite's template family, or
--provisioning-request. The spoke is its clusterName, or --spoke, exported as
ECO_CNF_RAN_SPOKE1_NAME so the suite need not parse it from the kubeconfig.
Pass --spoke-kubeconfig when the hub's copy does not work from here, such as
a lab whose API DNS is stale and whose own kubeconfig points at the node IP
with tls-server-name; the file is not copied or changed. The token
in oran.env is an ` + "`ocloud qe token`" + ` command, so sourcing the file
mints a fresh token and none is written to disk.`,
		Example: `  ocloud qe env --dir ~/.config/ocloud/qe`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if dir == "" {
				return fmt.Errorf("--dir is required")
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			result := ocloud.QEPrecheck(ctx, clients, ocloud.QEOptions{
				TemplateName: template, TemplateAffix: affix, SMONamespace: smoNamespace, TestClient: testClient,
				O2Skipped: "not needed",
			})
			found, err := ocloud.QEFindSpoke(ctx, clients, request, result.Env.TemplateName, spoke)
			if err != nil {
				return err
			}
			files := map[string][]byte{}
			spokePath := absPath(spokeKubeconfig)
			if spokePath == "" {
				kubeconfig, err := ocloud.SpokeKubeconfig(ctx, clients.Kube, found.Cluster)
				if err != nil {
					return err
				}
				spokePath = absPath(filepath.Join(dir, found.Cluster+".kubeconfig"))
				files[spokePath] = kubeconfig
			} else if _, err := os.Stat(spokePath); err != nil {
				return fmt.Errorf("--spoke-kubeconfig: %w", err)
			}
			requestYAML, err := yamlx.Marshal(found.Request.Object)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return fmt.Errorf("creating %s: %w", dir, err)
			}
			requestPath := absPath(filepath.Join(dir, "provisioningrequest.yaml"))
			envPath := filepath.Join(dir, "oran.env")
			lines := qeEnvLines(qeEnvInputs{
				hubKubeconfig: hubKubeconfigPath(opts), hubContext: opts.kubeContext,
				spokeKubeconfig: spokePath, spokeName: found.Cluster, requestPath: requestPath, env: result.Env,
			})
			envFile := "# Written by ocloud qe env. Source it, then run make run-tests.\n" + strings.Join(lines, "\n") + "\n"
			files[requestPath], files[envPath] = requestYAML, []byte(envFile)
			for path, data := range files {
				if err := fileutil.WritePrivate(path, data); err != nil {
					return fmt.Errorf("writing %s: %w", path, err)
				}
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "wrote %s\n", path)
			}
			if ocloud.AnyFailed(result.Checks) {
				_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "note: `ocloud qe precheck` reports failures; some specs will fail until they are fixed")
			}
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "\nnext, in eco-gotests:\n  source %s\n  make run-tests\n", shellQuote(absPath(envPath)))
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&dir, "dir", "", "directory to write into (mode 700)")
	f.StringVar(&request, "provisioning-request", "", "ProvisioningRequest to use (default: the only one for the template family)")
	f.StringVar(&spoke, "spoke", "", "spoke cluster name (default: the request's clusterName)")
	f.StringVar(&template, "template", "", "ClusterTemplate name the suite uses (default: inferred)")
	f.StringVar(&affix, "affix", "", "ClusterTemplate affix (default: inferred)")
	f.StringVar(&smoNamespace, "smo-namespace", ocloud.QEDefaultSMONamespace, "namespace of the mock SMO")
	f.StringVar(&testClient, "test-client", ocloud.QEDefaultTestClient, "service account token mode uses")
	f.StringVar(&spokeKubeconfig, "spoke-kubeconfig", "", "spoke kubeconfig to export as KUBECONFIG instead of writing the hub's copy")
	return cmd
}

// printQEResult prints the checks, or the whole result with -o.
func printQEResult(cmd *cobra.Command, result ocloud.QEResult) error {
	printed, err := printStructured(cmd, result)
	if err != nil {
		return err
	}
	if !printed {
		return printChecks(cmd, result.Checks)
	}
	if ocloud.AnyFailed(result.Checks) {
		return errChecksFailed
	}
	return nil
}

// qeO2Client builds an O2 client authenticated as the test client, or says
// why it could not.
func qeO2Client(ctx context.Context, cmd *cobra.Command, clients *kube.Clients, namespace string, f qePrecheckFlags) (*o2.Client, string) {
	endpoint := f.endpoint
	if endpoint == "" {
		endpoint = qeDefaultEndpoint(ctx, clients, namespace)
	}
	if endpoint == "" {
		return nil, "no endpoint: pass --endpoint"
	}
	var ca []byte
	var err error
	if f.o2CA != "" {
		if ca, err = os.ReadFile(f.o2CA); err != nil {
			return nil, fmt.Sprintf("reading --o2-ca: %v", err)
		}
	} else {
		// Without the router CA, the system roots are used.
		ca, _ = ocloud.RouterCA(ctx, clients)
	}
	token, err := qeTestClientToken(ctx, cmd, clients, namespace, f.testClient, 10*time.Minute)
	if err != nil {
		return nil, err.Error()
	}
	client, err := o2.NewWithCA(endpoint, token, ca)
	if err != nil {
		return nil, err.Error()
	}
	return client, ""
}

// qeDefaultEndpoint is the O2 endpoint the Inventory serves.
func qeDefaultEndpoint(ctx context.Context, clients *kube.Clients, namespace string) string {
	if inventory, err := ocloud.FindInventory(ctx, clients.Dyn, namespace, ""); err == nil {
		if host := ocloud.ReportInventory(inventory).IngressHost; host != "" {
			return "https://" + host
		}
	}
	if domain := ocloud.AppsDomain(ctx, clients); domain != "" {
		return "https://o2ims." + domain
	}
	return ""
}

// printQEEnv prints the suite's inputs as shell exports.
func printQEEnv(cmd *cobra.Command, opts *options, f qePrecheckFlags, env ocloud.QEEnv) error {
	lines := qeEnvLines(qeEnvInputs{
		hubKubeconfig:   hubKubeconfigPath(opts),
		hubContext:      opts.kubeContext,
		spokeKubeconfig: absPath(f.spokeKubeconfig),
		env:             env,
	})
	_, err := fmt.Fprintln(cmd.OutOrStdout(), strings.Join(lines, "\n"))
	return err
}

// qeEnvInputs are what the suite's environment is built from.
type qeEnvInputs struct {
	hubKubeconfig, hubContext, spokeKubeconfig, spokeName, requestPath string
	env                                                                ocloud.QEEnv
}

// qeEnvLines renders the suite's inputs as shell exports. The token is a
// command that mints a fresh one when the file is sourced, so no secret is
// written and the token never goes stale in the file.
func qeEnvLines(in qeEnvInputs) []string {
	lines := []string{"export ECO_TEST_FEATURES=oran"}
	add := func(name, value string) {
		if value != "" {
			lines = append(lines, fmt.Sprintf("export %s=%s", name, shellQuote(value)))
		}
	}
	add("ECO_CNF_RAN_KUBECONFIG_HUB", in.hubKubeconfig)
	add("KUBECONFIG", in.spokeKubeconfig)
	add("ECO_CNF_RAN_SPOKE1_NAME", in.spokeName)
	add("ECO_CNF_RAN_HUB_APPS_DOMAIN", in.env.AppsDomain)
	add("ECO_CNF_RAN_CLUSTER_TEMPLATE_AFFIX", in.env.TemplateAffix)
	add("ECO_CNF_RAN_MOCK_SMO_NAMESPACE", in.env.SMONamespace)
	add("ECO_CNF_RAN_MOCK_SMO_SUBDOMAIN", in.env.SMOSubdomain)
	add("ECO_CNF_RAN_PROVISIONING_REQUEST_PATH", in.requestPath)
	if in.env.TestClient != "" {
		args := []string{shellQuote(ocloudBinary())}
		if in.hubKubeconfig != "" {
			args = append(args, "--kubeconfig", shellQuote(in.hubKubeconfig))
		}
		if in.hubContext != "" {
			args = append(args, "--context", shellQuote(in.hubContext))
		}
		args = append(args, "qe", "token")
		if in.env.OCMNamespace != "" {
			args = append(args, "-n", shellQuote(in.env.OCMNamespace))
		}
		if in.env.TestClient != ocloud.QEDefaultTestClient {
			args = append(args, "--test-client", shellQuote(in.env.TestClient))
		}
		lines = append(lines, fmt.Sprintf(`export ECO_CNF_RAN_O2IMS_TOKEN="$(%s)"`, strings.Join(args, " ")))
	}
	return lines
}

// hubKubeconfigPath is the hub kubeconfig as an absolute path, so a sourced
// env file works from any directory.
func hubKubeconfigPath(opts *options) string {
	if opts.kubeconfig != "" {
		return absPath(opts.kubeconfig)
	}
	return absPath(os.Getenv("KUBECONFIG"))
}

func absPath(p string) string {
	if p == "" || strings.Contains(p, string(os.PathListSeparator)) {
		return p
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// ocloudBinary is this executable's path, so the env file calls the same
// ocloud whether or not it is on PATH.
var ocloudBinary = func() string {
	if exe, err := os.Executable(); err == nil {
		return exe
	}
	return "ocloud"
}

// shellQuote quotes s for a POSIX shell when it needs it.
func shellQuote(s string) string {
	if s != "" && strings.IndexFunc(s, shellUnsafe) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// shellUnsafe reports whether r needs quoting in a POSIX shell word.
func shellUnsafe(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return false
	default:
		return !strings.ContainsRune("-_./:=@", r)
	}
}
