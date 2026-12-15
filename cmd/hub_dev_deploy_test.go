package cmd

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func TestPrintDevDeployResults(t *testing.T) {
	results := []ocloud.DevDeployResult{{Step: "csv", Detail: "ClusterServiceVersion oran-o2ims/oran-o2ims.v5.0.0"}}
	var buf bytes.Buffer
	cmd := &cobra.Command{}
	cmd.Flags().StringP("output", "o", "", "")
	cmd.SetOut(&buf)

	if err := printDevDeployResults(cmd, results); err != nil || !strings.Contains(buf.String(), "csv") {
		t.Errorf("table = %q, %v", buf.String(), err)
	}
	buf.Reset()
	if err := printDevDeployResults(cmd, nil); err != nil || !strings.Contains(buf.String(), "(none)") {
		t.Errorf("empty = %q, %v", buf.String(), err)
	}
	for _, format := range []string{"json", "yaml"} {
		if err := cmd.Flags().Set("output", format); err != nil {
			t.Fatal(err)
		}
		buf.Reset()
		if err := printDevDeployResults(cmd, results); err != nil || !strings.Contains(buf.String(), "csv") {
			t.Errorf("%s = %q, %v", format, buf.String(), err)
		}
	}
}

// devCSV is an installed release CSV for --status.
func devCSV(t *testing.T) *unstructured.Unstructured {
	t.Helper()
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "operators.coreos.com/v1alpha1",
		"kind":       "ClusterServiceVersion",
		"metadata":   map[string]any{"name": "oran-o2ims.v5.0.0", "namespace": "oran-o2ims"},
		"spec":       map[string]any{"version": "5.0.0"},
	}}
}

func TestHubDevDeployNeedsAnInstalledCSV(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	dir := t.TempDir()
	bundle := `apiVersion: operators.coreos.com/v1alpha1
kind: ClusterServiceVersion
metadata:
  name: oran-o2ims.v5.1.0
  namespace: oran-o2ims
spec:
  install:
    spec:
      deployments: []
`
	if err := os.WriteFile(filepath.Join(dir, "bundle.yaml"), []byte(bundle), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := run(t, "hub", "dev-deploy", "--image", "quay.io/me/oran-o2ims:dev",
		"--bundle", dir, "--dry-run")
	if err == nil || !strings.Contains(err.Error(), "no installed ClusterServiceVersion") {
		t.Errorf("error = %v", err)
	}
}

func TestHubDevDeployStatus(t *testing.T) {
	useClients(t, kubetest.Clients(nil, devCSV(t)))
	out := mustRun(t, "hub", "dev-deploy", "--status")
	for _, want := range []string{"release", "oran-o2ims.v5.0.0", "backup"} {
		if !strings.Contains(out, want) {
			t.Errorf("--status output missing %q:\n%s", want, out)
		}
	}

	// --status does not need an image or a bundle.
	if _, err := run(t, "hub", "dev-deploy", "--status"); err != nil {
		t.Errorf("--status without --image/--bundle: %v", err)
	}

	// -o prints the record.
	jsonOut := mustRun(t, "hub", "dev-deploy", "--status", "-o", "json")
	if !strings.Contains(jsonOut, `"csv"`) {
		t.Errorf("json --status = %q", jsonOut)
	}
}

func TestHubDevDeployStatusNoCSV(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	if _, err := run(t, "hub", "dev-deploy", "--status"); err == nil ||
		!strings.Contains(err.Error(), "no installed ClusterServiceVersion") {
		t.Errorf("--status without a CSV = %v", err)
	}
}

func TestHubDevDeployFlagGuards(t *testing.T) {
	useClients(t, kubetest.Clients(nil, devCSV(t)))
	if _, err := run(t, "hub", "dev-deploy", "--repo", t.TempDir(), "--bundle", t.TempDir(),
		"--image", "quay.io/me/oran-o2ims:dev"); err == nil ||
		!strings.Contains(err.Error(), "do not also pass --bundle") {
		t.Errorf("--repo with --bundle = %v", err)
	}
	if _, err := run(t, "hub", "dev-deploy", "--build", "--image", "quay.io/me/oran-o2ims:dev",
		"--bundle", t.TempDir()); err == nil || !strings.Contains(err.Error(), "--build needs --repo") {
		t.Errorf("--build without --repo = %v", err)
	}
}

func TestRunDevDeploySmokeNeedsAToken(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	prev := o2CachePath
	o2CachePath = filepath.Join(t.TempDir(), "missing.json")
	t.Cleanup(func() { o2CachePath = prev })
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetOut(io.Discard)
	if err := runDevDeploySmoke(cmd, &options{}); err == nil ||
		!strings.Contains(err.Error(), "--smoke needs an O2 token") {
		t.Errorf("error = %v", err)
	}
}

func TestRunDevDeploySmoke(t *testing.T) {
	srv := smokeServer(t, nil)
	prevEndpoint, prevToken := o2Endpoint, o2Token
	o2Endpoint, o2Token = srv.URL, "t"
	t.Cleanup(func() { o2Endpoint, o2Token = prevEndpoint, prevToken })

	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetOut(&out)
	if err := runDevDeploySmoke(cmd, &options{}); err != nil {
		t.Fatalf("runDevDeploySmoke: %v", err)
	}
	if !strings.Contains(out.String(), "checks passed") {
		t.Errorf("output = %q", out.String())
	}
}

func TestRunDevDeploySmokeFails(t *testing.T) {
	srv := smokeServer(t, map[string]http.HandlerFunc{
		"/O2ims_infrastructureInventory/api_versions": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		},
	})
	prevEndpoint, prevToken := o2Endpoint, o2Token
	o2Endpoint, o2Token = srv.URL, "t"
	t.Cleanup(func() { o2Endpoint, o2Token = prevEndpoint, prevToken })

	var out bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetOut(&out)
	err := runDevDeploySmoke(cmd, &options{})
	if err == nil || !strings.Contains(err.Error(), "smoke checks failed") {
		t.Errorf("error = %v", err)
	}
}

func TestHubDevDeploySmokeNeedsAWait(t *testing.T) {
	useClients(t, kubetest.Clients(nil, devCSV(t)))
	if _, err := run(t, "hub", "dev-deploy", "--smoke", "--no-wait",
		"--image", "quay.io/me/oran-o2ims:dev", "--bundle", t.TempDir()); err == nil ||
		!strings.Contains(err.Error(), "--smoke needs a wait") {
		t.Errorf("--smoke with --no-wait = %v", err)
	}
}
