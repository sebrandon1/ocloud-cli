// Package registry checks that a container image still exists, using the
// credentials from a dockerconfigjson pull secret. It speaks just enough of
// the OCI distribution API (manifest HEAD plus basic and bearer token auth)
// to answer "is this release image still pullable?".
package registry

import (
	"context"
	"encoding/base64"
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

// manifestTypes are the manifest media types a release image may use.
var manifestTypes = []string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}

// ErrNotFound means the registry answered and the image does not exist,
// for example a pruned CI nightly.
var ErrNotFound = errors.New("manifest unknown")

// Ref is a parsed image reference.
type Ref struct {
	Host       string
	Repository string
	Reference  string // tag or digest
}

// ParseRef splits host/repo[:tag|@digest]. A reference without a registry
// host is rejected; release images always name their registry.
func ParseRef(image string) (Ref, error) {
	host, rest, ok := strings.Cut(image, "/")
	if !ok || !strings.ContainsAny(host, ".:") && host != "localhost" {
		return Ref{}, fmt.Errorf("image %q has no registry host", image)
	}
	var repo, reference string
	if i := strings.Index(rest, "@"); i >= 0 {
		// A digest wins over a tag in "repo:tag@sha256:…".
		repo, reference = rest[:i], rest[i+1:]
		if j := strings.LastIndex(repo, ":"); j >= 0 {
			repo = repo[:j]
		}
	} else if i := strings.LastIndex(rest, ":"); i >= 0 {
		repo, reference = rest[:i], rest[i+1:]
	} else {
		repo, reference = rest, "latest"
	}
	if repo == "" || reference == "" {
		return Ref{}, fmt.Errorf("image %q is not a valid reference", image)
	}
	return Ref{Host: host, Repository: repo, Reference: reference}, nil
}

// Credentials maps registry hosts to user/password pairs.
type Credentials map[string][2]string

// ParseDockerConfig reads the auths of a dockerconfigjson document.
func ParseDockerConfig(b []byte) (Credentials, error) {
	var cfg struct {
		Auths map[string]struct {
			Auth     string `json:"auth"`
			Username string `json:"username"`
			Password string `json:"password"`
		} `json:"auths"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("parsing pull secret: %w", err)
	}
	creds := Credentials{}
	for host, a := range cfg.Auths {
		user, pass := a.Username, a.Password
		if a.Auth != "" {
			raw, err := base64.StdEncoding.DecodeString(a.Auth)
			if err != nil {
				return nil, fmt.Errorf("pull secret entry for %s: auth is not base64", host)
			}
			user, pass, _ = strings.Cut(string(raw), ":")
		}
		creds[strings.TrimPrefix(strings.TrimPrefix(host, "https://"), "http://")] = [2]string{user, pass}
	}
	return creds, nil
}

// Client checks images. The zero value is not usable; use New.
type Client struct {
	HTTP  *http.Client
	Creds Credentials
	// Scheme is "https" except in tests.
	Scheme string
}

// New returns a client with a 30s timeout and system TLS roots.
func New(creds Credentials) *Client {
	return &Client{HTTP: &http.Client{Timeout: 30 * time.Second, Transport: trace.HTTP(http.DefaultTransport)},
		Creds: creds, Scheme: "https"}
}

// Head returns the digest of an image manifest, ErrNotFound if the registry
// does not have it, or another error when the registry cannot be asked.
func (c *Client) Head(ctx context.Context, image string) (string, error) {
	ref, err := ParseRef(image)
	if err != nil {
		return "", err
	}
	manifestURL := fmt.Sprintf("%s://%s/v2/%s/manifests/%s", c.Scheme, ref.Host, ref.Repository, ref.Reference)

	resp, err := c.head(ctx, manifestURL, "")
	if err != nil {
		return "", err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		auth, err := c.authorize(ctx, ref, resp.Header.Get("WWW-Authenticate"))
		if err != nil {
			return "", err
		}
		if resp, err = c.head(ctx, manifestURL, auth); err != nil {
			return "", err
		}
	}
	switch resp.StatusCode {
	case http.StatusOK:
		digest := resp.Header.Get("Docker-Content-Digest")
		if digest == "" && strings.HasPrefix(ref.Reference, "sha256:") {
			digest = ref.Reference
		}
		return digest, nil
	case http.StatusNotFound:
		return "", fmt.Errorf("%s: %w", image, ErrNotFound)
	default:
		return "", fmt.Errorf("%s: registry answered %s", image, resp.Status)
	}
}

func (c *Client) head(ctx context.Context, u, auth string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", strings.Join(manifestTypes, ", "))
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("contacting registry: %w", err)
	}
	_ = resp.Body.Close()
	return resp, nil
}

// authorize answers a 401 challenge with basic auth or a bearer token.
func (c *Client) authorize(ctx context.Context, ref Ref, challenge string) (string, error) {
	cred := c.Creds[ref.Host]
	user, pass := cred[0], cred[1]
	scheme, params := parseChallenge(challenge)
	switch strings.ToLower(scheme) {
	case "basic":
		if user == "" {
			return "", fmt.Errorf("registry %s needs credentials and the pull secret has none for it", ref.Host)
		}
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass)), nil
	case "bearer":
		return c.token(ctx, ref, params, user, pass)
	}
	return "", fmt.Errorf("registry %s sent an unsupported auth challenge %q", ref.Host, scheme)
}

func (c *Client) token(ctx context.Context, ref Ref, params map[string]string, user, pass string) (string, error) {
	realm := params["realm"]
	if realm == "" {
		return "", fmt.Errorf("registry %s sent a bearer challenge without a realm", ref.Host)
	}
	q := url.Values{}
	if s := params["service"]; s != "" {
		q.Set("service", s)
	}
	q.Set("scope", "repository:"+ref.Repository+":pull")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, realm+"?"+q.Encode(), nil)
	if err != nil {
		return "", fmt.Errorf("building token request: %w", err)
	}
	if user != "" {
		req.SetBasicAuth(user, pass)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("requesting registry token: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("registry token endpoint answered %s", resp.Status)
	}
	var body struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return "", fmt.Errorf("decoding registry token: %w", err)
	}
	tok := body.Token
	if tok == "" {
		tok = body.AccessToken
	}
	if tok == "" {
		return "", errors.New("registry token response had no token")
	}
	return "Bearer " + tok, nil
}

// parseChallenge splits `Bearer realm="…",service="…"` into its scheme and
// parameters.
func parseChallenge(h string) (string, map[string]string) {
	scheme, rest, _ := strings.Cut(strings.TrimSpace(h), " ")
	params := map[string]string{}
	for _, part := range strings.Split(rest, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok {
			params[strings.ToLower(k)] = strings.Trim(v, `"`)
		}
	}
	return scheme, params
}
