package registry

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sebrandon1/ocloud-cli/internal/trace"
)

func TestParseRef(t *testing.T) {
	cases := map[string]Ref{
		"quay.example.com/ocp/release:4.22.1-x86_64":   {"quay.example.com", "ocp/release", "4.22.1-x86_64"},
		"quay.example.com/ocp/release@sha256:abc":      {"quay.example.com", "ocp/release", "sha256:abc"},
		"registry.example.com:5000/ocp/release:latest": {"registry.example.com:5000", "ocp/release", "latest"},
		"localhost/ocp/release":                        {"localhost", "ocp/release", "latest"},
		"quay.example.com/ocp/release:4.22.1@sha256:d": {"quay.example.com", "ocp/release", "sha256:d"},
	}
	for in, want := range cases {
		got, err := ParseRef(in)
		if err != nil || got != want {
			t.Errorf("ParseRef(%q) = %+v, %v", in, got, err)
		}
	}
	for _, bad := range []string{"release:4.22", "ocp/release:4.22", "quay.example.com/:tag", "quay.example.com/repo@"} {
		if _, err := ParseRef(bad); err == nil {
			t.Errorf("ParseRef(%q): expected an error", bad)
		}
	}
}

func TestParseDockerConfig(t *testing.T) {
	auth := base64.StdEncoding.EncodeToString([]byte("user:pa:ss"))
	creds, err := ParseDockerConfig([]byte(`{"auths":{
		"https://quay.example.com":{"auth":"` + auth + `"},
		"registry.example.com":{"username":"u2","password":"p2"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if creds["quay.example.com"] != [2]string{"user", "pa:ss"} || creds["registry.example.com"] != [2]string{"u2", "p2"} {
		t.Errorf("creds = %v", creds)
	}
	if _, err := ParseDockerConfig([]byte(`{`)); err == nil {
		t.Error("invalid json: expected an error")
	}
	if _, err := ParseDockerConfig([]byte(`{"auths":{"h":{"auth":"%%%"}}}`)); err == nil {
		t.Error("bad base64: expected an error")
	}
}

// fakeRegistry serves one manifest behind the given auth scheme.
func fakeRegistry(t *testing.T, scheme string) (*httptest.Server, *Client) {
	t.Helper()
	mux := http.NewServeMux()
	var srv *httptest.Server
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "user" || p != "pass" || r.URL.Query().Get("scope") != "repository:ocp/release:pull" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"token":"tok"}`))
	})
	mux.HandleFunc("/v2/", func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		ok := (scheme == "Bearer" && auth == "Bearer tok") ||
			(scheme == "Basic" && auth == "Basic "+base64.StdEncoding.EncodeToString([]byte("user:pass"))) ||
			scheme == ""
		if !ok {
			if scheme == "Bearer" {
				w.Header().Set("WWW-Authenticate", `Bearer realm="`+srv.URL+`/token",service="example"`)
			} else {
				w.Header().Set("WWW-Authenticate", `Basic realm="example"`)
			}
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/manifests/4.22.1"):
			w.Header().Set("Docker-Content-Digest", "sha256:found")
		case strings.HasSuffix(r.URL.Path, "/manifests/sha256:pinned"):
		case strings.HasSuffix(r.URL.Path, "/manifests/broken"):
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	c := New(Credentials{host: {"user", "pass"}})
	c.Scheme = "http"
	return srv, c
}

func image(srv *httptest.Server, ref string) string {
	return strings.TrimPrefix(srv.URL, "http://") + "/ocp/release" + ref
}

func TestHead(t *testing.T) {
	for _, scheme := range []string{"", "Basic", "Bearer"} {
		t.Run("auth="+scheme, func(t *testing.T) {
			srv, c := fakeRegistry(t, scheme)
			ctx := context.Background()
			if d, err := c.Head(ctx, image(srv, ":4.22.1")); err != nil || d != "sha256:found" {
				t.Errorf("tag: %q, %v", d, err)
			}
			if d, err := c.Head(ctx, image(srv, "@sha256:pinned")); err != nil || d != "sha256:pinned" {
				t.Errorf("digest: %q, %v", d, err)
			}
			if _, err := c.Head(ctx, image(srv, ":pruned")); !errors.Is(err, ErrNotFound) {
				t.Errorf("pruned: %v", err)
			}
			if _, err := c.Head(ctx, image(srv, ":broken")); err == nil || !strings.Contains(err.Error(), "500") {
				t.Errorf("broken: %v", err)
			}
		})
	}
}

func TestHeadAuthFailures(t *testing.T) {
	ctx := context.Background()

	srv, c := fakeRegistry(t, "Basic")
	c.Creds = nil
	if _, err := c.Head(ctx, image(srv, ":4.22.1")); err == nil || !strings.Contains(err.Error(), "needs credentials") {
		t.Errorf("basic without creds: %v", err)
	}

	srv, c = fakeRegistry(t, "Bearer")
	host := strings.TrimPrefix(srv.URL, "http://")
	c.Creds = Credentials{host: {"user", "wrong"}}
	if _, err := c.Head(ctx, image(srv, ":4.22.1")); err == nil || !strings.Contains(err.Error(), "token endpoint answered") {
		t.Errorf("bad token creds: %v", err)
	}

	if _, err := c.Head(ctx, "no-host/release:1"); err == nil {
		t.Error("bad ref: expected an error")
	}
	c.Scheme = "http"
	if _, err := c.Head(ctx, "127.0.0.1:1/ocp/release:1"); err == nil || !strings.Contains(err.Error(), "contacting registry") {
		t.Errorf("unreachable: %v", err)
	}
}

func TestAuthorizeChallenges(t *testing.T) {
	ctx := context.Background()
	c := New(nil)
	ref := Ref{Host: "r.example.com", Repository: "ocp/release", Reference: "1"}
	if _, err := c.authorize(ctx, ref, `Digest realm="x"`); err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Errorf("digest: %v", err)
	}
	if _, err := c.authorize(ctx, ref, `Bearer service="x"`); err == nil || !strings.Contains(err.Error(), "without a realm") {
		t.Errorf("no realm: %v", err)
	}
	if _, err := c.authorize(ctx, ref, `Bearer realm="://bad"`); err == nil {
		t.Error("bad realm url: expected an error")
	}
	if _, err := c.authorize(ctx, ref, `Bearer realm="http://127.0.0.1:1/token"`); err == nil {
		t.Error("unreachable realm: expected an error")
	}
}

func TestTokenResponses(t *testing.T) {
	ctx := context.Background()
	for body, wantErr := range map[string]string{
		`{"access_token":"a"}`: "",
		`{}`:                   "no token",
		`{`:                    "decoding",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
		c := New(nil)
		got, err := c.token(ctx, Ref{Repository: "r"}, map[string]string{"realm": srv.URL}, "", "")
		switch {
		case wantErr == "" && (err != nil || got != "Bearer a"):
			t.Errorf("%s: %q, %v", body, got, err)
		case wantErr != "" && (err == nil || !strings.Contains(err.Error(), wantErr)):
			t.Errorf("%s: err = %v", body, err)
		}
		srv.Close()
	}
}

func TestHeadBadURL(t *testing.T) {
	c := New(nil)
	c.Scheme = "bad scheme"
	if _, err := c.Head(context.Background(), "r.example.com/ocp/release:1"); err == nil {
		t.Error("expected an error")
	}
}

func TestHeadRetryFails(t *testing.T) {
	// The first HEAD gets a challenge; the server dies before the retry.
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="x"`)
		w.WriteHeader(http.StatusUnauthorized)
		go srv.CloseClientConnections()
		_ = srv.Listener.Close()
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	c := New(Credentials{host: {"u", "p"}})
	c.Scheme = "http"
	if _, err := c.Head(context.Background(), host+"/ocp/release:1"); err == nil {
		t.Error("expected an error")
	}
}

func TestTrace(t *testing.T) {
	t.Cleanup(trace.Disable)
	srv, c := fakeRegistry(t, "Bearer")
	var b bytes.Buffer
	trace.Enable(&b)
	if _, err := c.Head(context.Background(), image(srv, ":4.22.1")); err != nil {
		t.Fatal(err)
	}
	trace.Flush()
	got := b.String()
	for _, want := range []string{
		"→ HEAD " + srv.URL + "/v2/ocp/release/manifests/4.22.1",
		"→ GET " + srv.URL + "/token",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	for _, secret := range []string{"scope=", "user:pass", "Bearer tok"} {
		if strings.Contains(got, secret) {
			t.Errorf("%q leaked into %q", secret, got)
		}
	}
}
