package trace

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestCommand(t *testing.T) {
	cases := map[string]struct{ method, path, want string }{
		"list":            {http.MethodGet, "/api/v1/namespaces/example/pods?labelSelector=app%3Dweb", "get pods -n example -l app=web"},
		"field selector":  {http.MethodGet, "/api/v1/nodes?fieldSelector=metadata.name%3Dnode1", "get nodes --field-selector metadata.name=node1"},
		"watch":           {http.MethodGet, "/api/v1/namespaces/example/pods?watch=true", "get pods -n example -w"},
		"watch as 1":      {http.MethodGet, "/api/v1/namespaces/example/pods?watch=1", "get pods -n example -w"},
		"not a watch":     {http.MethodGet, "/api/v1/namespaces/example/pods?watch=false", "get pods -n example"},
		"cluster scoped":  {http.MethodGet, "/api/v1/nodes/node1", "get nodes node1"},
		"named":           {http.MethodGet, "/api/v1/namespaces/example/configmaps/settings", "get configmaps settings -n example"},
		"group":           {http.MethodGet, "/apis/ocloud.openshift.io/v1alpha1/inventories", "get inventories.ocloud.openshift.io"},
		"group named":     {http.MethodGet, "/apis/clcm.openshift.io/v1alpha1/provisioningrequests/abc", "get provisioningrequests.clcm.openshift.io abc"},
		"create":          {http.MethodPost, "/apis/clcm.openshift.io/v1alpha1/provisioningrequests", "create provisioningrequests.clcm.openshift.io"},
		"replace":         {http.MethodPut, "/api/v1/namespaces/example/configmaps/settings", "replace configmaps settings -n example"},
		"patch status":    {http.MethodPatch, "/apis/clcm.openshift.io/v1alpha1/provisioningrequests/abc/status", "patch provisioningrequests.clcm.openshift.io abc status"},
		"delete named":    {http.MethodDelete, "/api/v1/namespaces/example/pods/p", "delete pods p -n example"},
		"delete coll":     {http.MethodDelete, "/api/v1/namespaces/example/pods", "deletecollection pods -n example"},
		"logs":            {http.MethodGet, "/api/v1/namespaces/example/pods/p/log?tailLines=100", "logs p -n example"},
		"logs no ns":      {http.MethodGet, "/api/v1/pods/p/log", "logs p"},
		"head is a get":   {http.MethodHead, "/api/v1/namespaces/example/pods/p", "get pods p -n example"},
		"unknown method":  {http.MethodOptions, "/api/v1/namespaces/example/pods", "options pods -n example"},
		"core root":       {http.MethodGet, "/api/v1", "GET /api/v1"},
		"discovery":       {http.MethodGet, "/apis", "GET /apis"},
		"discovery group": {http.MethodGet, "/apis/clcm.openshift.io/v1alpha1", "GET /apis/clcm.openshift.io/v1alpha1"},
		"version":         {http.MethodGet, "/version", "GET /version"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			u, err := url.Parse(tc.path)
			if err != nil {
				t.Fatal(err)
			}
			got, ok := Command(tc.method, u)
			if !ok || got != tc.want {
				t.Errorf("Command(%s, %s) = %q, %v; want %q, true", tc.method, tc.path, got, ok, tc.want)
			}
		})
	}

	for _, path := range []string{
		"/api/v1/namespaces/example/pods/p/exec",
		"/api/v1/namespaces/example/pods/p/console",
		"/api/v1/namespaces/example/pods/p/attach",
		"/api/v1/namespaces/example/pods/p/portforward",
	} {
		u, _ := url.Parse(path)
		if line, ok := Command(http.MethodGet, u); ok {
			t.Errorf("Command(%s) = %q, want it skipped", path, line)
		}
	}
}

// roundTripFunc adapts a function to http.RoundTripper.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func okResponse() *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}
}

func TestRoundTripper(t *testing.T) {
	t.Cleanup(Disable)
	var b bytes.Buffer
	req, _ := http.NewRequest(http.MethodGet, "https://hub.example.test/api/v1/namespaces/example/pods", nil)
	called := false
	rt := RoundTripper(roundTripFunc(func(*http.Request) (*http.Response, error) {
		called = true
		return okResponse(), nil
	}))

	// Disabled: the request is passed through and nothing is printed.
	if _, err := rt.RoundTrip(req); err != nil || !called {
		t.Fatalf("disabled: called=%v, err=%v", called, err)
	}
	if b.Len() != 0 {
		t.Errorf("disabled traced %q", b.String())
	}

	Enable(&b)
	called = false
	if _, err := rt.RoundTrip(req); err != nil || !called {
		t.Fatalf("enabled: called=%v, err=%v", called, err)
	}
	Flush()
	if got := b.String(); got != "→ get pods -n example\n" {
		t.Errorf("got %q", got)
	}

	// A request with a stream of its own is passed through, not traced.
	b.Reset()
	exec, _ := http.NewRequest(http.MethodGet, "https://hub.example.test/api/v1/namespaces/example/pods/p/exec", nil)
	if _, err := rt.RoundTrip(exec); err != nil {
		t.Fatal(err)
	}
	Flush()
	if b.Len() != 0 {
		t.Errorf("traced a silent subresource: %q", b.String())
	}
}

func TestHTTP(t *testing.T) {
	t.Cleanup(Disable)
	var b bytes.Buffer
	called := false
	rt := HTTP(roundTripFunc(func(*http.Request) (*http.Response, error) {
		called = true
		return okResponse(), nil
	}))

	req, _ := http.NewRequest(http.MethodGet, "https://admin:secret@192.0.2.10/redfish/v1/Systems?token=abc", nil)
	if _, err := rt.RoundTrip(req); err != nil || !called {
		t.Fatalf("disabled: called=%v, err=%v", called, err)
	}
	if b.Len() != 0 {
		t.Errorf("disabled traced %q", b.String())
	}

	Enable(&b)
	if _, err := rt.RoundTrip(req); err != nil {
		t.Fatal(err)
	}
	Flush()
	got := b.String()
	if want := "→ GET https://192.0.2.10/redfish/v1/Systems\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	for _, secret := range []string{"admin", "secret", "token", "abc"} {
		if strings.Contains(got, secret) {
			t.Errorf("%q leaked into %q", secret, got)
		}
	}

	// A request without a URL is passed through silently.
	b.Reset()
	if _, err := rt.RoundTrip(&http.Request{Method: http.MethodGet}); err != nil {
		t.Fatal(err)
	}
	Flush()
	if b.Len() != 0 {
		t.Errorf("traced a request with no URL: %q", b.String())
	}
}
