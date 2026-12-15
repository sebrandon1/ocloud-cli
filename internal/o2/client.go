// Package o2 is a client for the O-RAN O2 IMS REST APIs: the infrastructure
// inventory (v2), and later clusters, alarms, artifacts and provisioning.
// The types follow the OpenAPI specs vendored under api/o2/spec, which
// hack/o2-sync.sh refreshes from oran-o2ims.
package o2

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sebrandon1/ocloud-cli/internal/trace"
)

// InventoryPrefix is the O2 infrastructure inventory API root.
const InventoryPrefix = "/O2ims_infrastructureInventory/v2"

// ErrUnauthorized means the endpoint rejected the token.
var ErrUnauthorized = errors.New("the O2 endpoint rejected the token")

// Client talks to one O2 IMS endpoint.
type Client struct {
	// BaseURL is the scheme and host, such as https://o2ims.apps.example.com.
	BaseURL string
	Token   string
	HTTP    *http.Client
	// transport is the unwrapped transport, so WithServerName can clone it
	// after HTTP.Transport has been wrapped for tracing.
	transport *http.Transport
	// ServerName overrides the TLS server name, for reaching a service by
	// IP through a port-forward while still verifying its certificate.
	ServerName string
	// CAFallback, when set, is asked once for a CA bundle after the
	// endpoint's certificate fails verification, such as a lab router's CA
	// read from the hub. The request is then retried trusting it.
	CAFallback   func(ctx context.Context) ([]byte, error)
	fallbackUsed bool
	// TokenHint, when set, says where the token came from and how to replace
	// it; it is appended to a rejected-token error.
	TokenHint string
}

// caHint ends an unknown-authority error with where the CA comes from.
const caHint = "the endpoint's certificate is not trusted: pass --o2-ca with the router CA " +
	"(on OpenShift, the ca-bundle.crt key of ConfigMap openshift-config-managed/default-ingress-cert), " +
	"or point --kubeconfig at the hub so ocloud reads it"

// New returns a client with a 30s timeout.
func New(baseURL, token string) (*Client, error) {
	return NewWithCA(baseURL, token, nil)
}

// NewWithCA is New with a PEM CA bundle to trust for a lab endpoint whose
// router certificate the system does not know. A nil CA keeps the system
// roots; there is deliberately no skip-verify option.
func NewWithCA(baseURL, token string, ca []byte) (*Client, error) {
	if baseURL == "" {
		return nil, errors.New("no O2 endpoint given")
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("%q is not an endpoint URL", baseURL)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if ca != nil {
		pool, err := caPool(ca)
		if err != nil {
			return nil, err
		}
		transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	}
	return &Client{BaseURL: strings.TrimSuffix(baseURL, "/"), Token: token, transport: transport,
		HTTP: &http.Client{Timeout: 30 * time.Second, Transport: trace.HTTP(transport)}}, nil
}

// caPool is the system roots plus the PEM bundle ca.
func caPool(ca []byte) (*x509.CertPool, error) {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("no certificates in the CA bundle")
	}
	return pool, nil
}

// trust adds ca to the roots the client verifies the endpoint with.
func (c *Client) trust(ca []byte) error {
	pool, err := caPool(ca)
	if err != nil {
		return err
	}
	base := c.transport
	if base == nil {
		base = http.DefaultTransport.(*http.Transport)
	}
	c.transport = base.Clone()
	if c.transport.TLSClientConfig == nil {
		c.transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	} else {
		c.transport.TLSClientConfig = c.transport.TLSClientConfig.Clone()
	}
	c.transport.TLSClientConfig.RootCAs = pool
	c.HTTP.Transport = trace.HTTP(c.transportWithName())
	return nil
}

// isUnknownAuthority reports whether err is a certificate signed by a CA the
// client does not trust.
func isUnknownAuthority(err error) bool {
	var unknown x509.UnknownAuthorityError
	return errors.As(err, &unknown)
}

// get fetches path into out, with the token and optional query.
func (c *Client) get(ctx context.Context, path string, out any) error {
	return c.request(ctx, http.MethodGet, path, nil, "", out)
}

// WithServerName sets the TLS server name to verify, which is how a service
// reached by IP through a port-forward is still checked against its own
// certificate, and returns the client for chaining.
func (c *Client) WithServerName(name string) *Client {
	c.ServerName = name
	c.HTTP.Transport = trace.HTTP(c.transportWithName())
	return c
}

// transportWithName returns the transport with the server name applied.
func (c *Client) transportWithName() *http.Transport {
	base := c.transport
	if base == nil {
		base = http.DefaultTransport.(*http.Transport)
	}
	cloned := base.Clone()
	if cloned.TLSClientConfig == nil {
		cloned.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	} else {
		cloned.TLSClientConfig = cloned.TLSClientConfig.Clone()
	}
	cloned.TLSClientConfig.ServerName = c.ServerName
	return cloned
}

// newRequest builds a request; a nil body means none.
func (c *Client) newRequest(ctx context.Context, method, path string, body []byte, contentType string) (*http.Request, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	return req, nil
}

// send performs one call. When the endpoint's certificate is signed by an
// unknown CA, it asks CAFallback once for the router CA, trusts it for the
// rest of the client's life and retries; a certificate it still cannot
// verify ends with the hint on where the CA comes from.
func (c *Client) send(ctx context.Context, method, path string, encoded []byte, contentType string) (*http.Response, error) {
	req, err := c.newRequest(ctx, method, path, encoded, contentType)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil && isUnknownAuthority(err) && c.CAFallback != nil && !c.fallbackUsed {
		c.fallbackUsed = true
		if ca, caErr := c.CAFallback(ctx); caErr == nil && c.trust(ca) == nil {
			if req, err = c.newRequest(ctx, method, path, encoded, contentType); err != nil {
				return nil, err
			}
			resp, err = c.HTTP.Do(req)
		}
	}
	if err != nil {
		if isUnknownAuthority(err) {
			return nil, fmt.Errorf("requesting %s: %w; %s", path, err, caHint)
		}
		return nil, fmt.Errorf("requesting %s: %w", path, err)
	}
	return resp, nil
}

// request performs one call. A nil body means no body; contentType is set
// for writes (application/json, or a patch media type).
func (c *Client) request(ctx context.Context, method, path string, body any, contentType string, out any) error {
	var encoded []byte
	if body != nil {
		var err error
		if encoded, err = json.Marshal(body); err != nil {
			return err
		}
	}
	resp, err := c.send(ctx, method, path, encoded, contentType)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		if c.TokenHint != "" {
			return fmt.Errorf("%s: %w (%s); %s", path, ErrUnauthorized, resp.Status, c.TokenHint)
		}
		return fmt.Errorf("%s: %w (%s)", path, ErrUnauthorized, resp.Status)
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		if message := routerError(path, resp.StatusCode, resp.Header.Get("Content-Type"), responseBody); message != "" {
			return errors.New(message)
		}
		return fmt.Errorf("%s answered %s: %s", path, resp.Status, strings.TrimSpace(string(responseBody)))
	}
	if out == nil || len(responseBody) == 0 {
		return nil
	}
	if err := json.Unmarshal(responseBody, out); err != nil {
		return fmt.Errorf("decoding %s: %w", path, err)
	}
	return nil
}

// DeploymentManager is one O2 deployment manager.
type DeploymentManager struct {
	DeploymentManagerID string `json:"deploymentManagerId" yaml:"deploymentManagerId"`
	Name                string `json:"name" yaml:"name"`
	Description         string `json:"description,omitempty" yaml:"description"`
	ServiceURI          string `json:"serviceUri,omitempty" yaml:"serviceUri"`
}

// OCloudSite is one O-Cloud site.
type OCloudSite struct {
	OCloudSiteID         string   `json:"oCloudSiteId" yaml:"oCloudSiteId"`
	GlobalLocationID     string   `json:"globalLocationId,omitempty" yaml:"globalLocationId"`
	OCloudServiceURI     string   `json:"oCloudServiceUri,omitempty" yaml:"oCloudServiceUri"`
	DeploymentManagerIDs []string `json:"deploymentManagerIds,omitempty" yaml:"deploymentManagerIds"`
}

// ResourcePool is one pool of resources.
type ResourcePool struct {
	ResourcePoolID   string         `json:"resourcePoolId" yaml:"resourcePoolId"`
	Name             string         `json:"name" yaml:"name"`
	Description      string         `json:"description,omitempty" yaml:"description"`
	GlobalLocationID string         `json:"globalLocationId,omitempty" yaml:"globalLocationId"`
	OCloudSiteID     string         `json:"oCloudSiteId,omitempty" yaml:"oCloudSiteId"`
	Extensions       map[string]any `json:"extensions,omitempty" yaml:"extensions"`
}

// Resource is one resource in a pool.
type Resource struct {
	ResourceID     string         `json:"resourceId" yaml:"resourceId"`
	ResourceTypeID string         `json:"resourceTypeId" yaml:"resourceTypeId"`
	Description    string         `json:"description,omitempty" yaml:"description"`
	Elements       map[string]any `json:"elements,omitempty" yaml:"elements"`
}

// ResourceType describes what a resource is.
type ResourceType struct {
	ResourceTypeID    string `json:"resourceTypeId" yaml:"resourceTypeId"`
	Name              string `json:"name" yaml:"name"`
	Description       string `json:"description,omitempty" yaml:"description"`
	AlarmDictionaryID string `json:"alarmDictionaryId,omitempty" yaml:"alarmDictionaryId"`
}

// Location is one global location.
type Location struct {
	GlobalLocationID string `json:"globalLocationId" yaml:"globalLocationId"`
	ResourceURI      string `json:"resourceUri,omitempty" yaml:"resourceUri"`
	ParentLocationID string `json:"parentLocationId,omitempty" yaml:"parentLocationId"`
}

// getList decodes a collection. The O2 API returns a bare JSON array; a
// wrapped object keyed by name is also accepted, for proxies and older
// shapes.
func (c *Client) getList(ctx context.Context, path, key string, out any) error {
	var raw json.RawMessage
	if err := c.get(ctx, path, &raw); err != nil {
		return err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, out); err != nil {
			return fmt.Errorf("decoding %s: %w", path, err)
		}
		return nil
	}
	var wrapper map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &wrapper); err != nil {
		return fmt.Errorf("decoding %s: %w", path, err)
	}
	value, ok := wrapper[key]
	if !ok {
		return fmt.Errorf("%s: response has no %q field", path, key)
	}
	if err := json.Unmarshal(value, out); err != nil {
		return fmt.Errorf("decoding %s: %w", path, err)
	}
	return nil
}

// DeploymentManagers lists the deployment managers.
func (c *Client) DeploymentManagers(ctx context.Context) ([]DeploymentManager, error) {
	var out []DeploymentManager
	err := c.getList(ctx, InventoryPrefix+"/deploymentManagers", "deploymentManagers", &out)
	return out, err
}

// OCloudSites lists the O-Cloud sites.
func (c *Client) OCloudSites(ctx context.Context) ([]OCloudSite, error) {
	var out []OCloudSite
	err := c.getList(ctx, InventoryPrefix+"/oCloudSites", "oCloudSites", &out)
	return out, err
}

// ResourcePools lists the resource pools.
func (c *Client) ResourcePools(ctx context.Context) ([]ResourcePool, error) {
	var out []ResourcePool
	err := c.getList(ctx, InventoryPrefix+"/resourcePools", "resourcePools", &out)
	return out, err
}

// Resources lists a pool's resources.
func (c *Client) Resources(ctx context.Context, poolID string) ([]Resource, error) {
	var out []Resource
	path := InventoryPrefix + "/resourcePools/" + url.PathEscape(poolID) + "/resources"
	err := c.getList(ctx, path, "resources", &out)
	return out, err
}

// ResourceTypes lists the resource types.
func (c *Client) ResourceTypes(ctx context.Context) ([]ResourceType, error) {
	var out []ResourceType
	err := c.getList(ctx, InventoryPrefix+"/resourceTypes", "resourceTypes", &out)
	return out, err
}

// Locations lists the global locations.
func (c *Client) Locations(ctx context.Context) ([]Location, error) {
	var out []Location
	err := c.getList(ctx, InventoryPrefix+"/locations", "globalLocations", &out)
	return out, err
}

// routerError is the one-line error for an OpenShift router page, or empty
// when the answer is not one.
func routerError(path string, status int, contentType string, body []byte) string {
	if !routerUnavailable(status, contentType, body) {
		return ""
	}
	return fmt.Sprintf("%s: %s unavailable (%d from the router: no ready pods behind the route); check: ocloud hub info",
		path, serviceForPath(path), status)
}

// routerUnavailable reports whether the response is an OpenShift router page
// for a service with no ready pods, rather than an API answer.
func routerUnavailable(status int, contentType string, body []byte) bool {
	if status != http.StatusBadGateway && status != http.StatusServiceUnavailable {
		return false
	}
	return strings.Contains(contentType, "text/html") ||
		strings.HasPrefix(strings.TrimSpace(string(body)), "<")
}

// serviceForPath names the O2 server an API path belongs to, for an error that
// says which one is down.
func serviceForPath(path string) string {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	for _, service := range []struct {
		root string
		name string
	}{
		{InventoryRoot, "resource server"},
		{ClusterRoot, "cluster server"},
		{ArtifactsRoot, "artifacts server"},
		{ProvisioningRoot, "provisioning server"},
		{MonitoringRoot, "alarms server"},
	} {
		if strings.HasPrefix(path, service.root+"/") || path == service.root {
			return service.name
		}
	}
	return "the O2 service"
}
