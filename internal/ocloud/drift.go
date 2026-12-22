package ocloud

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/sebrandon1/go-toolbox/yamlx"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

// DriftSchema is the versioned drift report shape.
const DriftSchema = "ocloud.drift/v1"

// Drift severities. They are ordered and deterministic.
const (
	DriftInfo  = "info"
	DriftWarn  = "warn"
	DriftError = "error"
)

// DefaultHubDriftIgnored are site-local paths that are not compared unless
// the caller explicitly asks for them.
var DefaultHubDriftIgnored = []string{
	"context", "serverVersion", "inventory.ingressHost", "spokes",
}

// DriftFinding is one desired-vs-live difference.
type DriftFinding struct {
	Hub      string `json:"hub,omitempty" yaml:"hub,omitempty"`
	Object   string `json:"object" yaml:"object"`
	Path     string `json:"path" yaml:"path"`
	Desired  any    `json:"desired,omitempty" yaml:"desired,omitempty"`
	Live     any    `json:"live,omitempty" yaml:"live,omitempty"`
	Severity string `json:"severity" yaml:"severity"`
	Message  string `json:"message,omitempty" yaml:"message,omitempty"`
}

// DriftResult is one request's or hub's drift.
type DriftResult struct {
	Request          string         `json:"request,omitempty" yaml:"request,omitempty"`
	Hub              string         `json:"hub,omitempty" yaml:"hub,omitempty"`
	ResourceVersion  string         `json:"resourceVersion,omitempty" yaml:"resourceVersion,omitempty"`
	Findings         []DriftFinding `json:"findings" yaml:"findings"`
	Ignored          []string       `json:"ignored,omitempty" yaml:"ignored,omitempty"`
	Unknown          []string       `json:"unknown,omitempty" yaml:"unknown,omitempty"`
	CollectionErrors []string       `json:"collectionErrors,omitempty" yaml:"collectionErrors,omitempty"`
}

// DriftSummary counts results with drift and collection errors.
type DriftSummary struct {
	Total   int `json:"total" yaml:"total"`
	Drifted int `json:"drifted" yaml:"drifted"`
	Errors  int `json:"errors" yaml:"errors"`
}

// DriftReport is keyed by request UUID for local drift or hub name for
// cross-hub drift.
type DriftReport struct {
	Schema  string                 `json:"schema" yaml:"schema"`
	Results map[string]DriftResult `json:"results" yaml:"results"`
	Summary DriftSummary           `json:"summary" yaml:"summary"`
	FixPlan *Plan                  `json:"fixPlan,omitempty" yaml:"fixPlan,omitempty"`
}

// ExitCode maps drift to the CLI contract: 0 no drift, 2 drift, 1 collection
// or command errors.
func (r DriftReport) ExitCode() int {
	switch {
	case r.Summary.Errors > 0:
		return 1
	case r.Summary.Drifted > 0:
		return 2
	default:
		return 0
	}
}

// HasDrift reports whether the result has findings or collection errors.
func (r DriftResult) HasDrift() bool {
	return len(r.Findings) > 0 || len(r.CollectionErrors) > 0
}

// NewDriftReport builds a report and its summary.
func NewDriftReport(results map[string]DriftResult) DriftReport {
	report := DriftReport{Schema: DriftSchema, Results: results}
	for _, result := range results {
		report.Summary.Total++
		if len(result.Findings) > 0 {
			report.Summary.Drifted++
		}
		if len(result.CollectionErrors) > 0 {
			report.Summary.Errors++
		}
	}
	return report
}

// LoadDesiredRequest reads either a full ProvisioningRequest manifest or a
// pr-values.yaml and returns the desired object for id.
func LoadDesiredRequest(path, id string) (*unstructured.Unstructured, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	var probe map[string]any
	if err := yamlx.Unmarshal(raw, &probe); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	if kind, _ := probe["kind"].(string); kind == provisioningRequestKind {
		return desiredManifest(raw, id)
	}
	if _, hasSpec := probe["spec"]; hasSpec {
		if _, hasMeta := probe["metadata"]; hasMeta {
			return desiredManifest(raw, id)
		}
	}
	values, err := LoadProvisionValues(path)
	if err != nil {
		return nil, err
	}
	return ProvisionObject(id, values), nil
}

func desiredManifest(raw []byte, id string) (*unstructured.Unstructured, error) {
	jsonRaw, err := utilyaml.ToJSON(raw)
	if err != nil {
		return nil, fmt.Errorf("parsing desired manifest: %w", err)
	}
	var object map[string]any
	if err := json.Unmarshal(jsonRaw, &object); err != nil {
		return nil, fmt.Errorf("parsing desired manifest: %w", err)
	}
	if object["kind"] == nil {
		object["kind"] = provisioningRequestKind
	}
	if object["apiVersion"] == nil {
		object["apiVersion"] = kube.GVRProvisioningRequest.GroupVersion().String()
	}
	u := &unstructured.Unstructured{Object: object}
	if u.GetName() != "" && u.GetName() != id {
		return nil, fmt.Errorf("desired manifest names %s, not %s", u.GetName(), id)
	}
	u.SetName(id)
	return u, nil
}

// CollectLocalDrift compares one request with an optional desired object and
// checks its live template, hardware-profile and infrastructure references.
func CollectLocalDrift(ctx context.Context, dyn dynamic.Interface, id string, desired *unstructured.Unstructured, ignore []string) DriftResult {
	result := DriftResult{Request: id, Ignored: append([]string(nil), ignore...)}
	pr, err := dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, id, metav1.GetOptions{})
	if err != nil {
		result.CollectionErrors = append(result.CollectionErrors, fmt.Sprintf("reading ProvisioningRequest %s: %v", id, err))
		return result
	}
	result.ResourceVersion = pr.GetResourceVersion()
	if desired == nil {
		result.Unknown = append(result.Unknown, "desired file not supplied; only live consistency checks ran")
	} else {
		result.Findings = append(result.Findings, diffDesiredRequest(pr, desired, ignore)...)
	}
	result.Findings = append(result.Findings, checkTemplateDrift(ctx, dyn, pr)...)
	result.Findings = append(result.Findings, checkHardwareDrift(ctx, dyn, pr)...)
	result.Findings = append(result.Findings, checkInfraDrift(ctx, dyn, pr)...)
	result.Findings = sortDriftFindings(result.Findings)
	result.Ignored = uniqueStrings(result.Ignored)
	result.Unknown = uniqueStrings(result.Unknown)
	return result
}

func diffDesiredRequest(live, desired *unstructured.Unstructured, ignore []string) []DriftFinding {
	plan := BuildPlan("drift", live.GetName(), live, desired)
	var out []DriftFinding
	for _, entry := range plan.Entries {
		if entry.Action == PlanNoop {
			continue
		}
		if pathIgnored(entry.Path, ignore) {
			continue
		}
		finding := DriftFinding{
			Object:   entry.Object,
			Path:     entry.Path,
			Severity: driftSeverity(entry.Path),
			Message:  entry.Reason,
		}
		switch entry.Action {
		case PlanCreate:
			finding.Desired = entry.After
		case PlanRemove:
			finding.Live = entry.Before
		default:
			finding.Desired = entry.After
			finding.Live = entry.Before
		}
		out = append(out, finding)
	}
	for _, section := range []string{"labels", "annotations"} {
		out = append(out, metadataDrift(live, desired, section, ignore)...)
	}
	return out
}

func metadataDrift(live, desired *unstructured.Unstructured, section string, ignore []string) []DriftFinding {
	desiredMap := nestedStringMap(desired.Object, "metadata", section)
	if len(desiredMap) == 0 {
		return nil
	}
	liveMap := nestedStringMap(live.Object, "metadata", section)
	keys := make([]string, 0, len(desiredMap))
	for key := range desiredMap {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var out []DriftFinding
	for _, key := range keys {
		path := "metadata." + section + "." + key
		if pathIgnored(path, ignore) {
			continue
		}
		if liveMap[key] == desiredMap[key] {
			continue
		}
		out = append(out, DriftFinding{
			Object:   "ProvisioningRequest/" + live.GetName(),
			Path:     path,
			Desired:  desiredMap[key],
			Live:     liveMap[key],
			Severity: DriftInfo,
		})
	}
	return out
}

func driftSeverity(path string) string {
	switch {
	case strings.HasPrefix(path, "spec.templateParameters.clusterInstanceParameters"):
		return DriftError
	case path == "spec.templateName" || path == "spec.templateVersion":
		return DriftError
	case strings.HasPrefix(path, "metadata."):
		return DriftInfo
	default:
		return DriftWarn
	}
}

func checkTemplateDrift(ctx context.Context, dyn dynamic.Interface, pr *unstructured.Unstructured) []DriftFinding {
	name := str(pr, "spec", "templateName")
	version := str(pr, "spec", "templateVersion")
	if name == "" || version == "" {
		return nil
	}
	ct, err := FindTemplate(ctx, dyn, name, version)
	if err != nil {
		return []DriftFinding{{
			Object:   "ClusterTemplate/" + name + "." + version,
			Path:     "spec.templateName",
			Desired:  name + "." + version,
			Live:     "missing",
			Severity: DriftError,
			Message:  err.Error(),
		}}
	}
	if !templateValidated(ct) {
		return []DriftFinding{{
			Object:   "ClusterTemplate/" + ct.GetName(),
			Path:     "status.conditions",
			Desired:  "validated",
			Live:     "not validated",
			Severity: DriftWarn,
		}}
	}
	return nil
}

func checkHardwareDrift(ctx context.Context, dyn dynamic.Interface, pr *unstructured.Unstructured) []DriftFinding {
	id := pr.GetName()
	groups, _, _ := unstructured.NestedSlice(pr.Object, "spec", "templateParameters", "hwMgmtParameters", "nodeGroupData")
	var out []DriftFinding
	for i, raw := range groups {
		group, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		profile, _ := group["hwProfile"].(string)
		if profile == "" {
			continue
		}
		if _, err := GetHardwareProfile(ctx, dyn, profile); err != nil {
			out = append(out, DriftFinding{
				Object:   "HardwareProfile/" + profile,
				Path:     fmt.Sprintf("spec.templateParameters.hwMgmtParameters.nodeGroupData[%d].hwProfile", i),
				Desired:  profile,
				Live:     "missing",
				Severity: DriftError,
				Message:  err.Error(),
			})
		}
	}
	nodes, err := dyn.Resource(kube.GVRAllocatedNode).List(ctx, metav1.ListOptions{})
	if err != nil {
		return append(out, DriftFinding{
			Object:   "AllocatedNode",
			Path:     "metadata.name",
			Desired:  "list",
			Live:     "unavailable",
			Severity: DriftWarn,
			Message:  err.Error(),
		})
	}
	for i := range nodes.Items {
		node := &nodes.Items[i]
		if str(node, "spec", "nodeAllocationRequest") != id {
			continue
		}
		group := str(node, "spec", "groupName")
		specProfile := str(node, "spec", "hwProfile")
		statusProfile := str(node, "status", "hwProfile")
		if desired := groupProfile(groups, group); desired != "" && specProfile != "" && desired != specProfile {
			out = append(out, DriftFinding{
				Object:   "AllocatedNode/" + node.GetName(),
				Path:     "spec.hwProfile",
				Desired:  desired,
				Live:     specProfile,
				Severity: DriftWarn,
			})
		}
		if specProfile != "" && statusProfile != "" && specProfile != statusProfile {
			out = append(out, DriftFinding{
				Object:   "AllocatedNode/" + node.GetName(),
				Path:     "status.hwProfile",
				Desired:  specProfile,
				Live:     statusProfile,
				Severity: DriftWarn,
			})
		}
	}
	return out
}

func groupProfile(groups []any, name string) string {
	for _, raw := range groups {
		group, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if group["name"] == name {
			profile, _ := group["hwProfile"].(string)
			return profile
		}
	}
	return ""
}

func checkInfraDrift(ctx context.Context, dyn dynamic.Interface, pr *unstructured.Unstructured) []DriftFinding {
	if Phase(str(pr, "status", "provisioningStatus", "provisioningPhase")) != PhaseFulfilled {
		return nil
	}
	id := pr.GetName()
	_, err := FindByRef(ctx, dyn, kube.GVRNodeAllocationRequest, "NodeAllocationRequest", id)
	if err != nil {
		finding := DriftFinding{
			Object:   "NodeAllocationRequest/" + id,
			Path:     "metadata.name",
			Desired:  "present",
			Live:     "unavailable",
			Severity: DriftWarn,
			Message:  err.Error(),
		}
		if strings.Contains(err.Error(), "no NodeAllocationRequest") {
			finding.Live = "missing"
			finding.Severity = DriftError
		}
		return []DriftFinding{finding}
	}
	return nil
}

func nestedStringMap(obj map[string]any, fields ...string) map[string]string {
	values, _, _ := unstructured.NestedStringMap(obj, fields...)
	return values
}

func pathIgnored(path string, ignore []string) bool {
	for _, candidate := range ignore {
		if candidate == "" {
			continue
		}
		if path == candidate || strings.HasPrefix(path, candidate+".") {
			return true
		}
	}
	return false
}

func sortDriftFindings(findings []DriftFinding) []DriftFinding {
	sort.SliceStable(findings, func(i, j int) bool {
		if findings[i].Object != findings[j].Object {
			return findings[i].Object < findings[j].Object
		}
		if findings[i].Path != findings[j].Path {
			return findings[i].Path < findings[j].Path
		}
		return findings[i].Severity < findings[j].Severity
	})
	return findings
}

func uniqueStrings(values []string) []string {
	seen := map[string]bool{}
	out := values[:0]
	for _, value := range values {
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

// FixPlan builds a plan containing only the safe fix allowlist: metadata
// labels/annotations and hardware-profile references.
func FixPlan(ctx context.Context, dyn dynamic.Interface, id string, desired *unstructured.Unstructured, expectedRV string, ignore []string) (*Plan, error) {
	live, err := dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, id, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("reading ProvisioningRequest %s: %w", id, err)
	}
	if expectedRV != "" && live.GetResourceVersion() != expectedRV {
		return nil, fmt.Errorf("ProvisioningRequest %s changed after collection; re-run drift", id)
	}
	desiredFix := driftCopyUnstructured(live)
	for _, section := range []string{"labels", "annotations"} {
		desiredMap := nestedStringMap(desired.Object, "metadata", section)
		if len(desiredMap) == 0 {
			continue
		}
		merged := nestedStringMap(live.Object, "metadata", section)
		if merged == nil {
			merged = map[string]string{}
		}
		for key, value := range desiredMap {
			merged[key] = value
		}
		setNestedStringMap(desiredFix, []string{"metadata", section}, merged)
	}
	if hw, ok := driftNestedMap(desired.Object, "spec", "templateParameters")["hwMgmtParameters"]; ok {
		spec := driftNestedMap(desiredFix.Object, "spec")
		if spec == nil {
			spec = map[string]any{}
			desiredFix.Object["spec"] = spec
		}
		params := driftNestedMap(spec, "templateParameters")
		if params == nil {
			params = map[string]any{}
			spec["templateParameters"] = params
		}
		params["hwMgmtParameters"] = driftCopyValue(hw)
	}
	plan := BuildPlan("fix", id, live, desiredFix)
	for _, section := range []string{"labels", "annotations"} {
		plan.Entries = append(plan.Entries, metadataPlanEntries(live, desiredFix, section, ignore)...)
	}
	plan.Entries = driftDropNoopEntries(plan.Entries)
	return plan, nil
}

func setNestedStringMap(u *unstructured.Unstructured, fields []string, values map[string]string) {
	current := u.Object
	for _, field := range fields[:len(fields)-1] {
		next, _ := current[field].(map[string]any)
		if next == nil {
			next = map[string]any{}
			current[field] = next
		}
		current = next
	}
	current[fields[len(fields)-1]] = driftStringMapToAny(values)
}

func metadataPlanEntries(live, desired *unstructured.Unstructured, section string, ignore []string) []PlanEntry {
	desiredMap := nestedStringMap(desired.Object, "metadata", section)
	liveMap := nestedStringMap(live.Object, "metadata", section)
	keys := make([]string, 0, len(desiredMap))
	for key := range desiredMap {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var out []PlanEntry
	for _, key := range keys {
		path := "metadata." + section + "." + key
		if pathIgnored(path, ignore) || liveMap[key] == desiredMap[key] {
			continue
		}
		out = append(out, PlanEntry{
			Action: PlanChange,
			Object: "ProvisioningRequest/" + live.GetName(),
			Path:   path,
			Before: liveMap[key],
			After:  desiredMap[key],
		})
	}
	return out
}

// ApplyFixPlan applies the allowlisted fix after re-checking the resource
// version captured during collection.
func ApplyFixPlan(ctx context.Context, dyn dynamic.Interface, id string, desired *unstructured.Unstructured, expectedRV string, ignore []string, confirm bool) (*Plan, error) {
	plan, err := FixPlan(ctx, dyn, id, desired, expectedRV, ignore)
	if err != nil {
		return nil, err
	}
	if !plan.HasChanges() {
		return plan, nil
	}
	if !confirm {
		return plan, fmt.Errorf("refusing to fix drift without --confirm (or use --dry-run)")
	}
	live, err := dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, id, metav1.GetOptions{})
	if err != nil {
		return plan, fmt.Errorf("re-reading ProvisioningRequest %s: %w", id, err)
	}
	if expectedRV != "" && live.GetResourceVersion() != expectedRV {
		return plan, fmt.Errorf("ProvisioningRequest %s changed after collection; re-run drift", id)
	}
	patch := map[string]any{}
	if metadata := fixMetadataPatch(desired, live); len(metadata) > 0 {
		patch["metadata"] = metadata
	}
	if hw, ok := driftNestedMap(desired.Object, "spec", "templateParameters")["hwMgmtParameters"]; ok {
		patch["spec"] = map[string]any{
			"templateParameters": map[string]any{"hwMgmtParameters": hw},
		}
	}
	if len(patch) == 0 {
		return plan, nil
	}
	body, err := json.Marshal(patch)
	if err != nil {
		return plan, err
	}
	if _, err := dyn.Resource(kube.GVRProvisioningRequest).Patch(ctx, id, types.MergePatchType, body, metav1.PatchOptions{}); err != nil {
		return plan, fmt.Errorf("applying drift fixes to ProvisioningRequest %s: %w", id, err)
	}
	return plan, nil
}

func fixMetadataPatch(desired, live *unstructured.Unstructured) map[string]any {
	out := map[string]any{}
	for _, section := range []string{"labels", "annotations"} {
		desiredMap := nestedStringMap(desired.Object, "metadata", section)
		if len(desiredMap) == 0 {
			continue
		}
		liveMap := nestedStringMap(live.Object, "metadata", section)
		changes := map[string]any{}
		for key, value := range desiredMap {
			if liveMap[key] != value {
				changes[key] = value
			}
		}
		if len(changes) > 0 {
			out[section] = changes
		}
	}
	return out
}

// CollectHubSnapshot returns normalized, comparable hub state.
func CollectHubSnapshot(ctx context.Context, clients *kube.Clients) (map[string]string, error) {
	serverVersion, err := clients.ServerVersion()
	if err != nil {
		return nil, err
	}
	ocm, _ := DetectOCM(ctx, clients.Dyn)
	acm, _ := findCSV(ctx, clients.Dyn, acmSpec)
	mce, _ := findCSV(ctx, clients.Dyn, mceSpec)
	values := map[string]string{
		"context":           clients.Context,
		"serverVersion":     serverVersion,
		"ocm.version":       ocm.Version,
		"acm.version":       acm.Version,
		"mce.version":       mce.Version,
		"inventory.present": "false",
		"spokes":            "unknown",
	}
	if inventory, err := FindInventory(ctx, clients.Dyn, DefaultOCMNamespace, ""); err == nil {
		report := ReportInventory(inventory)
		values["inventory.present"] = "true"
		values["inventory.ready"] = fmt.Sprint(report.Ready)
		values["inventory.reason"] = report.Reason
		values["inventory.ingressHost"] = report.IngressHost
		values["inventory.cloudID"] = report.CloudID
		values["inventory.smo.url"] = report.SMOURL
		values["inventory.oauth.url"] = report.OAuthURL
	}
	if spokes, err := ListSpokes(ctx, clients); err == nil {
		values["spokes"] = fmt.Sprint(len(spokes))
	}
	return values, nil
}

// CompareHubSnapshots compares each target against a named baseline.
func CompareHubSnapshots(baseline string, baselineValues map[string]string, targets map[string]map[string]string, ignore []string) DriftReport {
	ignored := uniqueStrings(append(append([]string(nil), DefaultHubDriftIgnored...), ignore...))
	results := map[string]DriftResult{
		baseline: {Hub: baseline, Ignored: ignored},
	}
	names := make([]string, 0, len(targets))
	for name := range targets {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		values := targets[name]
		result := DriftResult{Hub: name, Ignored: ignored}
		keys := map[string]bool{}
		for key := range baselineValues {
			keys[key] = true
		}
		for key := range values {
			keys[key] = true
		}
		sorted := make([]string, 0, len(keys))
		for key := range keys {
			sorted = append(sorted, key)
		}
		sort.Strings(sorted)
		for _, key := range sorted {
			if pathIgnored(key, ignored) {
				continue
			}
			base, inBase := baselineValues[key]
			target, inTarget := values[key]
			if inBase && inTarget && base == target {
				continue
			}
			finding := DriftFinding{
				Hub:      name,
				Object:   "Hub/" + name,
				Path:     key,
				Severity: hubDriftSeverity(key),
			}
			if inBase {
				finding.Desired = base
			} else {
				finding.Desired = "<missing>"
			}
			if inTarget {
				finding.Live = target
			} else {
				finding.Live = "<missing>"
			}
			result.Findings = append(result.Findings, finding)
		}
		result.Findings = sortDriftFindings(result.Findings)
		results[name] = result
	}
	return NewDriftReport(results)
}

func hubDriftSeverity(path string) string {
	switch path {
	case "ocm.version", "acm.version", "mce.version", "inventory.present", "inventory.ready", "inventory.smo.url":
		return DriftError
	default:
		return DriftWarn
	}
}

// SortedResultKeys returns deterministic result keys.
func (r DriftReport) SortedResultKeys() []string {
	keys := make([]string, 0, len(r.Results))
	for key := range r.Results {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func driftCopyUnstructured(u *unstructured.Unstructured) *unstructured.Unstructured {
	if u == nil {
		return nil
	}
	return &unstructured.Unstructured{Object: driftCopyMap(u.Object)}
}

func driftCopyMap(value map[string]any) map[string]any {
	if value == nil {
		return nil
	}
	out := make(map[string]any, len(value))
	for key, child := range value {
		out[key] = driftCopyValue(child)
	}
	return out
}

func driftCopyValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return driftCopyMap(typed)
	case []any:
		out := make([]any, len(typed))
		for i, child := range typed {
			out[i] = driftCopyValue(child)
		}
		return out
	default:
		return value
	}
}

func driftNestedMap(obj map[string]any, fields ...string) map[string]any {
	var current any = obj
	for _, field := range fields {
		m, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = m[field]
	}
	m, _ := current.(map[string]any)
	return m
}

func driftDropNoopEntries(entries []PlanEntry) []PlanEntry {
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

func driftStringMapToAny(values map[string]string) map[string]any {
	if values == nil {
		return nil
	}
	out := make(map[string]any, len(values))
	for key, value := range values {
		out[key] = value
	}
	return out
}
