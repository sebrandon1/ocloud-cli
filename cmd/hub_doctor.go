package cmd

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newHubDoctorCommand(opts *options) *cobra.Command {
	var (
		namespace string
		skipImage bool
	)
	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Pre-flight checks before provisioning on this hub",
		Long: `Check what provisioning depends on and print OK/WARN/FAIL with a one-line
hint for each failure:

  - the O-Cloud Manager version has a profile
  - its operand pods are ready
  - the required CRDs are served
  - Ironic's Prometheus exporter and the provisioning network mode
  - each ClusterImageSet's release image is still pullable with the hub's
    pull secret
  - which Argo CD Applications manage ClusterInstances
  - BareMetalHosts that share a BMC address
  - ACM Observability and the metric allowlist

The command exits non-zero on any FAIL.`,
		Example: `  ocloud hub doctor
  ocloud hub doctor --skip-image-check`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if fanoutRequested(opts) {
				report, err := runFleetDoctor(cmd, opts, namespace)
				if err != nil {
					return err
				}
				return finishFanout(cmd, report)
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			dopts := ocloud.DoctorOptions{OCMNamespace: namespace}
			if !skipImage {
				dopts.Images = imageChecker
			}
			if dopts.PullSecret, err = hubPullSecret(ctx, clients); err != nil && !skipImage {
				dopts.PullSecret = nil
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "note: release images not checked: %v\n", err)
			}
			return printChecks(cmd, ocloud.Doctor(ctx, clients, dopts))
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "O-Cloud Manager namespace (default: detected)")
	cmd.Flags().BoolVar(&skipImage, "skip-image-check", false, "do not contact registries for the release images")
	return cmd
}

// hubPullSecret reads the hub's own pull secret, which is what image sets
// are pulled with.
func hubPullSecret(ctx context.Context, clients *kube.Clients) ([]byte, error) {
	secret, err := clients.Kube.CoreV1().Secrets("openshift-config").Get(ctx, "pull-secret", metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("reading Secret openshift-config/pull-secret: %w", err)
	}
	data := secret.Data[corev1.DockerConfigJsonKey]
	if len(data) == 0 {
		return nil, fmt.Errorf("secret openshift-config/pull-secret has no %s", corev1.DockerConfigJsonKey)
	}
	return data, nil
}

func newHubCACommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "ca",
		Short:   "Inspect the hub's serving certificate",
		Example: `  ocloud hub ca fetch --out ./hub-ca.pem`,
	}
	cmd.AddCommand(newHubCAFetchCommand(opts))
	return cmd
}

func newHubCAFetchCommand(opts *options) *cobra.Command {
	var (
		server string
		out    string
		router bool
	)
	cmd := &cobra.Command{
		Use:   "fetch",
		Short: "Save the certificate chain the hub serves, for --ca-file",
		Long: `Collect the certificate chain the API server presents and write it as PEM.

This fixes "x509: certificate signed by unknown authority" on a hub with a
custom serving certificate, where re-downloading the kubeconfig does not help.

The chain is collected, never trusted: the SHA-256 fingerprints are printed
so you can compare them with the cluster's own value before using the file
with --ca-file. There is no insecure-TLS flag.

--router saves the CA that signs the hub's routes instead, read from
openshift-config-managed/default-ingress-cert: the CA the O2 IMS endpoint
needs, for --o2-ca.`,
		Example: `  ocloud hub ca fetch --out ./hub-ca.pem
  ocloud hub ca fetch --router --out ./router-ca.pem`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if out == "" {
				return fmt.Errorf("--out is required")
			}
			fetched, err := fetchCA(cmd.Context(), opts, server, router)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
				return fmt.Errorf("creating %s: %w", filepath.Dir(out), err)
			}
			if err := os.WriteFile(out, fetched.PEM, 0o600); err != nil {
				return fmt.Errorf("writing %s: %w", out, err)
			}
			use := "--ca-file"
			if router {
				use = "--o2-ca"
			}
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "wrote %s (mode 600)\ncompare these with the cluster's own certificates before using it with %s:\n", out, use)
			for _, fp := range fetched.Fingerprints {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "  %s\n", fp)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&server, "server", "", "API server URL or host:port (default: the kubeconfig's current context)")
	cmd.Flags().StringVar(&out, "out", "", "file to write the PEM chain to")
	cmd.Flags().BoolVar(&router, "router", false, "save the hub's router CA, for --o2-ca, instead of the API server's chain")
	cmd.MarkFlagsMutuallyExclusive("router", "server")
	return cmd
}

// fetchCA collects the API server's chain, or with router the router CA.
func fetchCA(ctx context.Context, opts *options, server string, router bool) (*ocloud.FetchedCA, error) {
	if router {
		clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
		if err != nil {
			return nil, err
		}
		return ocloud.FetchRouterCA(ctx, clients)
	}
	host, err := serverFromKubeconfig(opts, server)
	if err != nil {
		return nil, err
	}
	address, name, err := splitServer(host)
	if err != nil {
		return nil, err
	}
	return ocloud.FetchCA(ctx, address, name)
}

// serverFromKubeconfig finds the API server of the current context.
func serverFromKubeconfig(opts *options, override string) (string, error) {
	if override != "" {
		return override, nil
	}
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if opts.kubeconfig != "" {
		rules.ExplicitPath = opts.kubeconfig
	}
	overrides := &clientcmd.ConfigOverrides{CurrentContext: opts.kubeContext}
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, overrides).RawConfig()
	if err != nil {
		return "", fmt.Errorf("reading the kubeconfig's server (or pass --server): %w", err)
	}
	if cfg.CurrentContext == "" {
		return "", fmt.Errorf("no current kubeconfig context; pass --server")
	}
	if c := cfg.Contexts[cfg.CurrentContext]; c != nil {
		if cl := cfg.Clusters[c.Cluster]; cl != nil && cl.Server != "" {
			return cl.Server, nil
		}
	}
	return "", fmt.Errorf("the kubeconfig context has no server; pass --server")
}

// splitServer turns a server URL or address into host:port and the name to
// put in SNI.
func splitServer(server string) (address, name string, err error) {
	host := strings.TrimPrefix(strings.TrimPrefix(server, "https://"), "http://")
	if i := strings.Index(host, "/"); i >= 0 {
		host = host[:i]
	}
	if host == "" {
		return "", "", fmt.Errorf("%q has no host", server)
	}
	name = host
	if h, _, splitErr := net.SplitHostPort(host); splitErr == nil {
		name = h
	} else if net.ParseIP(host) != nil {
		return "", "", fmt.Errorf("%q has no port", server)
	} else {
		host = net.JoinHostPort(host, "6443")
	}
	return host, name, nil
}
