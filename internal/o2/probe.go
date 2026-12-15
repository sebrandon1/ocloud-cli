package o2

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Major roots, the unversioned path each service serves api_versions under.
const (
	InventoryRoot    = "/O2ims_infrastructureInventory"
	ClusterRoot      = "/O2ims_infrastructureCluster"
	ArtifactsRoot    = "/O2ims_infrastructureArtifacts"
	ProvisioningRoot = "/O2ims_infrastructureProvisioning"
)

// RawResponse is one API response, returned even when the status is not 2xx
// so a health check can report it.
type RawResponse struct {
	Status int
	Header http.Header
	Body   []byte
}

// GetRaw fetches path and returns its status, headers and body.
func (c *Client) GetRaw(ctx context.Context, path string) (*RawResponse, error) {
	req, err := c.newRequest(ctx, http.MethodGet, path, nil, "")
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("requesting %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	return &RawResponse{Status: resp.StatusCode, Header: resp.Header, Body: body}, nil
}

// APIVersions is the api_versions document a service serves.
type APIVersions struct {
	URIPrefix   string   `json:"uriPrefix" yaml:"uriPrefix"`
	APIVersions []string `json:"apiVersions" yaml:"apiVersions"`
}

// APIVersionsReport is one service's api_versions probe.
type APIVersionsReport struct {
	Status        int      `json:"status" yaml:"status"`
	VersionHeader string   `json:"versionHeader,omitempty" yaml:"versionHeader,omitempty"`
	URIPrefix     string   `json:"uriPrefix,omitempty" yaml:"uriPrefix,omitempty"`
	Versions      []string `json:"versions,omitempty" yaml:"versions,omitempty"`
	Error         string   `json:"error,omitempty" yaml:"error,omitempty"`
}

// OK reports whether the probe got a 2xx answer.
func (r APIVersionsReport) OK() bool { return r.Error == "" && r.Status >= 200 && r.Status <= 299 }

// ProbeAPIVersions GETs <root>/api_versions and reports the HTTP status, the
// Version header and the versions document.
func (c *Client) ProbeAPIVersions(ctx context.Context, root string) APIVersionsReport {
	resp, err := c.GetRaw(ctx, root+"/api_versions")
	if err != nil {
		return APIVersionsReport{Error: err.Error()}
	}
	report := APIVersionsReport{Status: resp.Status, VersionHeader: resp.Header.Get("Version")}
	var doc APIVersions
	if jsonErr := json.Unmarshal(resp.Body, &doc); jsonErr == nil {
		report.URIPrefix, report.Versions = doc.URIPrefix, doc.APIVersions
	}
	if !report.OK() {
		report.Error = routerError(root+"/api_versions", resp.Status, resp.Header.Get("Content-Type"), resp.Body)
		if report.Error == "" {
			report.Error = fmt.Sprintf("HTTP %d: %s", resp.Status, strings.TrimSpace(string(resp.Body)))
		}
	}
	return report
}
