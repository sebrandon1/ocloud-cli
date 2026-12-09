// Package kube builds Kubernetes clients for the target cluster.
package kube

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/sebrandon1/ocloud-cli/internal/trace"
)

// Clients bundles the clients ocloud uses against the hub.
type Clients struct {
	Config    *rest.Config
	Kube      kubernetes.Interface
	Dyn       dynamic.Interface
	Discovery discovery.DiscoveryInterface
	// Context is the kubeconfig context in use, for display.
	Context string
	// Namespace is the context's namespace, "default" when it sets none.
	Namespace string
}

// New loads a kubeconfig the same way oc/kubectl do: explicit path, then
// $KUBECONFIG, then ~/.kube/config. caFile, when set, replaces the
// kubeconfig's certificate authority for TLS.
func New(kubeconfig, kubeContext, caFile string) (*Clients, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	if kubeconfig != "" {
		rules.ExplicitPath = kubeconfig
	}
	overrides := &clientcmd.ConfigOverrides{CurrentContext: kubeContext}
	cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, overrides)

	cfg, err := cc.ClientConfig()
	if err != nil {
		return nil, kubeconfigError(rules, err)
	}
	raw, err := cc.RawConfig()
	if err != nil {
		return nil, fmt.Errorf("reading kubeconfig: %w", err)
	}
	ctxName := raw.CurrentContext
	if kubeContext != "" {
		ctxName = kubeContext
	}
	ns, _, err := cc.Namespace()
	if err != nil || ns == "" {
		ns = "default"
	}

	if caFile != "" {
		data, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("reading --ca-file %s: %w", caFile, err)
		}
		if len(bytes.TrimSpace(data)) == 0 {
			return nil, fmt.Errorf("--ca-file %s is empty", caFile)
		}
		// Clear CAData: rest.TLSConfigFor lets an embedded CA win over CAFile,
		// so a kubeconfig CA would silently override the flag.
		cfg.CAFile = caFile
		cfg.CAData = nil
		cfg.Insecure = false
	}

	// client-go's defaults (5 requests a second, bursts of 10) throttle the
	// listing done by hub info. Raise them unless the kubeconfig set its own.
	if cfg.QPS == 0 {
		cfg.QPS, cfg.Burst = 50, 100
	}

	Traced(cfg)

	k, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating kubernetes client: %w", err)
	}
	d, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating dynamic client: %w", err)
	}
	return &Clients{
		Config:    cfg,
		Kube:      k,
		Dyn:       d,
		Discovery: k.Discovery(),
		Context:   ctxName,
		Namespace: ns,
	}, nil
}

// Traced makes cfg's transport report each request to the -v trace, preserving
// any transport wrapper already set.
func Traced(cfg *rest.Config) {
	inner := cfg.WrapTransport
	cfg.WrapTransport = func(rt http.RoundTripper) http.RoundTripper {
		if inner != nil {
			rt = inner(rt)
		}
		return trace.RoundTripper(rt)
	}
}

// ServerVersion returns the API server's GitVersion.
func (c *Clients) ServerVersion() (string, error) {
	v, err := c.Discovery.ServerVersion()
	if err != nil {
		return "", fmt.Errorf("querying the cluster version: %w", err)
	}
	return v.GitVersion, nil
}

// HasAPIGroup reports whether the server serves the given API group.
func HasAPIGroup(dc discovery.DiscoveryInterface, group string) (bool, error) {
	groups, err := dc.ServerGroups()
	if err != nil {
		return false, err
	}
	for _, g := range groups.Groups {
		if g.Name == group {
			return true, nil
		}
	}
	return false, nil
}

// kubeconfigError explains a kubeconfig that could not be loaded. client-go
// reports an empty or missing one as "no configuration has been provided,
// try setting KUBERNETES_MASTER", which is no help with a kubeconfig.
func kubeconfigError(rules *clientcmd.ClientConfigLoadingRules, err error) error {
	if !clientcmd.IsEmptyConfig(err) {
		return fmt.Errorf("loading kubeconfig: %w", err)
	}
	looked := rules.GetLoadingPrecedence()
	noneExist := true
	for _, path := range looked {
		if _, statErr := os.Stat(path); statErr == nil {
			noneExist = false
		}
	}
	msg := "no kubeconfig found: pass --kubeconfig or set KUBECONFIG"
	if env := os.Getenv(clientcmd.RecommendedConfigPathEnvVar); env != "" && noneExist {
		msg = fmt.Sprintf("KUBECONFIG names %s, which does not exist: fix KUBECONFIG or pass --kubeconfig", env)
	} else if len(looked) > 0 {
		msg += " (looked in " + strings.Join(looked, ", ") + ")"
	}
	return errors.New(msg)
}
