package ocloud

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

var errUnavailable = apierrors.NewServiceUnavailable("restarting")

// failReads makes the first n gets of resource fail with err.
func failReads(t *testing.T, c *kube.Clients, resource string, n int, err error) {
	t.Helper()
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("get", resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		if n == 0 {
			return false, nil, nil
		}
		n--
		return true, nil, err
	})
}

func TestTransient(t *testing.T) {
	wrapped := func(err error) error { return &url.Error{Op: "Get", URL: "https://api.example.com", Err: err} }
	forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "x"}, "x", errors.New("no"))
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"unavailable": {errUnavailable, true},
		"throttled":   {apierrors.NewTooManyRequests("slow", 1), true},
		"internal":    {apierrors.NewInternalError(errors.New("boom")), true},
		"refused":     {wrapped(&net.OpError{Op: "dial", Err: errors.New("connection refused")}), true},
		"eof":         {wrapped(io.EOF), true},
		"forbidden":   {forbidden, false},
		"not found":   {apierrors.NewNotFound(schema.GroupResource{Resource: "x"}, "x"), false},
		"certificate": {wrapped(x509.UnknownAuthorityError{}), false},
	} {
		if got := transient(tc.err); got != tc.want {
			t.Errorf("%s = %v", name, got)
		}
	}
}

func TestFailuresTolerate(t *testing.T) {
	var lines []string
	report := func(s string) { lines = append(lines, s) }
	var f failures
	for range 2 {
		if !f.tolerate(context.Background(), errUnavailable, report) {
			t.Fatal("gave up at once")
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "retrying") {
		t.Errorf("lines = %q", lines)
	}
	f.since = time.Now().Add(-retryFor)
	if f.tolerate(context.Background(), errUnavailable, report) {
		t.Error("kept waiting past retryFor")
	}
	f.ok()
	if !f.tolerate(context.Background(), errUnavailable, nil) {
		t.Error("a success should reset the outage")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if f.tolerate(ctx, errUnavailable, report) {
		t.Error("kept waiting after cancel")
	}
}

// Each long wait survives one failed read, and ends on one a retry cannot fix.
func TestWaitsRetry(t *testing.T) {
	ctx := context.Background()
	quiet := func(string) {}
	forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "x"}, "x", errors.New("no"))
	waits := map[string]struct {
		resource string
		run      func(c *kube.Clients) error
	}{
		"watch": {"provisioningrequests", func(c *kube.Clients) error {
			_, err := WatchProvision(ctx, c.Dyn, prUUID, version.Profiles["4.22"],
				WatchOptions{Interval: time.Millisecond, Timeout: time.Second, Warn: quiet}, func(*ProvisionStatus) {})
			return err
		}},
		"day-2": {"provisioningrequests", func(c *kube.Clients) error {
			return WaitRequest(ctx, ProvisionGetter(c.Dyn, prUUID), "request", nil, time.Millisecond, time.Second, quiet)
		}},
		"gone": {"provisioningrequests", func(c *kube.Clients) error {
			short, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			return waitGone(short, c.Dyn, "absent", time.Millisecond, quiet)
		}},
		"available": {"baremetalhosts", func(c *kube.Clients) error {
			short, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			return waitAvailable(short, c.Dyn, "pool/host", time.Millisecond, quiet)
		}},
	}
	for name, w := range waits {
		hub := func() *kube.Clients {
			return kubetest.Clients(nil, provisioningRequest(prUUID, PhaseFulfilled),
				kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "pool", "host", map[string]any{
					"status": map[string]any{"provisioning": map[string]any{"state": bmhAvailable}},
				}))
		}
		c := hub()
		failReads(t, c, w.resource, 1, errUnavailable)
		if err := w.run(c); err != nil {
			t.Errorf("%s: one failed read: %v", name, err)
		}
		c = hub()
		failReads(t, c, w.resource, 1, forbidden)
		if err := w.run(c); !apierrors.IsForbidden(err) {
			t.Errorf("%s: forbidden: %v", name, err)
		}
	}
}

// A watch whose reads never succeed still ends at its timeout.
func TestWatchNeverRead(t *testing.T) {
	c := kubetest.Clients(nil)
	failReads(t, c, "provisioningrequests", -1, errUnavailable)
	s, err := WatchProvision(context.Background(), c.Dyn, prUUID, version.Profiles["4.22"],
		WatchOptions{Interval: time.Millisecond, Timeout: 20 * time.Millisecond}, func(*ProvisionStatus) {})
	if s != nil || err == nil {
		t.Errorf("= %+v, %v", s, err)
	}
}
