package ocloud

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/o2"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

func TestWriteEvidenceMinimal(t *testing.T) {
	dir := t.TempDir()
	manifest, err := WriteEvidence(context.Background(), EvidenceOptions{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Cluster != "" || len(manifest.Files) != 0 {
		t.Errorf("manifest = %+v", manifest)
	}
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err != nil {
		t.Errorf("manifest file: %v", err)
	}
}

func TestWriteEvidenceJSONError(t *testing.T) {
	if err := writeEvidenceJSON(t.TempDir(), "bad.json", func() {}, map[string]string{}); err == nil {
		t.Error("unmarshalable value accepted")
	}
}

func TestHashEvidenceTreeErrors(t *testing.T) {
	if err := hashEvidenceTree(t.TempDir(), "missing", map[string]string{}); err == nil {
		t.Error("missing tree accepted")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "tree"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(root, "tree", "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := hashEvidenceTree(root, "tree", map[string]string{}); err == nil {
		t.Error("non-regular file hashed")
	}
}

func TestWriteJUnitDirectoryErrors(t *testing.T) {
	report := &ScenarioReport{Cluster: "example", Steps: []ScenarioStep{{Name: "create", Result: StepPass}}}
	parent := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(parent, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteJUnit(filepath.Join(parent, "report.xml"), report); err == nil {
		t.Error("parent file accepted")
	}
}

func readOnlyEvidenceDir(t *testing.T) string {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	return dir
}

func TestWriteEvidenceWriteFailures(t *testing.T) {
	ctx := context.Background()
	report := &ScenarioReport{Cluster: "example", Steps: []ScenarioStep{{Name: "create", Result: StepPass}}}
	values := &ProvisionValues{Name: "example", TemplateParameters: map[string]any{"nodeClusterName": "example"}}

	if _, err := WriteEvidence(ctx, EvidenceOptions{Dir: readOnlyEvidenceDir(t), Report: report}); err == nil {
		t.Error("scenario write failure accepted")
	}
	if _, err := WriteEvidence(ctx, EvidenceOptions{Dir: readOnlyEvidenceDir(t), Values: values}); err == nil {
		t.Error("values write failure accepted")
	}
	if _, err := WriteEvidence(ctx, EvidenceOptions{Dir: readOnlyEvidenceDir(t)}); err == nil {
		t.Error("manifest write failure accepted")
	}
}

func TestWriteEvidenceDirectoryErrors(t *testing.T) {
	ctx := context.Background()
	if os.Geteuid() != 0 {
		executeOnly := t.TempDir()
		if err := os.Chmod(executeOnly, 0o100); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(executeOnly, 0o700) })
		if _, err := WriteEvidence(ctx, EvidenceOptions{Dir: executeOnly}); err == nil {
			t.Error("unreadable evidence dir accepted")
		}
		if _, err := WriteEvidence(ctx, EvidenceOptions{Dir: filepath.Join(readOnlyEvidenceDir(t), "child")}); err == nil {
			t.Error("uncreatable evidence dir accepted")
		}
	}
	parent := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(parent, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteEvidence(ctx, EvidenceOptions{Dir: filepath.Join(parent, "child")}); err == nil {
		t.Error("non-directory parent accepted")
	}
}

func TestWriteEvidenceBundleError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permissions")
	}
	_, err := WriteEvidence(context.Background(), EvidenceOptions{
		Dir: readOnlyEvidenceDir(t), IncludeBundle: true, Clients: mustGatherHub(t),
	})
	if err == nil {
		t.Error("bundle write failure accepted")
	}
}

func TestWriteEvidenceIncompleteBundle(t *testing.T) {
	clients := mustGatherHub(t)
	dyn, ok := clients.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	dyn.PrependReactor("list", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("denied")
	})
	manifest, err := WriteEvidence(context.Background(), EvidenceOptions{
		Dir: t.TempDir(), Clients: clients, IncludeBundle: true, Profile: version.Profiles["4.22"],
	})
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Complete {
		t.Error("evidence marked complete despite a failed collector")
	}
}

func TestWriteEvidenceWithO2(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys := map[string]string{
			"locations": "globalLocations", "oCloudSites": "oCloudSites",
			"resourcePools": "resourcePools", "resourceTypes": "resourceTypes",
			"nodeClusters": "nodeClusters", "alarms": "alarms",
		}
		key := "items"
		for suffix, candidate := range keys {
			if strings.HasSuffix(r.URL.Path, "/"+suffix) {
				key = candidate
			}
		}
		_, _ = io.WriteString(w, `{"`+key+`":[]}`)
	}))
	defer server.Close()
	client, err := o2.New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := WriteEvidence(context.Background(), EvidenceOptions{
		Dir: t.TempDir(), Clients: mustGatherHub(t), O2: client, O2Version: "v1", IncludeBundle: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for name := range manifest.Files {
		if strings.Contains(name, "/o2/locations.json") {
			found = true
		}
	}
	if !found {
		t.Errorf("O2 responses missing from evidence: %v", manifest.Files)
	}
}
