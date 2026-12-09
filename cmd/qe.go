package cmd

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/o2"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

func newQECommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "qe",
		Short: "Prepare a hub for the eco-gotests O-RAN suite",
	}
	cmd.AddCommand(newQEPrecheckCommand(opts))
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
		ca = qeRouterCA(ctx, clients)
	}
	var audiences []string
	if hubProfile(ctx, cmd, clients.Dyn).TokenAudience == version.AudiencePerService {
		audiences = version.O2Services
	}
	token, _, err := o2.ServiceAccountToken(ctx, clients.Kube, namespace, f.testClient, audiences, 10*time.Minute)
	if err != nil {
		return nil, fmt.Sprintf("minting a token for %s/%s: %v", namespace, f.testClient, err)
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

// qeRouterCA is the hub's default router CA, read through the API server,
// or nil to keep the system roots.
func qeRouterCA(ctx context.Context, clients *kube.Clients) []byte {
	cm, err := clients.Kube.CoreV1().ConfigMaps("openshift-config-managed").Get(ctx, "default-ingress-cert", metav1.GetOptions{})
	if err != nil || cm.Data["ca-bundle.crt"] == "" {
		return nil
	}
	return []byte(cm.Data["ca-bundle.crt"])
}

// printQEEnv prints the suite's inputs as shell exports. The token is a
// command, not a value, so no secret is printed.
func printQEEnv(cmd *cobra.Command, opts *options, f qePrecheckFlags, env ocloud.QEEnv) error {
	hubKubeconfig := opts.kubeconfig
	if hubKubeconfig == "" {
		hubKubeconfig = os.Getenv("KUBECONFIG")
	}
	lines := []string{"export ECO_TEST_FEATURES=oran"}
	add := func(name, value string) {
		if value != "" {
			lines = append(lines, fmt.Sprintf("export %s=%s", name, shellQuote(value)))
		}
	}
	add("ECO_CNF_RAN_KUBECONFIG_HUB", hubKubeconfig)
	add("KUBECONFIG", f.spokeKubeconfig)
	add("ECO_CNF_RAN_HUB_APPS_DOMAIN", env.AppsDomain)
	add("ECO_CNF_RAN_CLUSTER_TEMPLATE_AFFIX", env.TemplateAffix)
	add("ECO_CNF_RAN_MOCK_SMO_NAMESPACE", env.SMONamespace)
	add("ECO_CNF_RAN_MOCK_SMO_SUBDOMAIN", env.SMOSubdomain)
	if env.OCMNamespace != "" && env.TestClient != "" {
		lines = append(lines, fmt.Sprintf(
			`export ECO_CNF_RAN_O2IMS_TOKEN="$(oc --kubeconfig %s create token %s -n %s --duration=2h)"`,
			shellQuote(hubKubeconfig), shellQuote(env.TestClient), shellQuote(env.OCMNamespace)))
	}
	_, err := fmt.Fprintln(cmd.OutOrStdout(), strings.Join(lines, "\n"))
	return err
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
