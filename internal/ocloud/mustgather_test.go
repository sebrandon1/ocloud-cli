package ocloud

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/o2"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kfake "k8s.io/client-go/kubernetes/fake"
)

func mustGatherHub(t *testing.T) *kube.Clients {
	t.Helper()
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	ct := provisionTemplate("True")
	ci := kubetest.Obj("v1", "ConfigMap", ctNS, "example-ci-defaults-v1", map[string]any{
		"data": map[string]any{
			"clusterinstance-defaults": goodDefaults,
			"password":                 "configmap-secret-value",
		},
	})
	policy := kubetest.Obj("v1", "ConfigMap", ctNS, "example-pt-defaults-v1", map[string]any{
		"data": map[string]any{"policytemplate-defaults": "x: y\n"},
	})
	secret := kubetest.Obj("v1", "Secret", ctNS, "credentials", map[string]any{
		"data": map[string]any{"password": "c3VwZXItc2VjcmV0"},
	})
	return kubetest.Clients(nil, pr, ct, ci, policy, secret)
}

func TestRedactText(t *testing.T) {
	cases := map[string]string{
		"https://user:pass@example.com/path": "https://<redacted>@example.com/path",
		"Authorization: Bearer abc.def.ghi":  "Authorization: Bearer <redacted>",
		"password=hunter2":                   "password=<redacted>",
		"api_key: \"abc123\"":                "api_key: <redacted>",
		"token: 'abc'":                       "token: <redacted>",
		"nothing sensitive here":             "nothing sensitive here",
	}
	for input, want := range cases {
		if got := RedactText(input); got != want {
			t.Errorf("RedactText(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestCollectMustGather(t *testing.T) {
	ctx := context.Background()
	clients := mustGatherHub(t)
	dest := t.TempDir()
	result, err := CollectMustGather(ctx, clients, MustGatherOptions{
		Dest:       dest,
		NoLogs:     true,
		CLIVersion: "test",
		Profile:    version.Profiles["4.22"],
		Now:        time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Manifest.Schema != MustGatherSchema || !result.Manifest.Complete {
		t.Fatalf("manifest = %+v", result.Manifest)
	}
	for _, name := range []string{"summary.md", "manifest.json", "doctor.json", "acm-health.json", "diagnose.json"} {
		if _, err := os.Stat(filepath.Join(result.Dir, name)); err != nil {
			t.Errorf("missing %s: %v", name, err)
		}
	}
	if _, err := os.Stat(result.Archive); err != nil {
		t.Errorf("archive: %v", err)
	}
	manifestRaw, err := os.ReadFile(filepath.Join(result.Dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var onDisk MustGatherManifest
	if err := json.Unmarshal(manifestRaw, &onDisk); err != nil {
		t.Fatal(err)
	}
	if _, found := onDisk.Files["manifest.json"]; found {
		t.Error("manifest hashes itself")
	}
	if len(onDisk.Files) != len(result.Manifest.Files) {
		t.Errorf("manifest files on disk = %d, in memory = %d", len(onDisk.Files), len(result.Manifest.Files))
	}
	var foundSecret bool
	var foundConfigMap bool
	for rel := range result.Manifest.Files {
		if strings.Contains(rel, "secret") {
			foundSecret = true
		}
		if strings.Contains(rel, "configmaps") {
			foundConfigMap = true
		}
	}
	if foundSecret {
		t.Error("Secret object was collected")
	}
	if !foundConfigMap {
		t.Error("referenced ConfigMap was not collected")
	}
	// The ConfigMap's sensitive key is redacted, not omitted.
	var cmPath string
	for rel := range result.Manifest.Files {
		if strings.Contains(rel, "configmaps") && strings.Contains(rel, "example-ci-defaults") {
			cmPath = filepath.Join(result.Dir, filepath.FromSlash(rel))
		}
	}
	raw, err := os.ReadFile(cmPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "configmap-secret-value") || !strings.Contains(string(raw), "<redacted>") {
		t.Errorf("ConfigMap redaction = %s", raw)
	}
	info, err := os.Stat(cmPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o", info.Mode().Perm())
	}
	// Archive entries are relative and contain no traversal.
	file, err := os.Open(result.Archive)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	gz, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	for {
		header, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(header.Name, "..") || strings.HasPrefix(header.Name, "/") {
			t.Errorf("unsafe archive entry %q", header.Name)
		}
	}
}

func TestMustGatherClusterScope(t *testing.T) {
	ctx := context.Background()
	clients := mustGatherHub(t)
	result, err := CollectMustGather(ctx, clients, MustGatherOptions{
		Dest: t.TempDir(), Cluster: "other", NoLogs: true, Profile: version.Profiles["4.22"],
	})
	if err != nil {
		t.Fatal(err)
	}
	for rel := range result.Manifest.Files {
		if strings.Contains(rel, prUUID) {
			t.Errorf("out-of-scope object collected: %s", rel)
		}
	}
}

func TestMustGatherNoLogsAndFailure(t *testing.T) {
	ctx := context.Background()
	clients := mustGatherHub(t)
	result, err := CollectMustGather(ctx, clients, MustGatherOptions{
		Dest: t.TempDir(), NoLogs: true, Profile: version.Profiles["4.22"],
	})
	if err != nil {
		t.Fatal(err)
	}
	var logs CollectorStatus
	for _, c := range result.Manifest.Collectors {
		if c.Name == "logs" {
			logs = c
		}
	}
	if logs.Status != "skipped" {
		t.Errorf("logs status = %+v", logs)
	}

	// A collector failure marks the bundle incomplete but still writes it.
	breakList(t, clients, "provisioningrequests")
	result, err = CollectMustGather(ctx, clients, MustGatherOptions{
		Dest: t.TempDir(), NoLogs: true, Profile: version.Profiles["4.22"],
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Manifest.Complete {
		t.Error("bundle with a failed collector is complete")
	}
}

func TestMustGatherArchiveRejectsSymlink(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "file"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := writeMustGatherArchive(dir, filepath.Join(t.TempDir(), "bundle.tar.gz")); err == nil {
		t.Error("symlink archived")
	}
}

func TestBudgetWriterAndCollectorNames(t *testing.T) {
	var buf strings.Builder
	writer := &budgetWriter{remaining: 3, writer: &buf}
	if _, err := writer.Write([]byte("abcdef")); err != nil {
		t.Fatal(err)
	}
	if buf.String() != "abc" || !writer.truncated {
		t.Errorf("budget = %q truncated=%t", buf.String(), writer.truncated)
	}
	names := SortedCollectorNames([]CollectorStatus{{Name: "b"}, {Name: "a"}})
	if strings.Join(names, ",") != "a,b" {
		t.Errorf("names = %v", names)
	}
}

func TestMustGatherHelpers(t *testing.T) {
	if got := safeMustGatherSegment("!!!"); got != "unknown" {
		t.Errorf("segment = %q", got)
	}
	if got := safeMustGatherSegment("Example Cluster/1"); got != "example-cluster-1" {
		t.Errorf("segment = %q", got)
	}
	status := collector("x", "x", 0, errors.New("boom"))
	if status.Status != "failed" || status.Message != "boom" {
		t.Errorf("collector = %+v", status)
	}
	if err := writeMustGatherFile(t.TempDir(), "../escape", []byte("x"), map[string]string{}); err == nil {
		t.Error("unsafe path accepted")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeMustGatherFile(root, "dir", []byte("x"), map[string]string{}); err == nil {
		t.Error("non-regular target accepted")
	}
	if err := writeMustGatherArchive(filepath.Join(root, "missing"), filepath.Join(t.TempDir(), "x.tar.gz")); err == nil {
		t.Error("missing archive directory accepted")
	}
	if err := writeMustGatherArchive(root, t.TempDir()); err == nil {
		t.Error("directory archive path accepted")
	}
}

func TestIncludeMustGatherObject(t *testing.T) {
	obj := kubetest.Obj("v1", "ConfigMap", "ns", "name", map[string]any{
		"metadata": map[string]any{"labels": map[string]any{"cluster": "c1"}},
	})
	if !includeMustGatherObject("configmaps", obj, "") {
		t.Error("empty scope excluded object")
	}
	if !includeMustGatherObject("clustertemplates", obj, "other") {
		t.Error("hub-level template excluded")
	}
	if !includeMustGatherObject("configmaps", obj, "c1") {
		t.Error("label match excluded")
	}
	if includeMustGatherObject("configmaps", obj, "other") {
		t.Error("unrelated object included")
	}
	byName := kubetest.Obj("v1", "ConfigMap", "ns", "c1", nil)
	if !includeMustGatherObject("configmaps", byName, "c1") {
		t.Error("name match excluded")
	}
	byNamespace := kubetest.Obj("v1", "ConfigMap", "c1", "name", nil)
	if !includeMustGatherObject("configmaps", byNamespace, "c1") {
		t.Error("namespace match excluded")
	}
	bySpec := kubetest.Obj("v1", "ConfigMap", "ns", "name", map[string]any{"spec": map[string]any{"name": "c1"}})
	if !includeMustGatherObject("configmaps", bySpec, "c1") {
		t.Error("spec name match excluded")
	}
	byAnnotation := kubetest.Obj("v1", "ConfigMap", "ns", "name", map[string]any{
		"metadata": map[string]any{"annotations": map[string]any{"cluster": "c1"}},
	})
	if !includeMustGatherObject("configmaps", byAnnotation, "c1") {
		t.Error("annotation match excluded")
	}
}

func TestCollectMustGatherLogsAndO2(t *testing.T) {
	ctx := context.Background()
	clients := mustGatherHub(t)
	// A pod matching a log source; the fake log endpoint fails, which is
	// recorded as a note rather than a collector failure.
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "oran-o2ims-controller-manager-abc", Namespace: "oran-o2ims"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "manager"}}},
	}
	clients.Kube = kfake.NewClientset(pod)
	result, err := CollectMustGather(ctx, clients, MustGatherOptions{
		Dest: t.TempDir(), NoLogs: false, Profile: version.Profiles["4.22"],
	})
	if err != nil {
		t.Fatal(err)
	}
	var logs CollectorStatus
	for _, c := range result.Manifest.Collectors {
		if c.Name == "logs" {
			logs = c
		}
	}
	if logs.Status == CollectorFailed {
		t.Errorf("logs = %+v", logs)
	}

}

func TestCollectO2(t *testing.T) {
	mux := http.NewServeMux()
	responses := map[string]string{
		"/O2ims_infrastructureInventory/v2/locations":     `{"globalLocations":[]}`,
		"/O2ims_infrastructureInventory/v2/oCloudSites":   `{"oCloudSites":[]}`,
		"/O2ims_infrastructureInventory/v2/resourcePools": `{"resourcePools":[]}`,
		"/O2ims_infrastructureInventory/v2/resourceTypes": `{"resourceTypes":[]}`,
		"/O2ims_infrastructureCluster/v1/nodeClusters":    `{"nodeClusters":[]}`,
		"/O2ims_infrastructureMonitoring/v1/alarms":       `{"alarms":[]}`,
	}
	for path, body := range responses {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, body)
		})
	}
	server := httptest.NewServer(mux)
	defer server.Close()
	client, err := o2.New(server.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	status := collectO2(context.Background(), client, "v1", func(rel string, _ any) error {
		files = append(files, rel)
		return nil
	})
	if status.Status != "ok" || status.Items != 6 || len(files) != 6 {
		t.Errorf("status = %+v files = %v", status, files)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	defer bad.Close()
	client, err = o2.New(bad.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	status = collectO2(context.Background(), client, "v1", func(string, any) error { return nil })
	if status.Status != CollectorFailed {
		t.Errorf("bad status = %+v", status)
	}

	unauth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer unauth.Close()
	client, err = o2.New(unauth.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	status = collectO2(context.Background(), client, "v1", func(string, any) error { return nil })
	if status.Status != CollectorSkipped {
		t.Errorf("unauthorized status = %+v", status)
	}
}

func TestCollectMustGatherWithO2(t *testing.T) {
	ctx := context.Background()
	clients := mustGatherHub(t)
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
	result, err := CollectMustGather(ctx, clients, MustGatherOptions{
		Dest: t.TempDir(), NoLogs: true, Profile: version.Profiles["4.22"], O2: client, O2Version: "v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	var o2Status CollectorStatus
	for _, c := range result.Manifest.Collectors {
		if c.Name == "o2" {
			o2Status = c
		}
	}
	if o2Status.Status != "ok" {
		t.Errorf("o2 = %+v", o2Status)
	}
}

type mustGatherFailWriter struct{}

func (mustGatherFailWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestSingleRequestID(t *testing.T) {
	ctx := context.Background()
	if _, ok := singleRequestID(ctx, kubetest.Clients(nil).Dyn); ok {
		t.Error("empty hub returned a request")
	}
	one := kubetest.Clients(nil, provisioningRequest(prUUID, PhaseFulfilled))
	if id, ok := singleRequestID(ctx, one.Dyn); !ok || id != prUUID {
		t.Errorf("one request = %q, %t", id, ok)
	}
	two := kubetest.Clients(nil,
		provisioningRequest(prUUID, PhaseFulfilled),
		provisioningRequest(otherUUID, PhaseFulfilled),
	)
	if _, ok := singleRequestID(ctx, two.Dyn); ok {
		t.Error("two requests returned a unique id")
	}
}

func TestCollectMustGatherCollision(t *testing.T) {
	ctx := context.Background()
	clients := mustGatherHub(t)
	dest := t.TempDir()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	first, err := CollectMustGather(ctx, clients, MustGatherOptions{
		Dest: dest, NoLogs: true, Profile: version.Profiles["4.22"], Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := CollectMustGather(ctx, clients, MustGatherOptions{
		Dest: dest, NoLogs: true, Profile: version.Profiles["4.22"], Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.Dir == second.Dir {
		t.Errorf("collision reused %s", first.Dir)
	}
}

func TestBudgetWriterError(t *testing.T) {
	writer := &budgetWriter{remaining: 1, writer: mustGatherFailWriter{}}
	if _, err := writer.Write([]byte("ab")); err == nil {
		t.Error("writer error not propagated")
	}
}

func TestMustGatherDuplicateConfigMapRefs(t *testing.T) {
	ctx := context.Background()
	ct := provisionTemplate("True")
	ct.Object["spec"].(map[string]any)["templateDefaults"] = map[string]any{
		"clusterInstanceDefaults": "shared",
		"policyTemplateDefaults":  "shared",
	}
	shared := kubetest.Obj("v1", "ConfigMap", ctNS, "shared", map[string]any{
		"data": map[string]any{"clusterinstance-defaults": "x: y\n"},
	})
	clients := kubetest.Clients(nil, ct, shared)
	count, err := collectMustGatherObjects(ctx, clients, "", func(string, []byte) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 { // ClusterTemplate + one ConfigMap
		t.Errorf("count = %d", count)
	}
}

func TestMustGatherLogsWithStatus(t *testing.T) {
	ctx := context.Background()
	clients := mustGatherHub(t)
	clients.Kube = kfake.NewClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "oran-o2ims-controller-manager-abc", Namespace: "oran-o2ims"},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "manager"}}},
	})
	status := collectMustGatherLogs(ctx, clients, MustGatherOptions{}, prUUID, func(string, []byte) error { return nil })
	if status.Status == CollectorFailed {
		t.Errorf("logs = %+v", status)
	}
}

func TestBudgetWriterExhausted(t *testing.T) {
	writer := &budgetWriter{}
	if _, err := writer.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if !writer.truncated {
		t.Error("exhausted writer not marked truncated")
	}
}
