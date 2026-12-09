package cmd

import (
	"errors"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func TestIsMissingAPI(t *testing.T) {
	missing := apierrors.NewNotFound(schema.GroupResource{}, "")
	missing.ErrStatus.Details = nil
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{missing, true},
		{apierrors.NewNotFound(schema.GroupResource{Group: "clcm.openshift.io", Resource: "clustertemplates"}, "nope"), false},
		{apierrors.NewUnauthorized("no"), false},
		{errors.New("plain"), false},
	} {
		if got := isMissingAPI(tc.err); got != tc.want {
			t.Errorf("isMissingAPI(%v) = %v", tc.err, got)
		}
	}
}

// A cluster without O-Cloud Manager, such as a spoke, gets one clear error
// instead of "the server could not find the requested resource".
func TestNotAHub(t *testing.T) {
	spoke := kubetest.Clients(nil)
	useClients(t, spoke)
	_, err := run(t, "hub", "info")
	if err == nil || !strings.Contains(err.Error(), "is --kubeconfig (or --context) pointing at the hub?") {
		t.Errorf("hub info: %v", err)
	}

	// A command whose list fails with a missing-API NotFound.
	missing := apierrors.NewNotFound(schema.GroupResource{}, "")
	missing.ErrStatus.Details = nil
	opts := &options{}
	got := explainError(opts, missing)
	if !strings.Contains(got.Error(), "does not serve ocloud.openshift.io") || !errors.Is(got, missing) {
		t.Errorf("explained: %v", got)
	}

	// On a hub, the error is left alone.
	useClients(t, kubetest.ServeOCloudGroups(kubetest.Clients(nil)))
	if got := explainError(opts, missing); got.Error() != missing.Error() {
		t.Errorf("hub: %v", got)
	}
}

func TestExplainErrorWithoutClients(t *testing.T) {
	missing := apierrors.NewNotFound(schema.GroupResource{Group: "clcm.openshift.io", Resource: "clustertemplates"}, "")
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no kubeconfig found") }
	t.Cleanup(func() { newClients = prev })
	if err := explainError(&options{}, missing); err.Error() != missing.Error() {
		t.Errorf("without clients the error should be left alone: %v", err)
	}
	other := errors.New("boom")
	if err := explainError(&options{}, other); err.Error() != "boom" {
		t.Errorf("unrelated error changed: %v", err)
	}
}

func TestUnauthorizedHint(t *testing.T) {
	err := explainError(&options{kubeconfig: "/k/hub", kubeContext: "admin"}, apierrors.NewUnauthorized("Unauthorized"))
	if !strings.Contains(err.Error(), "rejected the credentials in /k/hub (context admin)") || !apierrors.IsUnauthorized(err) {
		t.Errorf("unauthorized: %v", err)
	}
}

func TestKubeconfigName(t *testing.T) {
	t.Setenv("KUBECONFIG", "")
	if got := kubeconfigName(&options{}); got != "the kubeconfig" {
		t.Errorf("default = %q", got)
	}
	t.Setenv("KUBECONFIG", "/env/kc")
	if got := kubeconfigName(&options{}); got != "/env/kc" {
		t.Errorf("from KUBECONFIG = %q", got)
	}
	if got := kubeconfigName(&options{kubeconfig: "/flag/kc"}); got != "/flag/kc" {
		t.Errorf("--kubeconfig wins = %q", got)
	}
}
