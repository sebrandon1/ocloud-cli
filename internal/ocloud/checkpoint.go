package ocloud

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sebrandon1/go-toolbox/yamlx"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/fileutil"
	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

// CheckpointSchema is the versioned shape of a day-2 before-image.
const CheckpointSchema = "ocloud.checkpoint/v1"

// CheckpointOptions controls an automatic checkpoint. Enabled is set by the
// CLI; library callers can leave it false to keep a mutation checkpoint-free.
type CheckpointOptions struct {
	Enabled    bool
	Dir        string
	Operation  string
	Note       string
	CLIVersion string
	OCMVersion string
}

// CheckpointObject is the declarative part of one captured object. Metadata
// needed to identify it and detect divergence is kept, but server-managed
// metadata and status are never restored.
type CheckpointObject struct {
	Kind            string         `json:"kind" yaml:"kind"`
	Namespace       string         `json:"namespace,omitempty" yaml:"namespace,omitempty"`
	Name            string         `json:"name" yaml:"name"`
	ResourceVersion string         `json:"resourceVersion,omitempty" yaml:"resourceVersion,omitempty"`
	Spec            map[string]any `json:"spec,omitempty" yaml:"spec,omitempty"`
}

// CheckpointConfigMap is a captured ConfigMap's declarative data.
type CheckpointConfigMap struct {
	Kind            string            `json:"kind" yaml:"kind"`
	Namespace       string            `json:"namespace,omitempty" yaml:"namespace,omitempty"`
	Name            string            `json:"name" yaml:"name"`
	ResourceVersion string            `json:"resourceVersion,omitempty" yaml:"resourceVersion,omitempty"`
	Data            map[string]string `json:"data,omitempty" yaml:"data,omitempty"`
	BinaryData      map[string]string `json:"binaryData,omitempty" yaml:"binaryData,omitempty"`
}

// Checkpoint is a restorable before-image of a ProvisioningRequest and the
// template objects it references. ExpectedSpec is the request spec the
// automatic operation was expected to produce; it lets rollback distinguish
// the checkpointed mutation from later out-of-band changes.
type Checkpoint struct {
	Schema              string                `json:"schema" yaml:"schema"`
	Created             time.Time             `json:"created" yaml:"created"`
	Operation           string                `json:"operation" yaml:"operation"`
	Note                string                `json:"note,omitempty" yaml:"note,omitempty"`
	CLIVersion          string                `json:"cliVersion,omitempty" yaml:"cliVersion,omitempty"`
	OCMVersion          string                `json:"ocmVersion,omitempty" yaml:"ocmVersion,omitempty"`
	ProvisioningRequest CheckpointObject      `json:"provisioningRequest" yaml:"provisioningRequest"`
	ClusterTemplate     *CheckpointObject     `json:"clusterTemplate,omitempty" yaml:"clusterTemplate,omitempty"`
	ConfigMaps          []CheckpointConfigMap `json:"configMaps,omitempty" yaml:"configMaps,omitempty"`
	ExpectedSpec        map[string]any        `json:"expectedSpec,omitempty" yaml:"expectedSpec,omitempty"`
}

// CheckpointSummary is the list form of a checkpoint.
type CheckpointSummary struct {
	Timestamp string `json:"timestamp" yaml:"timestamp"`
	Path      string `json:"path" yaml:"path"`
	Created   string `json:"created" yaml:"created"`
	Operation string `json:"operation" yaml:"operation"`
	Note      string `json:"note,omitempty" yaml:"note,omitempty"`
	Objects   int    `json:"objects" yaml:"objects"`
}

// RollbackOptions selects a checkpoint and controls the write path.
type RollbackOptions struct {
	ID      string
	Dir     string
	To      string
	DryRun  bool
	Confirm bool
}

// RollbackResult is the reviewable outcome of a rollback.
type RollbackResult struct {
	Plan       *Plan  `json:"plan" yaml:"plan"`
	Action     string `json:"action" yaml:"action"`
	Checkpoint string `json:"checkpoint" yaml:"checkpoint"`
}

// DefaultCheckpointDir is where automatic and manual checkpoints live. The
// environment override keeps tests and isolated workspaces out of the repo.
func DefaultCheckpointDir() string {
	if dir := os.Getenv("OCLOUD_CHECKPOINT_DIR"); dir != "" {
		return dir
	}
	return filepath.Join(".ocloud", "checkpoints")
}

func checkpointDir(dir string) string {
	if dir != "" {
		return dir
	}
	return DefaultCheckpointDir()
}

func validCheckpointID(id string) bool {
	return id != "" && filepath.IsLocal(id) && filepath.Base(id) == id
}

func checkpointStamp(t time.Time) string {
	return t.UTC().Format("20060102T150405.000000000Z")
}

// CreateCheckpoint captures the request, its ClusterTemplate and the
// ConfigMaps that template references, then writes them atomically at mode
// 0600. expectedSpec is the spec the automatic mutation is expected to
// produce; it is nil for a manual checkpoint.
func CreateCheckpoint(ctx context.Context, dyn dynamic.Interface, id string, opts CheckpointOptions, expectedSpec map[string]any) (*Checkpoint, string, error) {
	if !validCheckpointID(id) {
		return nil, "", fmt.Errorf("invalid ProvisioningRequest name %q", id)
	}
	pr, err := dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, id, metav1.GetOptions{})
	if err != nil {
		return nil, "", fmt.Errorf("reading ProvisioningRequest %s: %w", id, err)
	}
	cp := &Checkpoint{
		Schema:     CheckpointSchema,
		Created:    time.Now().UTC(),
		Operation:  opts.Operation,
		Note:       opts.Note,
		CLIVersion: opts.CLIVersion,
		OCMVersion: opts.OCMVersion,
	}
	if cp.Operation == "" {
		cp.Operation = "manual"
	}
	spec := nestedMap(pr.Object, "spec")
	cp.ProvisioningRequest = CheckpointObject{
		Kind:            "ProvisioningRequest",
		Namespace:       pr.GetNamespace(),
		Name:            pr.GetName(),
		ResourceVersion: pr.GetResourceVersion(),
		Spec:            copyMap(spec),
	}
	templateName := str(pr, "spec", "templateName")
	templateVersion := str(pr, "spec", "templateVersion")
	if templateName != "" && templateVersion != "" {
		ct, err := FindTemplate(ctx, dyn, templateName, templateVersion)
		if err != nil {
			return nil, "", err
		}
		ctSpec := nestedMap(ct.Object, "spec")
		cp.ClusterTemplate = &CheckpointObject{
			Kind:            "ClusterTemplate",
			Namespace:       ct.GetNamespace(),
			Name:            ct.GetName(),
			ResourceVersion: ct.GetResourceVersion(),
			Spec:            copyMap(ctSpec),
		}
		cp.ConfigMaps, err = checkpointConfigMaps(ctx, dyn, ct)
		if err != nil {
			return nil, "", err
		}
	}
	if expectedSpec != nil {
		cp.ExpectedSpec = copyMap(expectedSpec)
	}
	path, err := writeCheckpoint(checkpointDir(opts.Dir), cp)
	if err != nil {
		return nil, "", err
	}
	return cp, path, nil
}

func checkpointConfigMaps(ctx context.Context, dyn dynamic.Interface, ct *unstructured.Unstructured) ([]CheckpointConfigMap, error) {
	var out []CheckpointConfigMap
	seen := map[string]bool{}
	for _, key := range []string{"clusterInstanceDefaults", "policyTemplateDefaults"} {
		name, _, _ := unstructured.NestedString(ct.Object, "spec", "templateDefaults", key)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		cm, err := dyn.Resource(kube.GVRConfigMap).Namespace(ct.GetNamespace()).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("reading ConfigMap %s/%s: %w", ct.GetNamespace(), name, err)
		}
		out = append(out, snapshotConfigMap(cm))
		if key != "clusterInstanceDefaults" {
			continue
		}
		data, _, _ := unstructured.NestedStringMap(cm.Object, "data")
		var defaults struct {
			ExtraManifestsRefs []struct {
				Name string `json:"name" yaml:"name"`
			} `json:"extraManifestsRefs" yaml:"extraManifestsRefs"`
		}
		if raw := data[clusterInstanceDefaultsKey]; raw != "" {
			if err := yamlx.Unmarshal([]byte(raw), &defaults); err != nil {
				return nil, fmt.Errorf("parsing ConfigMap %s/%s %s: %w", cm.GetNamespace(), cm.GetName(), clusterInstanceDefaultsKey, err)
			}
		}
		for _, ref := range defaults.ExtraManifestsRefs {
			if ref.Name == "" || seen[ref.Name] {
				continue
			}
			seen[ref.Name] = true
			extra, err := dyn.Resource(kube.GVRConfigMap).Namespace(ct.GetNamespace()).Get(ctx, ref.Name, metav1.GetOptions{})
			if err != nil {
				return nil, fmt.Errorf("reading ConfigMap %s/%s: %w", ct.GetNamespace(), ref.Name, err)
			}
			out = append(out, snapshotConfigMap(extra))
		}
	}
	return out, nil
}

func snapshotConfigMap(cm *unstructured.Unstructured) CheckpointConfigMap {
	data, _, _ := unstructured.NestedStringMap(cm.Object, "data")
	binary, _, _ := unstructured.NestedStringMap(cm.Object, "binaryData")
	return CheckpointConfigMap{
		Kind:            "ConfigMap",
		Namespace:       cm.GetNamespace(),
		Name:            cm.GetName(),
		ResourceVersion: cm.GetResourceVersion(),
		Data:            maps.Clone(data),
		BinaryData:      maps.Clone(binary),
	}
}

func writeCheckpoint(dir string, cp *Checkpoint) (string, error) {
	if !validCheckpointID(cp.ProvisioningRequest.Name) {
		return "", fmt.Errorf("invalid ProvisioningRequest name %q", cp.ProvisioningRequest.Name)
	}
	idDir := filepath.Join(dir, cp.ProvisioningRequest.Name)
	if err := os.MkdirAll(idDir, 0o700); err != nil {
		return "", fmt.Errorf("creating %s: %w", idDir, err)
	}
	if err := os.Chmod(idDir, 0o700); err != nil {
		return "", fmt.Errorf("securing %s: %w", idDir, err)
	}
	data, err := yamlx.Marshal(cp)
	if err != nil {
		return "", fmt.Errorf("encoding checkpoint: %w", err)
	}
	base := checkpointStamp(cp.Created)
	path := filepath.Join(idDir, base+".yaml")
	for i := 1; ; i++ {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			break
		} else if err != nil {
			return "", err
		}
		path = filepath.Join(idDir, fmt.Sprintf("%s-%d.yaml", base, i))
	}
	if err := fileutil.WritePrivate(path, append(data, '\n')); err != nil {
		return "", fmt.Errorf("writing checkpoint: %w", err)
	}
	return path, nil
}

func readCheckpointFile(path string) (*Checkpoint, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cp := &Checkpoint{}
	if err := yamlx.Unmarshal(raw, cp); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	if cp.Schema != CheckpointSchema {
		return nil, fmt.Errorf("%s: unsupported checkpoint schema %q", path, cp.Schema)
	}
	if cp.ProvisioningRequest.Name == "" {
		return nil, fmt.Errorf("%s: checkpoint has no ProvisioningRequest", path)
	}
	return cp, nil
}

// ListCheckpoints returns newest-first summaries for one request.
func ListCheckpoints(dir, id string) ([]CheckpointSummary, error) {
	if !validCheckpointID(id) {
		return nil, fmt.Errorf("invalid ProvisioningRequest name %q", id)
	}
	idDir := filepath.Join(checkpointDir(dir), id)
	entries, err := os.ReadDir(idDir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []CheckpointSummary
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yaml") {
			continue
		}
		path := filepath.Join(idDir, entry.Name())
		cp, err := readCheckpointFile(path)
		if err != nil {
			return nil, err
		}
		out = append(out, CheckpointSummary{
			Timestamp: strings.TrimSuffix(entry.Name(), ".yaml"),
			Path:      path,
			Created:   cp.Created.UTC().Format(time.RFC3339),
			Operation: cp.Operation,
			Note:      cp.Note,
			Objects:   1 + len(cp.ConfigMaps) + boolInt(cp.ClusterTemplate != nil),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Timestamp > out[j].Timestamp })
	return out, nil
}

func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// LoadCheckpoint reads a checkpoint by file timestamp, or the newest one when
// to is empty or "last".
func LoadCheckpoint(dir, id, to string) (*Checkpoint, string, error) {
	if !validCheckpointID(id) {
		return nil, "", fmt.Errorf("invalid ProvisioningRequest name %q", id)
	}
	idDir := filepath.Join(checkpointDir(dir), id)
	entries, err := os.ReadDir(idDir)
	if os.IsNotExist(err) {
		return nil, "", fmt.Errorf("no checkpoints for ProvisioningRequest %s", id)
	}
	if err != nil {
		return nil, "", err
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".yaml") {
			names = append(names, entry.Name())
		}
	}
	if len(names) == 0 {
		return nil, "", fmt.Errorf("no checkpoints for ProvisioningRequest %s", id)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	chosen := ""
	if to == "" || to == "last" {
		chosen = names[0]
	} else {
		for _, name := range names {
			if strings.TrimSuffix(name, ".yaml") == to {
				chosen = name
				break
			}
		}
		if chosen == "" {
			return nil, "", fmt.Errorf("checkpoint %q not found for ProvisioningRequest %s", to, id)
		}
	}
	path := filepath.Join(idDir, chosen)
	cp, err := readCheckpointFile(path)
	if err != nil {
		return nil, "", err
	}
	return cp, path, nil
}

// Redacted returns a copy safe to print: sensitive-looking spec/data paths and
// all binary ConfigMap values are replaced.
func (cp *Checkpoint) Redacted() *Checkpoint {
	if cp == nil {
		return nil
	}
	out := *cp
	out.ProvisioningRequest.Spec = redactedMap("spec", cp.ProvisioningRequest.Spec)
	if cp.ClusterTemplate != nil {
		ct := *cp.ClusterTemplate
		ct.Spec = redactedMap("spec", cp.ClusterTemplate.Spec)
		out.ClusterTemplate = &ct
	}
	out.ConfigMaps = make([]CheckpointConfigMap, 0, len(cp.ConfigMaps))
	for _, cm := range cp.ConfigMaps {
		copyCM := cm
		copyCM.Data = redactedStringMap("data", cm.Data, false)
		copyCM.BinaryData = redactedStringMap("binaryData", cm.BinaryData, true)
		out.ConfigMaps = append(out.ConfigMaps, copyCM)
	}
	out.ExpectedSpec = redactedMap("spec", cp.ExpectedSpec)
	return &out
}

func copyUnstructured(u *unstructured.Unstructured) *unstructured.Unstructured {
	if u == nil {
		return nil
	}
	return &unstructured.Unstructured{Object: copyMap(u.Object)}
}

func copyMap(value map[string]any) map[string]any {
	if value == nil {
		return nil
	}
	out := make(map[string]any, len(value))
	for key, child := range value {
		out[key] = copyValue(child)
	}
	return out
}

func copyValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return copyMap(typed)
	case map[string]string:
		return maps.Clone(typed)
	case []any:
		out := make([]any, len(typed))
		for i, child := range typed {
			out[i] = copyValue(child)
		}
		return out
	case []string:
		return append([]string(nil), typed...)
	default:
		return value
	}
}

func redactedMap(path string, value map[string]any) map[string]any {
	if value == nil {
		return nil
	}
	red, _ := redactPlanValue(path, value).(map[string]any)
	return red
}

func redactedStringMap(prefix string, values map[string]string, all bool) map[string]string {
	if values == nil {
		return nil
	}
	out := make(map[string]string, len(values))
	for key, value := range values {
		path := joinPath(prefix, key)
		if all || sensitivePlanPath(path) || containsSensitive(value) {
			out[key] = "<redacted>"
			continue
		}
		out[key] = value
	}
	return out
}

func containsSensitive(value string) bool {
	lower := strings.ToLower(value)
	for _, marker := range sensitiveMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// Rollback restores the checkpoint's declarative state. It previews through
// the Day 2 plan engine, refuses unsafe phases and post-checkpoint divergence,
// and requires --confirm for the write path.
func Rollback(ctx context.Context, dyn dynamic.Interface, opts RollbackOptions) (*RollbackResult, error) {
	cp, path, err := LoadCheckpoint(opts.Dir, opts.ID, opts.To)
	if err != nil {
		return nil, err
	}
	plan, err := buildRollbackPlan(ctx, dyn, cp)
	result := &RollbackResult{Plan: plan, Checkpoint: path}
	if err != nil {
		return result, err
	}
	if plan == nil || !plan.HasChanges() {
		result.Action = "unchanged"
		return result, nil
	}
	if opts.DryRun {
		result.Action = "would rollback"
		return result, nil
	}
	if !opts.Confirm {
		return result, fmt.Errorf("refusing to rollback without --confirm (or use --dry-run)")
	}
	// Re-check after the operator reviewed the plan: a concurrent edit or a
	// newly progressing reconciliation must not be overwritten.
	if _, err := buildRollbackPlan(ctx, dyn, cp); err != nil {
		return result, err
	}
	if err := restoreCheckpoint(ctx, dyn, cp); err != nil {
		return result, err
	}
	result.Action = "rolled back"
	return result, nil
}

func rollbackBlocker(pr *unstructured.Unstructured) string {
	id := pr.GetName()
	switch phase := Phase(str(pr, "status", "provisioningStatus", "provisioningPhase")); phase {
	case PhasePending, PhaseProgressing, PhaseDeleting:
		return fmt.Sprintf("ProvisioningRequest %s is %s; wait for reconciliation to finish", id, phase)
	}
	observed, _, _ := unstructured.NestedInt64(pr.Object, "status", "observedGeneration")
	if generation := pr.GetGeneration(); generation > 0 && observed < generation {
		return fmt.Sprintf("ProvisioningRequest %s generation %d has not been observed (observed %d); wait for reconciliation to finish", id, generation, observed)
	}
	return ""
}

func buildRollbackPlan(ctx context.Context, dyn dynamic.Interface, cp *Checkpoint) (*Plan, error) {
	id := cp.ProvisioningRequest.Name
	pr, err := dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, id, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("reading ProvisioningRequest %s: %w", id, err)
	}
	if blocker := rollbackBlocker(pr); blocker != "" {
		return nil, fmt.Errorf("rollback refused: %s", blocker)
	}
	desiredPR := copyUnstructured(pr)
	desiredPR.Object["spec"] = copyMap(cp.ProvisioningRequest.Spec)
	plan := BuildPlan("rollback", id, pr, desiredPR)
	var divergences []string
	liveSpec := nestedMap(pr.Object, "spec")
	sameCheckpoint, _ := SameJSON(liveSpec, cp.ProvisioningRequest.Spec)
	sameExpected := false
	if cp.ExpectedSpec != nil {
		sameExpected, _ = SameJSON(liveSpec, cp.ExpectedSpec)
	}
	if !sameCheckpoint && !sameExpected {
		divergences = append(divergences, "ProvisioningRequest/"+id)
	}

	if cp.ClusterTemplate != nil {
		ct, err := dyn.Resource(kube.GVRClusterTemplate).Namespace(cp.ClusterTemplate.Namespace).Get(ctx, cp.ClusterTemplate.Name, metav1.GetOptions{})
		if err != nil {
			return plan, fmt.Errorf("reading ClusterTemplate for rollback: %w", err)
		}
		ctSpec := nestedMap(ct.Object, "spec")
		same, _ := SameJSON(ctSpec, cp.ClusterTemplate.Spec)
		if !same {
			divergences = append(divergences, "ClusterTemplate/"+ct.GetName())
			desiredCT := copyUnstructured(ct)
			desiredCT.Object["spec"] = copyMap(cp.ClusterTemplate.Spec)
			ctPlan := BuildPlan("rollback", id, ct, desiredCT)
			plan.Entries = append(plan.Entries, ctPlan.Entries...)
		}
	}

	for _, saved := range cp.ConfigMaps {
		cm, err := dyn.Resource(kube.GVRConfigMap).Namespace(saved.Namespace).Get(ctx, saved.Name, metav1.GetOptions{})
		if err != nil {
			return plan, fmt.Errorf("reading ConfigMap %s/%s for rollback: %w", saved.Namespace, saved.Name, err)
		}
		if configMapMatches(cm, saved) {
			continue
		}
		divergences = append(divergences, "ConfigMap/"+saved.Namespace+"/"+saved.Name)
		plan.Entries = append(plan.Entries, configMapDiffEntries(cm, saved)...)
	}
	plan.Entries = dropNoopEntries(plan.Entries)
	if len(divergences) > 0 {
		return plan, fmt.Errorf("rollback refused: live state diverged since the checkpoint: %s; review the plan and create a fresh checkpoint or reconcile manually", strings.Join(divergences, ", "))
	}
	return plan, nil
}

func dropNoopEntries(entries []PlanEntry) []PlanEntry {
	hasChange := false
	for _, entry := range entries {
		if entry.Action != PlanNoop {
			hasChange = true
			break
		}
	}
	if !hasChange {
		return entries
	}
	out := entries[:0]
	for _, entry := range entries {
		if entry.Action != PlanNoop {
			out = append(out, entry)
		}
	}
	return out
}

func configMapMatches(cm *unstructured.Unstructured, saved CheckpointConfigMap) bool {
	data, _, _ := unstructured.NestedStringMap(cm.Object, "data")
	binary, _, _ := unstructured.NestedStringMap(cm.Object, "binaryData")
	return maps.Equal(data, saved.Data) && maps.Equal(binary, saved.BinaryData)
}

func configMapDiffEntries(cm *unstructured.Unstructured, saved CheckpointConfigMap) []PlanEntry {
	oldValues := map[string]any{}
	newValues := map[string]any{}
	for _, item := range []struct {
		prefix string
		old    map[string]string
		new    map[string]string
	}{
		{"data", stringMap(cm.Object, "data"), saved.Data},
		{"binaryData", stringMap(cm.Object, "binaryData"), saved.BinaryData},
	} {
		for key, value := range item.old {
			oldValues[item.prefix+"."+key] = value
		}
		for key, value := range item.new {
			newValues[item.prefix+"."+key] = value
		}
	}
	keys := map[string]bool{}
	for key := range oldValues {
		keys[key] = true
	}
	for key := range newValues {
		keys[key] = true
	}
	sorted := make([]string, 0, len(keys))
	for key := range keys {
		sorted = append(sorted, key)
	}
	sort.Strings(sorted)
	object := "ConfigMap/" + saved.Namespace + "/" + saved.Name
	var entries []PlanEntry
	for _, path := range sorted {
		before, hadBefore := oldValues[path]
		after, hasAfter := newValues[path]
		entry := PlanEntry{Object: object, Path: path}
		switch {
		case hadBefore && !hasAfter:
			entry.Action = PlanRemove
			entry.Before = redactPlanValue(path, before)
		case !hadBefore && hasAfter:
			entry.Action = PlanCreate
			entry.After = redactPlanValue(path, after)
		default:
			same, _ := SameJSON(before, after)
			if same {
				continue
			}
			entry.Action = PlanChange
			entry.Before = redactPlanValue(path, before)
			entry.After = redactPlanValue(path, after)
		}
		entries = append(entries, entry)
	}
	return entries
}

func stringMap(obj map[string]any, field string) map[string]string {
	out, _, _ := unstructured.NestedStringMap(obj, field)
	return out
}

func restoreCheckpoint(ctx context.Context, dyn dynamic.Interface, cp *Checkpoint) error {
	if cp.ClusterTemplate != nil {
		ct, err := dyn.Resource(kube.GVRClusterTemplate).Namespace(cp.ClusterTemplate.Namespace).Get(ctx, cp.ClusterTemplate.Name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("reading ClusterTemplate for restore: %w", err)
		}
		ctSpec := nestedMap(ct.Object, "spec")
		if same, _ := SameJSON(ctSpec, cp.ClusterTemplate.Spec); !same {
			patch, err := addPatch("/spec", cp.ClusterTemplate.Spec)
			if err != nil {
				return err
			}
			if _, err := dyn.Resource(kube.GVRClusterTemplate).Namespace(ct.GetNamespace()).Patch(ctx, ct.GetName(), types.JSONPatchType, patch, metav1.PatchOptions{}); err != nil {
				return fmt.Errorf("restoring ClusterTemplate %s/%s: %w", ct.GetNamespace(), ct.GetName(), err)
			}
		}
	}
	for _, saved := range cp.ConfigMaps {
		cm, err := dyn.Resource(kube.GVRConfigMap).Namespace(saved.Namespace).Get(ctx, saved.Name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("reading ConfigMap %s/%s for restore: %w", saved.Namespace, saved.Name, err)
		}
		if configMapMatches(cm, saved) {
			continue
		}
		ops := []map[string]any{{"op": "add", "path": "/data", "value": stringMapToAny(saved.Data)}}
		if saved.BinaryData != nil {
			ops = append(ops, map[string]any{"op": "add", "path": "/binaryData", "value": stringMapToAny(saved.BinaryData)})
		} else if _, found := cm.Object["binaryData"]; found {
			ops = append(ops, map[string]any{"op": "remove", "path": "/binaryData"})
		}
		patch, err := json.Marshal(ops)
		if err != nil {
			return err
		}
		if _, err := dyn.Resource(kube.GVRConfigMap).Namespace(saved.Namespace).Patch(ctx, saved.Name, types.JSONPatchType, patch, metav1.PatchOptions{}); err != nil {
			return fmt.Errorf("restoring ConfigMap %s/%s: %w", saved.Namespace, saved.Name, err)
		}
	}
	pr, err := dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, cp.ProvisioningRequest.Name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("reading ProvisioningRequest for restore: %w", err)
	}
	if same, _ := SameJSON(nestedMap(pr.Object, "spec"), cp.ProvisioningRequest.Spec); same {
		return nil
	}
	patch, err := addPatch("/spec", cp.ProvisioningRequest.Spec)
	if err != nil {
		return err
	}
	if _, err := dyn.Resource(kube.GVRProvisioningRequest).Patch(ctx, cp.ProvisioningRequest.Name, types.JSONPatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("restoring ProvisioningRequest %s: %w", cp.ProvisioningRequest.Name, err)
	}
	return nil
}

func addPatch(path string, value any) ([]byte, error) {
	return json.Marshal([]map[string]any{{"op": "add", "path": path, "value": value}})
}

func stringMapToAny(values map[string]string) map[string]any {
	if values == nil {
		return nil
	}
	out := make(map[string]any, len(values))
	for key, value := range values {
		out[key] = value
	}
	return out
}
