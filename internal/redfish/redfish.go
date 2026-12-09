// Package redfish is a minimal Redfish client for BMC power operations.
package redfish

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sebrandon1/ocloud-cli/internal/trace"
)

// Client talks to one BMC.
type Client struct {
	baseURL    string
	systemPath string
	username   string
	password   string
	http       *http.Client
}

var addressPrefixes = []string{
	"idrac-virtualmedia+",
	"redfish-virtualmedia+",
	"idrac+",
	"redfish+",
}

// New builds a client from a BareMetalHost bmc.address such as
// redfish-virtualmedia+https://192.0.2.10/redfish/v1/Systems/1.
func New(address, username, password string, insecureTLS bool) (*Client, error) {
	base, systemPath, err := normalize(address)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{}
	if insecureTLS {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // BMC certificates are often self-signed
	}
	return &Client{
		baseURL:    base,
		systemPath: systemPath,
		username:   username,
		password:   password,
		http:       &http.Client{Transport: trace.HTTP(transport), Timeout: 30 * time.Second},
	}, nil
}

// normalize strips the BMC address scheme prefixes and splits the service
// root from the computer system path.
func normalize(address string) (base, systemPath string, err error) {
	s := strings.TrimSpace(address)
	for _, prefix := range addressPrefixes {
		if strings.HasPrefix(s, prefix) {
			s = strings.TrimPrefix(s, prefix)
			break
		}
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", "", fmt.Errorf("invalid BMC address %q", address)
	}
	if i := strings.Index(u.Path, "/redfish/v1/Systems/"); i >= 0 {
		systemPath = u.Path[i:]
	}
	return u.Scheme + "://" + u.Host, systemPath, nil
}

// Ping checks that the BMC answers Redfish and returns its Redfish version.
func (c *Client) Ping(ctx context.Context) (string, error) {
	var root struct {
		RedfishVersion string `json:"RedfishVersion"`
	}
	if err := c.do(ctx, http.MethodGet, "/redfish/v1", nil, &root); err != nil {
		return "", err
	}
	return root.RedfishVersion, nil
}

// SystemPath returns the computer system path, discovering it when the BMC
// address did not include one. Discovery needs the endpoint to have exactly
// one system: on a shared endpoint such as sushy-tools, picking one could act
// on another machine.
func (c *Client) SystemPath(ctx context.Context) (string, error) {
	if c.systemPath != "" {
		return c.systemPath, nil
	}
	var collection struct {
		Members []struct {
			ODataID string `json:"@odata.id"`
		} `json:"Members"`
	}
	if err := c.do(ctx, http.MethodGet, "/redfish/v1/Systems", nil, &collection); err != nil {
		return "", err
	}
	if len(collection.Members) == 0 || collection.Members[0].ODataID == "" {
		return "", fmt.Errorf("the BMC reports no computer systems")
	}
	if len(collection.Members) > 1 {
		paths := make([]string, 0, len(collection.Members))
		for _, m := range collection.Members {
			paths = append(paths, m.ODataID)
		}
		return "", fmt.Errorf("the BMC serves %d computer systems; put one in the BMC address: %s",
			len(paths), strings.Join(paths, ", "))
	}
	return collection.Members[0].ODataID, nil
}

// PowerState returns the system's PowerState, for example "On".
func (c *Client) PowerState(ctx context.Context) (string, error) {
	path, err := c.SystemPath(ctx)
	if err != nil {
		return "", err
	}
	var system struct {
		PowerState string `json:"PowerState"`
	}
	if err := c.do(ctx, http.MethodGet, path, nil, &system); err != nil {
		return "", err
	}
	return system.PowerState, nil
}

// SetPower sends a ComputerSystem.Reset action with the given ResetType.
func (c *Client) SetPower(ctx context.Context, resetType string) error {
	path, err := c.SystemPath(ctx)
	if err != nil {
		return err
	}
	body := map[string]string{"ResetType": resetType}
	return c.do(ctx, http.MethodPost, path+"/Actions/ComputerSystem.Reset", body, nil)
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encoding the request: %w", err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return fmt.Errorf("building the request: %w", err)
	}
	req.SetBasicAuth(c.username, c.password)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close() //nolint:errcheck // read-only body

	if resp.StatusCode >= http.StatusMultipleChoices {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return fmt.Errorf("%s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(snippet)))
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return fmt.Errorf("decoding the response from %s: %w", path, err)
		}
	}
	return nil
}

// Identity reduces a BMC address to the endpoint and system it controls, so
// two BareMetalHosts that drive the same machine compare equal even when
// their driver prefixes differ. Shared emulators such as sushy-tools serve
// many systems from one host, so the system path is part of the identity.
func Identity(address string) (string, error) {
	base, systemPath, err := normalize(address)
	if err != nil {
		return "", err
	}
	return strings.ToLower(base) + strings.TrimSuffix(systemPath, "/"), nil
}
