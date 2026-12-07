package ocloud

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
	"github.com/sebrandon1/ocloud-cli/internal/trace"
)

// Condition types and labels the verify checks read.
const (
	annotationDetached = "baremetalhost.metal3.io/detached"
	bmhProvisioned     = "provisioned"
	consoleNamespace   = "openshift-console"
)

// CertInfo is the part of a server certificate the checks compare.
type CertInfo struct {
	NotBefore time.Time
	Issuer    string
	DNSNames  []string
}

// TLSProbe returns the certificate the address serves. The certificate is
// not trusted or used to authenticate; it is only compared, because the
// point is to tell the new cluster's certificate from an old one on a stale
// VIP.
type TLSProbe func(ctx context.Context, address, serverName string) (CertInfo, error)

// DefaultTLSProbe collects the certificate without verifying it.
var DefaultTLSProbe TLSProbe = probeCertificate

func probeCertificate(ctx context.Context, address, serverName string) (CertInfo, error) {
	dialer := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: 10 * time.Second},
		Config: &tls.Config{
			// Comparison only: nothing is trusted from this handshake.
			InsecureSkipVerify: true,
			ServerName:         serverName,
			MinVersion:         tls.VersionTLS12,
		},
	}
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return CertInfo{}, err
	}
	defer func() { _ = conn.Close() }()
	tc, ok := conn.(*tls.Conn)
	if !ok {
		return CertInfo{}, errors.New("not a TLS connection")
	}
	return certInfo(tc.ConnectionState().PeerCertificates[0]), nil
}

func certInfo(c *x509.Certificate) CertInfo {
	return CertInfo{NotBefore: c.NotBefore, Issuer: c.Issuer.String(), DNSNames: c.DNSNames}
}

// HTTPProbe GETs a URL and returns the status code.
type HTTPProbe func(ctx context.Context, url string) (int, error)

// DefaultHTTPProbe uses a short-timeout client.
var DefaultHTTPProbe HTTPProbe = func(ctx context.Context, url string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second, Transport: trace.HTTP(http.DefaultTransport)}).Do(req)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	return resp.StatusCode, nil
}

// VerifyOptions configures VerifyCluster.
type VerifyOptions struct {
	// NodeIP is a control-plane node's address; it serves the same API and
	// console certificate as the DNS names.
	NodeIP string
	// APIHost overrides api.<cluster>.<baseDomain>.
	APIHost string
	// ConsoleURL may override the discovered console route.
	ConsoleURL string
	Probe      TLSProbe
	Get        HTTPProbe

	baseDomain string
}

// clusterBaseDomain reads the base domain from the cluster's
// ClusterInstance, or "" when it cannot be read.
func clusterBaseDomain(ctx context.Context, c *kube.Clients, cluster string) string {
	ci, err := c.Dyn.Resource(kube.GVRClusterInstance).Namespace(cluster).Get(ctx, cluster, metav1.GetOptions{})
	if err != nil {
		return ""
	}
	return str(ci, "spec", "baseDomain")
}

// clusterFQDN is <cluster>.<baseDomain>, or just the cluster name.
func clusterFQDN(cluster, baseDomain string) string {
	switch {
	case baseDomain == "", baseDomain == cluster:
		return cluster
	case strings.HasPrefix(baseDomain, cluster+"."):
		return baseDomain
	}
	return cluster + "." + baseDomain
}

// VerifyCluster proves a spoke is managed the O-Cloud Manager way: the
// operator set its templateId, ACM sees it available, its hosts are not
// detached, and the API and console names serve the new cluster's
// certificate rather than an old one.
func VerifyCluster(ctx context.Context, c *kube.Clients, cluster string, p version.Profile, opts VerifyOptions) []Check {
	if opts.Probe == nil {
		opts.Probe = DefaultTLSProbe
	}
	if opts.Get == nil {
		opts.Get = DefaultHTTPProbe
	}
	var checks []Check
	mc := checkManagedCluster(ctx, c, cluster, p)
	checks = append(checks, mc)
	if mc.Status == CheckFail {
		// Without the ManagedCluster the cluster DNS name proves nothing.
		return checks
	}
	// The cluster's names are <name>.<baseDomain>, from its ClusterInstance.
	opts.baseDomain = clusterBaseDomain(ctx, c, cluster)
	checks = append(checks, checkHosts(ctx, c, cluster)...)
	checks = append(checks, checkAPI(ctx, c, cluster, opts)...)
	return checks
}

func checkManagedCluster(ctx context.Context, c *kube.Clients, cluster string, p version.Profile) Check {
	const what = "managed cluster"
	mc, err := c.Dyn.Resource(kube.GVRManagedCluster).Get(ctx, cluster, metav1.GetOptions{})
	if err != nil {
		return fail(what, fmt.Sprintf("reading ManagedCluster %s: %v", cluster, err))
	}
	available := conditionStatus(mc, conditionMCAvailable)
	templateID := mc.GetLabels()[p.TemplateIDLabel]
	switch {
	case templateID == "":
		return fail(what, "no "+p.TemplateIDLabel+" label; the cluster was not provisioned by O-Cloud Manager")
	case available != string(metav1.ConditionTrue):
		return fail(what, "available="+available+", templateId="+templateID)
	}
	return ok(what, "available=True, templateId="+templateID)
}

// checkHosts requires every host of the cluster to be provisioned and not
// detached; hardware sensor metrics only exist for attached hosts. The
// hosts are found through the ProvisioningRequest's AllocatedNodes, because
// O-Cloud Manager keeps its BareMetalHosts in the resource pool's namespace.
func checkHosts(ctx context.Context, c *kube.Clients, cluster string) []Check {
	refs, err := clusterHosts(ctx, c, cluster)
	if err != nil {
		return []Check{fail("hosts", err.Error())}
	}
	if len(refs) == 0 {
		return []Check{fail("hosts", "no BareMetalHosts for "+cluster)}
	}
	for _, ref := range refs {
		ns, name, _ := strings.Cut(ref, "/")
		b, err := c.Dyn.Resource(kube.GVRBareMetalHost).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return []Check{fail("hosts", fmt.Sprintf("reading BareMetalHost %s: %v", ref, err))}
		}
		if _, detached, _ := unstructured.NestedString(b.Object, "metadata", "annotations", annotationDetached); detached {
			return []Check{fail("hosts", ref+" is marked detached")}
		}
		if state := str(b, "status", "provisioning", "state"); state != bmhProvisioned {
			return []Check{fail("hosts", ref+" is "+dashValue(state)+", want "+bmhProvisioned)}
		}
	}
	sort.Strings(refs)
	return []Check{ok("hosts", strings.Join(refs, ", ")+" provisioned")}
}

// clusterHosts lists namespace/name BareMetalHost references: the
// AllocatedNodes of the cluster's ProvisioningRequest, or the
// BareMetalHosts in the ClusterInstance's namespace when there is none.
func clusterHosts(ctx context.Context, c *kube.Clients, cluster string) ([]string, error) {
	prs, err := c.Dyn.Resource(kube.GVRProvisioningRequest).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing ProvisioningRequests: %w", err)
	}
	var request string
	for i := range prs.Items {
		if str(&prs.Items[i], "spec", "name") == cluster {
			request = prs.Items[i].GetName()
		}
	}
	if request != "" {
		nodes, err := c.Dyn.Resource(kube.GVRAllocatedNode).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, fmt.Errorf("listing AllocatedNodes: %w", err)
		}
		var refs []string
		for i := range nodes.Items {
			n := &nodes.Items[i]
			if str(n, "spec", "nodeAllocationRequest") != request {
				continue
			}
			ns, id := str(n, "spec", "hwMgrNodeNs"), str(n, "spec", "hwMgrNodeId")
			if ns != "" && id != "" {
				refs = append(refs, ns+"/"+id)
			}
		}
		if len(refs) > 0 {
			return refs, nil
		}
	}
	list, err := c.Dyn.Resource(kube.GVRBareMetalHost).Namespace(cluster).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing BareMetalHosts in %s: %w", cluster, err)
	}
	refs := make([]string, 0, len(list.Items))
	for i := range list.Items {
		refs = append(refs, cluster+"/"+list.Items[i].GetName())
	}
	return refs, nil
}

// checkAPI compares the certificate the API DNS name serves with the one a
// node IP serves. A stale VIP serving an old cluster has a different
// certificate: an old notBefore and usually a different issuer.
func checkAPI(ctx context.Context, c *kube.Clients, cluster string, opts VerifyOptions) []Check {
	apiHost := opts.APIHost
	if apiHost == "" {
		apiHost = "api." + clusterFQDN(cluster, opts.baseDomain)
	}
	name := "api reachable"
	if opts.NodeIP != "" {
		name = "api certificate"
	}
	api := apiCheck(ctx, apiHost, opts, name)
	return []Check{api, checkConsole(ctx, c, cluster, opts)}
}

func apiCheck(ctx context.Context, apiHost string, opts VerifyOptions, name string) Check {
	viaName, err := opts.Probe(ctx, net.JoinHostPort(apiHost, "6443"), apiHost)
	if err != nil {
		return fail(name, fmt.Sprintf("%s: %v", apiHost, err))
	}
	if opts.NodeIP == "" {
		return ok(name, apiHost+" serves a certificate issued by "+viaName.Issuer)
	}
	viaIP, err := opts.Probe(ctx, net.JoinHostPort(opts.NodeIP, "6443"), apiHost)
	if err != nil {
		return fail(name, fmt.Sprintf("%s: %v", opts.NodeIP, err))
	}
	if !viaName.NotBefore.Equal(viaIP.NotBefore) || viaName.Issuer != viaIP.Issuer {
		return fail(name, fmt.Sprintf("%s serves notBefore=%s issuer=%q but %s serves notBefore=%s issuer=%q: %s likely points at another cluster",
			apiHost, viaName.NotBefore.UTC().Format(time.RFC3339), viaName.Issuer,
			opts.NodeIP, viaIP.NotBefore.UTC().Format(time.RFC3339), viaIP.Issuer, apiHost))
	}
	return ok(name, fmt.Sprintf("%s and %s serve the same certificate (notBefore %s, issuer %q)",
		apiHost, opts.NodeIP, viaName.NotBefore.UTC().Format(time.RFC3339), viaName.Issuer))
}

// consoleURL is the spoke's console, from its ClusterInstance base domain
// unless --console-url is given.
func consoleURL(ctx context.Context, c *kube.Clients, cluster string, opts VerifyOptions) (string, error) {
	if opts.ConsoleURL != "" {
		return opts.ConsoleURL, nil
	}
	ci, err := c.Dyn.Resource(kube.GVRClusterInstance).Namespace(cluster).Get(ctx, cluster, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("reading ClusterInstance %s/%s for the base domain: %w", cluster, cluster, err)
	}
	domain := str(ci, "spec", "baseDomain")
	if domain == "" {
		return "", errors.New("the ClusterInstance has no baseDomain; pass --console-url")
	}
	return "https://console-openshift-console.apps." + clusterFQDN(cluster, domain), nil
}

func checkConsole(ctx context.Context, c *kube.Clients, cluster string, opts VerifyOptions) Check {
	url, err := consoleURL(ctx, c, cluster, opts)
	if err != nil {
		return fail("console", err.Error())
	}
	code, err := opts.Get(ctx, url)
	var untrusted x509.UnknownAuthorityError
	switch {
	case errors.As(err, &untrusted):
		return warn("console", url+" serves a certificate this machine does not trust; pass --console-ca with the router CA to check it")
	case err != nil:
		return fail("console", fmt.Sprintf("%s: %v", url, err))
	case code >= 500:
		return fail("console", fmt.Sprintf("%s answered %d", url, code))
	}
	return ok("console", fmt.Sprintf("%s answered %d", url, code))
}

func dashValue(s string) string {
	if s == "" {
		return "(empty)"
	}
	return s
}

// HTTPProbeWithCA returns a probe that trusts the PEM certificates in ca,
// for a lab router whose CA the system does not know.
func HTTPProbeWithCA(ca []byte) (HTTPProbe, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("no certificates in the CA file")
	}
	return func(ctx context.Context, url string) (int, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return 0, err
		}
		resp, err := (&http.Client{Timeout: 10 * time.Second, Transport: trace.HTTP(&http.Transport{TLSClientConfig: &tls.Config{
			RootCAs:    pool,
			MinVersion: tls.VersionTLS12,
		}})}).Do(req)
		if err != nil {
			return 0, err
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		return resp.StatusCode, nil
	}, nil
}
