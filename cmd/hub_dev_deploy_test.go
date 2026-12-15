package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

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
