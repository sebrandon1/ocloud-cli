package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sebrandon1/ocloud-cli/internal/o2"
)

func artifactsServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/O2ims_infrastructureArtifacts/v1/managedInfrastructureTemplates", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"managedInfrastructureTemplates":[{"artifactResourceId":"t1","name":"sno-ran-du","extensions":{"status":"validated"}}]}`))
	})
	mux.HandleFunc("/O2ims_infrastructureArtifacts/v1/managedInfrastructureTemplates/t1/defaults", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"clusterImageSetNameRef":"img4.22.1"}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestO2Artifacts(t *testing.T) {
	srv := artifactsServer(t)
	cache := filepath.Join(t.TempDir(), "token.yaml")
	mustRun(t, "o2", "login", "--endpoint", srv.URL, "--token", "t", "--token-cache", cache)

	if out := mustRun(t, "o2", "artifacts", "--token-cache", cache); !strings.Contains(out, "sno-ran-du") {
		t.Errorf("artifacts:\n%s", out)
	}
	if out := mustRun(t, "o2", "artifacts", "defaults", "t1", "--token-cache", cache); !strings.Contains(out, "clusterImageSetNameRef") {
		t.Errorf("defaults:\n%s", out)
	}
	var templates []o2.ManagedInfrastructureTemplate
	if err := json.Unmarshal([]byte(mustRun(t, "o2", "artifacts", "--token-cache", cache, "-o", "json")), &templates); err != nil || len(templates) != 1 {
		t.Errorf("json = %v, %v", templates, err)
	}

	if _, err := run(t, "o2", "artifacts", "defaults", "absent", "--token-cache", cache); err == nil {
		t.Error("absent defaults: expected an error")
	}
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("token: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"artifacts"}, {"artifacts", "defaults", "t1"}} {
		if _, err := run(t, append([]string{"o2"}, append(args, "--token-cache", blocker)...)...); err == nil {
			t.Errorf("%v: expected an error", args)
		}
	}
}
