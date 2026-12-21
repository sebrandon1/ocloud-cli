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

// BootOverride is the system's one-time/continuous boot source setting.
type BootOverride struct {
	Target  string `json:"BootSourceOverrideTarget"`
	Enabled string `json:"BootSourceOverrideEnabled"`
}

// BootOverride reads the current boot source override.
func (c *Client) BootOverride(ctx context.Context) (BootOverride, error) {
	path, err := c.SystemPath(ctx)
	if err != nil {
		return BootOverride{}, err
	}
	var system struct {
		Boot BootOverride `json:"Boot"`
	}
	if err := c.do(ctx, http.MethodGet, path, nil, &system); err != nil {
		return BootOverride{}, err
	}
	return system.Boot, nil
}

// SetBootOverride sets the boot source, for example target "Pxe" with enabled
// "Once". It does not reboot the host.
func (c *Client) SetBootOverride(ctx context.Context, target, enabled string) error {
	path, err := c.SystemPath(ctx)
	if err != nil {
		return err
	}
	if current, err := c.BootOverride(ctx); err == nil &&
		current.Target == target && current.Enabled == enabled {
		return nil
	}
	body := map[string]any{
		"Boot": map[string]string{
			"BootSourceOverrideTarget":  target,
			"BootSourceOverrideEnabled": enabled,
		},
	}
	return c.do(ctx, http.MethodPatch, path, body, nil)
}

// VirtualMediaInfo is one virtual-media resource on the BMC's manager.
type VirtualMediaInfo struct {
	Path       string   `json:"path"`
	Name       string   `json:"name,omitempty"`
	Image      string   `json:"image,omitempty"`
	Inserted   bool     `json:"inserted"`
	MediaTypes []string `json:"mediaTypes,omitempty"`
	insertPath string
	ejectPath  string
}

type virtualMediaResource struct {
	ODataID    string   `json:"@odata.id"`
	Name       string   `json:"Name"`
	Image      string   `json:"Image"`
	Inserted   bool     `json:"Inserted"`
	MediaTypes []string `json:"MediaTypes"`
	Actions    struct {
		Insert struct {
			Target string `json:"target"`
		} `json:"#VirtualMedia.InsertMedia"`
		Eject struct {
			Target string `json:"target"`
		} `json:"#VirtualMedia.EjectMedia"`
	} `json:"Actions"`
}

// VirtualMedia lists the manager's virtual-media resources.
func (c *Client) VirtualMedia(ctx context.Context) ([]VirtualMediaInfo, error) {
	manager, err := c.managerPath(ctx)
	if err != nil {
		return nil, err
	}
	var collection struct {
		Members []struct {
			ODataID string `json:"@odata.id"`
		} `json:"Members"`
	}
	if err := c.do(ctx, http.MethodGet, manager+"/VirtualMedia", nil, &collection); err != nil {
		return nil, err
	}
	out := make([]VirtualMediaInfo, 0, len(collection.Members))
	for _, member := range collection.Members {
		if member.ODataID == "" {
			continue
		}
		var resource virtualMediaResource
		if err := c.do(ctx, http.MethodGet, member.ODataID, nil, &resource); err != nil {
			return nil, err
		}
		out = append(out, VirtualMediaInfo{
			Path:       member.ODataID,
			Name:       resource.Name,
			Image:      resource.Image,
			Inserted:   resource.Inserted,
			MediaTypes: resource.MediaTypes,
			insertPath: resource.Actions.Insert.Target,
			ejectPath:  resource.Actions.Eject.Target,
		})
	}
	return out, nil
}

// InsertVirtualMedia mounts an image on the first usable virtual-media
// resource. CD/DVD-capable resources are preferred.
func (c *Client) InsertVirtualMedia(ctx context.Context, image string) error {
	media, err := c.VirtualMedia(ctx)
	if err != nil {
		return err
	}
	for _, m := range media {
		if m.Inserted && m.Image == image {
			return nil
		}
	}
	chosen, err := chooseVirtualMedia(media, false)
	if err != nil {
		return err
	}
	if chosen.insertPath == "" {
		return fmt.Errorf("virtual media %s has no InsertMedia action", chosen.Path)
	}
	body := map[string]any{"Image": image, "Inserted": true, "WriteProtected": true}
	return c.do(ctx, http.MethodPost, chosen.insertPath, body, nil)
}

// EjectVirtualMedia ejects the first inserted virtual-media resource.
func (c *Client) EjectVirtualMedia(ctx context.Context) error {
	media, err := c.VirtualMedia(ctx)
	if err != nil {
		return err
	}
	inserted := false
	for _, m := range media {
		inserted = inserted || m.Inserted
	}
	if !inserted {
		return nil
	}
	chosen, err := chooseVirtualMedia(media, true)
	if err != nil {
		return err
	}
	if chosen.ejectPath == "" {
		return fmt.Errorf("virtual media %s has no EjectMedia action", chosen.Path)
	}
	return c.do(ctx, http.MethodPost, chosen.ejectPath, map[string]any{}, nil)
}

func chooseVirtualMedia(media []VirtualMediaInfo, inserted bool) (VirtualMediaInfo, error) {
	var fallback *VirtualMediaInfo
	for i := range media {
		m := &media[i]
		if m.Inserted != inserted {
			continue
		}
		if fallback == nil {
			fallback = m
		}
		for _, mediaType := range m.MediaTypes {
			if strings.EqualFold(mediaType, "CD") || strings.EqualFold(mediaType, "DVD") {
				return *m, nil
			}
		}
	}
	if fallback != nil {
		return *fallback, nil
	}
	state := "inserted"
	if !inserted {
		state = "available"
	}
	return VirtualMediaInfo{}, fmt.Errorf("the BMC has no %s virtual-media resource", state)
}

func (c *Client) managerPath(ctx context.Context) (string, error) {
	system, err := c.SystemPath(ctx)
	if err != nil {
		return "", err
	}
	var body struct {
		Links struct {
			ManagedBy []struct {
				ODataID string `json:"@odata.id"`
			} `json:"ManagedBy"`
		} `json:"Links"`
	}
	if err := c.do(ctx, http.MethodGet, system, nil, &body); err != nil {
		return "", err
	}
	if len(body.Links.ManagedBy) == 1 && body.Links.ManagedBy[0].ODataID != "" {
		return strings.TrimSuffix(body.Links.ManagedBy[0].ODataID, "/"), nil
	}
	var managers struct {
		Members []struct {
			ODataID string `json:"@odata.id"`
		} `json:"Members"`
	}
	if err := c.do(ctx, http.MethodGet, "/redfish/v1/Managers", nil, &managers); err != nil {
		return "", err
	}
	if len(managers.Members) != 1 || managers.Members[0].ODataID == "" {
		return "", fmt.Errorf("the BMC does not identify one manager for virtual media")
	}
	return strings.TrimSuffix(managers.Members[0].ODataID, "/"), nil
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
