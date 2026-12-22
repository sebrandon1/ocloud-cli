package cmd

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/o2"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func skipMustGatherO2(t *testing.T) {
	t.Helper()
	prev := o2ClientForMustGather
	o2ClientForMustGather = func(*cobra.Command, *kube.Clients) (*o2.Client, error) {
		return nil, errors.New("no O2 credentials")
	}
	t.Cleanup(func() { o2ClientForMustGather = prev })
}

func TestMustGatherCommand(t *testing.T) {
	skipMustGatherO2(t)
	useClients(t, day2Hub())
	dest := t.TempDir()
	out := mustRun(t, "must-gather", "--dest", dest, "--no-logs")
	if !strings.Contains(out, "must-gather written") || !strings.Contains(out, "archive:") {
		t.Fatalf("output = %s", out)
	}
	entries, err := os.ReadDir(dest)
	if err != nil {
		t.Fatal(err)
	}
	var bundle string
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "ocloud-must-gather-") {
			bundle = filepath.Join(dest, entry.Name())
		}
	}
	if bundle == "" {
		t.Fatalf("no bundle in %s", dest)
	}
	for _, name := range []string{"summary.md", "manifest.json", "doctor.json", "acm-health.json", "diagnose.json"} {
		if _, err := os.Stat(filepath.Join(bundle, name)); err != nil {
			t.Errorf("missing %s: %v", name, err)
		}
	}
	if _, err := os.Stat(bundle + ".tar.gz"); err != nil {
		t.Errorf("archive: %v", err)
	}
}

func TestMustGatherJSONAndScope(t *testing.T) {
	skipMustGatherO2(t)
	useClients(t, day2Hub())
	dest := t.TempDir()
	out := mustRun(t, "must-gather", "--dest", dest, "--cluster", testUUID, "--no-logs", "-o", "json")
	var manifest ocloud.MustGatherManifest
	if err := json.Unmarshal([]byte(out), &manifest); err != nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
	if manifest.Schema != ocloud.MustGatherSchema || manifest.Cluster != testUUID {
		t.Errorf("manifest = %+v", manifest)
	}
	if len(manifest.Files) == 0 {
		t.Error("manifest has no files")
	}
}

func TestMustGatherDestError(t *testing.T) {
	skipMustGatherO2(t)
	useClients(t, day2Hub())
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "must-gather", "--dest", file, "--no-logs"); err == nil {
		t.Error("destination file accepted")
	}
}

func TestMustGatherProfileFallback(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	cmd := NewRootCommand("test")
	if got := mustGatherProfile(cmd, kubetest.Clients(nil)); got.Release != "4.22" {
		t.Errorf("profile = %q", got.Release)
	}
}

func TestMustGatherWithO2(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"globalLocations":[],"oCloudSites":[],"resourcePools":[],"resourceTypes":[],"nodeClusters":[],"alarms":[]}`)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client, err := o2.New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	prev := o2ClientForMustGather
	o2ClientForMustGather = func(*cobra.Command, *kube.Clients) (*o2.Client, error) { return client, nil }
	t.Cleanup(func() { o2ClientForMustGather = prev })
	useClients(t, day2Hub())
	out := mustRun(t, "must-gather", "--dest", t.TempDir(), "--no-logs", "-o", "json")
	var manifest ocloud.MustGatherManifest
	if err := json.Unmarshal([]byte(out), &manifest); err != nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
	found := false
	for _, collector := range manifest.Collectors {
		if collector.Name == "o2" && collector.Status == ocloud.CollectorOK {
			found = true
		}
	}
	if !found {
		t.Errorf("o2 collector = %+v", manifest.Collectors)
	}
}

func TestMustGatherProfileFound(t *testing.T) {
	csv := kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "oran-o2ims", "o-cloud-manager.v5.1.0", map[string]any{
		"spec": map[string]any{"version": "5.1.0"}, "status": map[string]any{"phase": "Succeeded"},
	})
	clients := kubetest.Clients(nil, csv)
	useClients(t, clients)
	cmd := NewRootCommand("test")
	if got := mustGatherProfile(cmd, clients); got.Release != "5.1" {
		t.Errorf("profile = %q", got.Release)
	}
}

func TestMustGatherIncompleteWarning(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client, err := o2.New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	prev := o2ClientForMustGather
	o2ClientForMustGather = func(*cobra.Command, *kube.Clients) (*o2.Client, error) { return client, nil }
	t.Cleanup(func() { o2ClientForMustGather = prev })
	useClients(t, day2Hub())
	_, errOut, err := runStreams(t, "must-gather", "--dest", t.TempDir(), "--no-logs")
	if err != nil {
		t.Fatalf("must-gather: %v", err)
	}
	if !strings.Contains(errOut, "warning:") {
		t.Errorf("stderr = %s", errOut)
	}
}
