package ocloud

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/sebrandon1/go-toolbox/yamlx"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/fileutil"
	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/o2"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

// MustGatherSchema is the versioned support-bundle manifest shape.
const MustGatherSchema = "ocloud.must-gather/v1"

const (
	defaultLogBudget    = 1 << 20 // 1 MiB total
	defaultLogPerSource = 64 << 10
)

// MustGatherOptions configures a support bundle.
type MustGatherOptions struct {
	Dest       string
	Cluster    string
	Since      time.Duration
	NoLogs     bool
	Now        time.Time
	CLIVersion string
	Profile    version.Profile
	O2         *o2.Client
	O2Version  string
}

// CollectorState is the outcome of one collector.
type CollectorState string

// Collector states.
const (
	CollectorOK      CollectorState = "ok"
	CollectorFailed  CollectorState = "failed"
	CollectorSkipped CollectorState = "skipped"
)

// CollectorStatus records one collector's outcome.
type CollectorStatus struct {
	Name    string         `json:"name" yaml:"name"`
	Status  CollectorState `json:"status" yaml:"status"`
	Message string         `json:"message,omitempty" yaml:"message,omitempty"`
	Path    string         `json:"path,omitempty" yaml:"path,omitempty"`
	Items   int            `json:"items,omitempty" yaml:"items,omitempty"`
}

// MustGatherManifest is the bundle's machine-readable index.
type MustGatherManifest struct {
	Schema     string            `json:"schema" yaml:"schema"`
	CLIVersion string            `json:"cliVersion" yaml:"cliVersion"`
	Profile    string            `json:"profile" yaml:"profile"`
	Created    time.Time         `json:"created" yaml:"created"`
	Cluster    string            `json:"cluster,omitempty" yaml:"cluster,omitempty"`
	Since      string            `json:"since" yaml:"since"`
	NoLogs     bool              `json:"noLogs" yaml:"noLogs"`
	Collectors []CollectorStatus `json:"collectors" yaml:"collectors"`
	Files      map[string]string `json:"files" yaml:"files"`
	Complete   bool              `json:"complete" yaml:"complete"`
}

// MustGatherResult describes the generated bundle.
type MustGatherResult struct {
	Dir      string             `json:"dir" yaml:"dir"`
	Archive  string             `json:"archive" yaml:"archive"`
	Manifest MustGatherManifest `json:"manifest" yaml:"manifest"`
}

type mustGatherKind struct {
	name string
	gvr  schema.GroupVersionResource
}

var mustGatherKinds = []mustGatherKind{
	{"provisioningrequests", kube.GVRProvisioningRequest},
	{"nodeallocationrequests", kube.GVRNodeAllocationRequest},
	{"allocatednodes", kube.GVRAllocatedNode},
	{"clustertemplates", kube.GVRClusterTemplate},
	{"hardwareprofiles", kube.GVRHardwareProfile},
	{"clusterinstances", kube.GVRClusterInstance},
	{"managedclusters", kube.GVRManagedCluster},
	{"baremetalhosts", kube.GVRBareMetalHost},
}

var (
	urlUserinfoPattern   = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^/\s:@]+):([^/\s@]+)@`)
	bearerPattern        = regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=-]+`)
	keyValuePattern      = regexp.MustCompile(`(?i)(password|passwd|token|secret|credential|api[_-]?key)(\s*[:=]\s*)("[^"]*"|'[^']*'|[^\s,;]+)`)
	authorizationPattern = regexp.MustCompile(`(?i)(authorization\s*[:=]\s*)(basic|token)\s+[^\s,;]+`)
)

// RedactText removes common credential forms from logs, Events and URLs.
func RedactText(text string) string {
	text = urlUserinfoPattern.ReplaceAllString(text, `${1}<redacted>@`)
	text = bearerPattern.ReplaceAllString(text, `${1}<redacted>`)
	text = authorizationPattern.ReplaceAllString(text, `${1}${2} <redacted>`)
	text = keyValuePattern.ReplaceAllString(text, `${1}${2}<redacted>`)
	return text
}

// CollectMustGather writes an allowlisted, redacted support bundle and its
// tarball. Collector failures are recorded in the manifest and summary; they
// do not abort the remaining collection.
func CollectMustGather(ctx context.Context, clients *kube.Clients, opts MustGatherOptions) (*MustGatherResult, error) {
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if opts.Since <= 0 {
		opts.Since = 24 * time.Hour
	}
	if opts.Dest == "" {
		opts.Dest = "."
	}
	base := "ocloud-must-gather-" + now.UTC().Format("20060102-150405")
	bundleDir := filepath.Join(opts.Dest, base)
	for i := 1; ; i++ {
		if _, err := os.Stat(bundleDir); os.IsNotExist(err) {
			break
		} else if err != nil {
			return nil, err
		}
		bundleDir = filepath.Join(opts.Dest, fmt.Sprintf("%s-%d", base, i))
	}
	if err := os.MkdirAll(bundleDir, 0o700); err != nil {
		return nil, fmt.Errorf("creating %s: %w", bundleDir, err)
	}

	manifest := MustGatherManifest{
		Schema:     MustGatherSchema,
		CLIVersion: opts.CLIVersion,
		Profile:    opts.Profile.Release,
		Created:    now.UTC(),
		Cluster:    opts.Cluster,
		Since:      opts.Since.String(),
		NoLogs:     opts.NoLogs,
		Files:      map[string]string{},
		Complete:   true,
	}
	write := func(rel string, data []byte) error {
		return writeMustGatherFile(bundleDir, rel, data, manifest.Files)
	}
	writeJSON := func(rel string, value any) error {
		data, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			return err
		}
		return write(rel, append(data, '\n'))
	}

	// Doctor.
	doctor := Doctor(ctx, clients, DoctorOptions{})
	manifest.Collectors = append(manifest.Collectors, collector("doctor", "doctor.json", len(doctor), writeJSON("doctor.json", doctor)))
	// ACM health.
	acm := ACMHealth(ctx, clients)
	manifest.Collectors = append(manifest.Collectors, collector("acm-health", "acm-health.json", len(acm), writeJSON("acm-health.json", acm)))

	// Diagnose one request when it can be identified.
	target := opts.Cluster
	if target == "" {
		if id, ok := singleRequestID(ctx, clients.Dyn); ok {
			target = id
		} else {
			manifest.Collectors = append(manifest.Collectors, CollectorStatus{
				Name: "diagnose", Status: CollectorSkipped, Message: "no unique ProvisioningRequest; pass --cluster",
			})
		}
	}
	if target != "" {
		diagnosis, err := Diagnose(ctx, clients, target, DiagnoseOptions{
			Profile: opts.Profile, Since: opts.Since, NoLogs: opts.NoLogs, Now: now,
		})
		if err != nil {
			manifest.Collectors = append(manifest.Collectors, CollectorStatus{
				Name: "diagnose", Status: CollectorFailed, Message: err.Error(),
			})
		} else {
			manifest.Collectors = append(manifest.Collectors, collector("diagnose", "diagnose.json", len(diagnosis.Findings), writeJSON("diagnose.json", diagnosis)))
		}
	}

	// Allowlisted objects.
	objectCount, err := collectMustGatherObjects(ctx, clients, opts.Cluster, write)
	status := CollectorStatus{Name: "objects", Status: CollectorOK, Path: "objects", Items: objectCount}
	if err != nil {
		status.Status = CollectorFailed
		status.Message = err.Error()
	}
	manifest.Collectors = append(manifest.Collectors, status)

	// Bounded logs.
	if opts.NoLogs {
		manifest.Collectors = append(manifest.Collectors, CollectorStatus{Name: "logs", Status: CollectorSkipped, Message: "--no-logs"})
	} else {
		logStatus := collectMustGatherLogs(ctx, clients, opts, target, write)
		manifest.Collectors = append(manifest.Collectors, logStatus)
	}

	// O2 inventory and alarms, when a client is available.
	if opts.O2 == nil {
		manifest.Collectors = append(manifest.Collectors, CollectorStatus{
			Name: "o2", Status: CollectorSkipped, Message: "O2 credentials unavailable",
		})
	} else {
		manifest.Collectors = append(manifest.Collectors, collectO2(ctx, opts.O2, opts.O2Version, writeJSON))
	}

	for _, c := range manifest.Collectors {
		if c.Status == CollectorFailed {
			manifest.Complete = false
			break
		}
	}
	if err := write("summary.md", []byte(renderMustGatherSummary(manifest, doctor, acm, target))); err != nil {
		return nil, err
	}
	manifestData, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeMustGatherFile(bundleDir, "manifest.json", append(manifestData, '\n'), map[string]string{}); err != nil {
		return nil, err
	}
	archive := bundleDir + ".tar.gz"
	if err := writeMustGatherArchive(bundleDir, archive); err != nil {
		return nil, err
	}
	return &MustGatherResult{Dir: bundleDir, Archive: archive, Manifest: manifest}, nil
}

func collector(name, path string, items int, err error) CollectorStatus {
	status := CollectorStatus{Name: name, Status: CollectorOK, Path: path, Items: items}
	if err != nil {
		status.Status = CollectorFailed
		status.Message = err.Error()
	}
	return status
}

func singleRequestID(ctx context.Context, dyn dynamic.Interface) (string, bool) {
	list, err := dyn.Resource(kube.GVRProvisioningRequest).List(ctx, metav1.ListOptions{})
	if err != nil || len(list.Items) != 1 {
		return "", false
	}
	return list.Items[0].GetName(), true
}

func writeMustGatherFile(root, rel string, data []byte, hashes map[string]string) error {
	if !filepath.IsLocal(rel) || strings.Contains(rel, "..") {
		return fmt.Errorf("unsafe bundle path %q", rel)
	}
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		return err
	}
	if err := fileutil.WritePrivate(full, data); err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	hashes[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
	return nil
}

func collectMustGatherObjects(ctx context.Context, clients *kube.Clients, cluster string, write func(string, []byte) error) (int, error) {
	count := 0
	var firstErr error
	var templates []*unstructured.Unstructured
	for _, kind := range mustGatherKinds {
		list, err := clients.Dyn.Resource(kind.gvr).List(ctx, metav1.ListOptions{})
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("listing %s: %w", kind.name, err)
			}
			continue
		}
		for i := range list.Items {
			obj := &list.Items[i]
			if !includeMustGatherObject(kind.name, obj, cluster) {
				continue
			}
			if kind.name == "clustertemplates" {
				templates = append(templates, obj)
			}
			clean := sanitizeMustGather(obj)
			data, err := yamlx.Marshal(clean.Object)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			rel := objectPath(kind.name, obj)
			if err := write(rel, append(data, '\n')); err != nil {
				return count, err
			}
			count++
		}
	}
	// Only ConfigMaps referenced by collected ClusterTemplates are included.
	seen := map[string]bool{}
	for _, ct := range templates {
		for _, key := range []string{"clusterInstanceDefaults", "policyTemplateDefaults"} {
			name, _, _ := unstructured.NestedString(ct.Object, "spec", "templateDefaults", key)
			if name == "" || seen[ct.GetNamespace()+"/"+name] {
				continue
			}
			seen[ct.GetNamespace()+"/"+name] = true
			cm, err := clients.Dyn.Resource(kube.GVRConfigMap).Namespace(ct.GetNamespace()).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			clean := sanitizeMustGather(cm)
			data, err := yamlx.Marshal(clean.Object)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if err := write(objectPath("configmaps", cm), append(data, '\n')); err != nil {
				return count, err
			}
			count++
		}
	}
	return count, firstErr
}

func includeMustGatherObject(kind string, obj *unstructured.Unstructured, cluster string) bool {
	if cluster == "" {
		return true
	}
	// Shared hub-level templates and profiles are required context.
	if kind == "clustertemplates" || kind == "hardwareprofiles" {
		return true
	}
	if obj.GetName() == cluster || obj.GetNamespace() == cluster {
		return true
	}
	if str(obj, "spec", "name") == cluster {
		return true
	}
	for _, value := range obj.GetLabels() {
		if value == cluster {
			return true
		}
	}
	for _, value := range obj.GetAnnotations() {
		if value == cluster {
			return true
		}
	}
	return false
}

func objectPath(kind string, obj *unstructured.Unstructured) string {
	parts := []string{"objects", kind}
	if obj.GetNamespace() != "" {
		parts = append(parts, safeMustGatherSegment(obj.GetNamespace()))
	}
	parts = append(parts, safeMustGatherSegment(obj.GetName())+".yaml")
	return filepath.ToSlash(filepath.Join(parts...))
}

func safeMustGatherSegment(value string) string {
	value = strings.ToLower(value)
	var b strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-.")
	if out == "" {
		return "unknown"
	}
	return out
}

func sanitizeMustGather(obj *unstructured.Unstructured) *unstructured.Unstructured {
	clean := &unstructured.Unstructured{Object: mustGatherCopy(obj.Object)}
	unstructured.RemoveNestedField(clean.Object, "metadata", "managedFields")
	unstructured.RemoveNestedField(clean.Object, "metadata", "uid")
	unstructured.RemoveNestedField(clean.Object, "metadata", "resourceVersion")
	unstructured.RemoveNestedField(clean.Object, "metadata", "creationTimestamp")
	unstructured.RemoveNestedField(clean.Object, "metadata", "generation")
	unstructured.RemoveNestedField(clean.Object, "metadata", "selfLink")
	redactMustGatherValue(clean.Object, "")
	return clean
}

func mustGatherCopy(value map[string]any) map[string]any {
	out := make(map[string]any, len(value))
	for key, child := range value {
		out[key] = mustGatherCopyValue(child)
	}
	return out
}

func mustGatherCopyValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return mustGatherCopy(typed)
	case []any:
		out := make([]any, len(typed))
		for i, child := range typed {
			out[i] = mustGatherCopyValue(child)
		}
		return out
	default:
		return value
	}
}

func redactMustGatherValue(value any, path string) any {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			childPath := key
			if path != "" {
				childPath = path + "." + key
			}
			if sensitiveMustGatherPath(childPath) {
				typed[key] = "<redacted>"
				continue
			}
			typed[key] = redactMustGatherValue(child, childPath)
		}
		return typed
	case []any:
		for i, child := range typed {
			typed[i] = redactMustGatherValue(child, path)
		}
		return typed
	case string:
		return RedactText(typed)
	default:
		return value
	}
}

func sensitiveMustGatherPath(path string) bool {
	lower := strings.ToLower(path)
	for _, marker := range []string{"password", "passwd", "token", "secret", "credential", "authorization", "privatekey", "private_key", "apikey", "api_key"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func mustGatherOCMNamespace(ctx context.Context, clients *kube.Clients) string {
	comp, _ := DetectOCM(ctx, clients.Dyn)
	if comp.Namespace != "" {
		return comp.Namespace
	}
	return DefaultOCMNamespace
}

func collectMustGatherLogs(ctx context.Context, clients *kube.Clients, opts MustGatherOptions, target string, write func(string, []byte) error) CollectorStatus {
	status := CollectorStatus{Name: "logs", Status: CollectorOK, Path: "logs"}
	terms := []string{opts.Cluster}
	if target != "" {
		if provision, err := GetProvisionStatus(ctx, clients.Dyn, target, opts.Profile); err == nil {
			terms = LogTerms(provision)
		}
	}
	total := &budgetWriter{remaining: defaultLogBudget}
	var notes []string
	for _, source := range ProvisionLogSources(mustGatherOCMNamespace(ctx, clients)) {
		var buf strings.Builder
		perSource := &budgetWriter{remaining: defaultLogPerSource, writer: io.MultiWriter(&buf, total)}
		_, err := CollectLogs(ctx, clients.Kube, []LogSource{source}, terms, opts.Since, perSource)
		if err != nil {
			notes = append(notes, err.Error())
		}
		if perSource.truncated || total.truncated {
			total.truncated = true
		}
		if buf.Len() > 0 {
			name := safeMustGatherSegment(source.Namespace + "-" + source.PodPrefix + "-" + source.Container)
			if err := write("logs/"+name+".log", []byte(RedactText(buf.String()))); err != nil {
				status.Status = CollectorFailed
				status.Message = err.Error()
				return status
			}
			status.Items++
		}
	}
	if total.truncated {
		status.Message = "log output truncated at the per-source or total budget"
	}
	if len(notes) > 0 {
		status.Message = strings.TrimSpace(status.Message + "; " + strings.Join(notes, "; "))
	}
	return status
}

type budgetWriter struct {
	remaining int64
	writer    io.Writer
	truncated bool
}

func (w *budgetWriter) Write(p []byte) (int, error) {
	original := len(p)
	if w.remaining <= 0 {
		w.truncated = true
		return original, nil
	}
	if int64(len(p)) > w.remaining {
		p = p[:w.remaining]
		w.truncated = true
	}
	w.remaining -= int64(len(p))
	if w.writer != nil {
		if _, err := w.writer.Write(p); err != nil {
			return original, err
		}
	}
	return original, nil
}

func collectO2(ctx context.Context, client *o2.Client, version string, write func(string, any) error) CollectorStatus {
	status := CollectorStatus{Name: "o2", Status: CollectorOK, Path: "o2"}
	calls := []struct {
		name string
		fn   func() (any, error)
	}{
		{"locations", func() (any, error) { return client.Locations(ctx) }},
		{"sites", func() (any, error) { return client.OCloudSites(ctx) }},
		{"resource-pools", func() (any, error) { return client.ResourcePools(ctx) }},
		{"resource-types", func() (any, error) { return client.ResourceTypes(ctx) }},
		{"node-clusters", func() (any, error) { return client.NodeClusters(ctx) }},
		{"alarms", func() (any, error) { return client.Alarms(ctx, version) }},
	}
	for _, call := range calls {
		value, err := call.fn()
		if err != nil {
			if errors.Is(err, o2.ErrUnauthorized) {
				status.Status = CollectorSkipped
				status.Message = fmt.Sprintf("%s: O2 credentials rejected", call.name)
				return status
			}
			status.Status = CollectorFailed
			status.Message = fmt.Sprintf("%s: %v", call.name, err)
			return status
		}
		if err := write("o2/"+call.name+".json", value); err != nil {
			status.Status = CollectorFailed
			status.Message = err.Error()
			return status
		}
		status.Items++
	}
	return status
}

func renderMustGatherSummary(manifest MustGatherManifest, doctor, acm []Check, target string) string {
	var b strings.Builder
	b.WriteString("# O-Cloud must-gather\n\n")
	fmt.Fprintf(&b, "Created: %s\n\n", manifest.Created.Format(time.RFC3339))
	fmt.Fprintf(&b, "CLI: %s  \nProfile: %s  \n", manifest.CLIVersion, manifest.Profile)
	if manifest.Cluster != "" {
		fmt.Fprintf(&b, "Cluster scope: %s  \n", manifest.Cluster)
	}
	fmt.Fprintf(&b, "Complete: %t\n\n", manifest.Complete)
	b.WriteString("## Collectors\n\n| Collector | Status | Items | Notes |\n|---|---|---|---|\n")
	for _, c := range manifest.Collectors {
		fmt.Fprintf(&b, "| %s | %s | %d | %s |\n", c.Name, c.Status, c.Items, strings.ReplaceAll(c.Message, "|", "\\|"))
	}
	b.WriteString("\n## Failed checks\n\n")
	writeFailedChecks := func(name string, checks []Check) {
		for _, check := range checks {
			if check.Status == CheckFail {
				fmt.Fprintf(&b, "- **%s / %s**: %s\n", name, check.Name, check.Detail)
			}
		}
	}
	writeFailedChecks("doctor", doctor)
	writeFailedChecks("acm-health", acm)
	if target != "" {
		fmt.Fprintf(&b, "\nDiagnose target: `%s` (see `diagnose.json`).\n", target)
	}
	b.WriteString("\n## Sharing\n\n")
	b.WriteString("Secrets and kubeconfigs are excluded. Review `objects/`, `logs/` and `o2/` before sharing; sensitive-looking values are redacted, but redaction is not a guarantee.\n")
	return b.String()
}

func writeMustGatherArchive(dir, archive string) error {
	file, err := os.OpenFile(archive, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	gzipWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzipWriter)
	fail := func(err error) error {
		_ = tarWriter.Close()
		_ = gzipWriter.Close()
		_ = file.Close()
		return err
	}
	err = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to archive symlink %s", path)
		}
		if info.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("refusing to archive non-regular file %s", path)
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if !filepath.IsLocal(rel) {
			return fmt.Errorf("unsafe archive path %s", rel)
		}
		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		header.Name = filepath.ToSlash(rel)
		header.ModTime = time.Unix(0, 0).UTC()
		if err := tarWriter.WriteHeader(header); err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(tarWriter, in)
		closeErr := in.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
	if err != nil {
		return fail(err)
	}
	if err := tarWriter.Close(); err != nil {
		return fail(err)
	}
	if err := gzipWriter.Close(); err != nil {
		return fail(err)
	}
	return file.Close()
}

// SortedCollectorNames is used by tests and deterministic output.
func SortedCollectorNames(collectors []CollectorStatus) []string {
	names := make([]string, 0, len(collectors))
	for _, c := range collectors {
		names = append(names, c.Name)
	}
	sort.Strings(names)
	return names
}
