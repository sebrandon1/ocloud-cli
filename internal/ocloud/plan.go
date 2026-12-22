package ocloud

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
	"github.com/sebrandon1/ocloud-cli/internal/render"
)

// PlanSchema is the versioned document shape emitted by `provision plan`.
const PlanSchema = "ocloud.plan/v1"

// PlanAction is the effect of one plan entry.
type PlanAction string

const (
	// PlanCreate marks an object or field that does not exist yet.
	PlanCreate PlanAction = "create"
	// PlanChange marks a field whose value differs.
	PlanChange PlanAction = "change"
	// PlanRemove marks an object or field that would be deleted.
	PlanRemove PlanAction = "remove"
	// PlanNoop marks a plan with no changes.
	PlanNoop PlanAction = "noop"
)

// PlanEntry is one object-level or field-level change. Paths use the same
// dotted/list-index form as the existing day-2 diff.
type PlanEntry struct {
	Action   PlanAction `json:"action" yaml:"action"`
	Object   string     `json:"object" yaml:"object"`
	Path     string     `json:"path,omitempty" yaml:"path,omitempty"`
	Before   any        `json:"before,omitempty" yaml:"before,omitempty"`
	After    any        `json:"after,omitempty" yaml:"after,omitempty"`
	Reason   string     `json:"reason,omitempty" yaml:"reason,omitempty"`
	Severity string     `json:"severity,omitempty" yaml:"severity,omitempty"`
}

// Plan is a reviewable description of a provisioning mutation.
type Plan struct {
	Schema              string      `json:"schema" yaml:"schema"`
	Operation           string      `json:"operation" yaml:"operation"`
	ProvisioningRequest string      `json:"provisioningRequest,omitempty" yaml:"provisioningRequest,omitempty"`
	UpgradeMechanism    string      `json:"upgradeMechanism,omitempty" yaml:"upgradeMechanism,omitempty"`
	Entries             []PlanEntry `json:"entries" yaml:"entries"`
	Warnings            []string    `json:"warnings,omitempty" yaml:"warnings,omitempty"`
}

// HasChanges reports whether the plan contains anything other than a no-op.
func (p *Plan) HasChanges() bool {
	if p == nil {
		return false
	}
	for _, e := range p.Entries {
		if e.Action != PlanNoop {
			return true
		}
	}
	return false
}

// BuildPlan compares the live and desired ProvisioningRequest specs. A nil
// current object is a create; a nil desired object is a remove.
func BuildPlan(operation, id string, current, desired *unstructured.Unstructured) *Plan {
	p := &Plan{
		Schema:              PlanSchema,
		Operation:           operation,
		ProvisioningRequest: id,
		Entries:             []PlanEntry{},
	}
	switch {
	case current == nil && desired == nil:
		p.Entries = append(p.Entries, PlanEntry{Action: PlanNoop, Object: "ProvisioningRequest/" + id, Reason: "no changes"})
		return p
	case current == nil:
		p.Entries = append(p.Entries, PlanEntry{
			Action: PlanCreate,
			Object: planObject(desired),
			After:  redactPlanValue("", desired.Object["spec"]),
		})
		return p
	case desired == nil:
		p.Entries = append(p.Entries, PlanEntry{
			Action: PlanRemove,
			Object: planObject(current),
			Before: redactPlanValue("", current.Object["spec"]),
		})
		return p
	}

	oldValues := map[string]any{}
	newValues := map[string]any{}
	flattenPlanValues("spec", current.Object["spec"], oldValues)
	flattenPlanValues("spec", desired.Object["spec"], newValues)
	keys := make([]string, 0, len(oldValues)+len(newValues))
	seen := map[string]bool{}
	for k := range oldValues {
		seen[k] = true
		keys = append(keys, k)
	}
	for k := range newValues {
		if !seen[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	object := planObject(desired)
	for _, path := range keys {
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
			same, err := SameJSON(before, after)
			if err == nil && same {
				continue
			}
			entry.Action = PlanChange
			entry.Before = redactPlanValue(path, before)
			entry.After = redactPlanValue(path, after)
		}
		p.Entries = append(p.Entries, entry)
	}
	if len(p.Entries) == 0 {
		p.Entries = append(p.Entries, PlanEntry{Action: PlanNoop, Object: object, Reason: "no changes"})
	}
	return p
}

func planObject(u *unstructured.Unstructured) string {
	if u == nil {
		return "ProvisioningRequest"
	}
	kind := u.GetKind()
	if kind == "" {
		kind = "ProvisioningRequest"
	}
	return kind + "/" + u.GetName()
}

func flattenPlanValues(prefix string, value any, out map[string]any) {
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			flattenPlanValues(joinPath(prefix, key), child, out)
		}
	case []any:
		for i, child := range v {
			flattenPlanValues(fmt.Sprintf("%s[%d]", prefix, i), child, out)
		}
	default:
		out[prefix] = value
	}
}

// LegacyDiff renders entries in the string form the existing day-2 commands
// have always printed. Keeping this conversion beside the plan model lets the
// mutation commands share the plan engine without changing their output.
func (p *Plan) LegacyDiff() []string {
	if p == nil {
		return nil
	}
	var diff []string
	for _, e := range p.Entries {
		if e.Action == PlanNoop {
			continue
		}
		if e.Path == "" {
			switch e.Action {
			case PlanCreate:
				diff = append(diff, "+ create "+e.Object)
			case PlanRemove:
				diff = append(diff, "- remove "+e.Object)
			}
			continue
		}
		path := e.Path
		if path == "spec.templateParameters" || strings.HasPrefix(path, "spec.templateParameters.") {
			path = strings.TrimPrefix(path, "spec.")
		}
		line := ""
		switch e.Action {
		case PlanCreate:
			line = fmt.Sprintf("+ set %s: %s", path, fmt.Sprint(e.After))
		case PlanRemove:
			line = fmt.Sprintf("- remove %s (was %s)", path, fmt.Sprint(e.Before))
		case PlanChange:
			line = fmt.Sprintf("~ change %s: %s -> %s", path, fmt.Sprint(e.Before), fmt.Sprint(e.After))
		}
		if e.Reason != "" {
			line += " (" + e.Reason + ")"
		}
		diff = append(diff, line)
	}
	return diff
}

var sensitiveMarkers = []string{
	"password", "secret", "token", "credential", "privatekey", "private_key",
	"apikey", "api_key", "accesskey", "access_key", "secretkey", "secret_key",
}

func sensitivePlanPath(path string) bool {
	lower := strings.ToLower(path)
	for _, marker := range sensitiveMarkers {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// redactPlanValue keeps sensitive values out of human and structured plans.
// It redacts the leaf, not the whole object, so the surrounding change remains
// reviewable.
func redactPlanValue(path string, value any) any {
	if sensitivePlanPath(path) {
		return "<redacted>"
	}
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, child := range v {
			out[key] = redactPlanValue(joinPath(path, key), child)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, child := range v {
			out[i] = redactPlanValue(fmt.Sprintf("%s[%d]", path, i), child)
		}
		return out
	default:
		return value
	}
}

// PlanCreateProvision renders a values file into a request and compares it
// with the live object, if any. It never writes state or cluster objects.
func PlanCreateProvision(ctx context.Context, dyn dynamic.Interface, v *ProvisionValues, saved string) (id string, fresh bool, plan *Plan, err error) {
	if err := PrepareProvision(ctx, dyn, v); err != nil {
		return "", false, nil, err
	}
	id, fresh, err = ResolveUUID(ctx, dyn, v, saved)
	if err != nil {
		return "", false, nil, err
	}
	desired := ProvisionObject(id, v)
	current, err := dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, id, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		plan = BuildPlan("create", id, nil, desired)
	case err != nil:
		return id, fresh, nil, fmt.Errorf("reading ProvisioningRequest %s: %w", id, err)
	default:
		plan = BuildPlan("create", id, current, desired)
		if plan.HasChanges() {
			plan.Warnings = append(plan.Warnings,
				"create refuses an existing request with a different spec; use `ocloud provision update` for a day-2 change")
		}
	}
	if fresh {
		plan.Warnings = append(plan.Warnings,
			"no UUID was supplied or saved; create will generate and save a different request name")
	}
	return id, fresh, plan, nil
}

// PlanUpdateProvision renders the merge an update would apply and validates it
// against the request's ClusterTemplate.
func PlanUpdateProvision(ctx context.Context, dyn dynamic.Interface, id string, params map[string]any) (*Plan, error) {
	up := buildUpdatePlan(ctx, dyn, id, params, "update")
	return up.plan, up.err
}

// PlanUpgradeProvision renders a template-version move and reports the upgrade
// mechanism O-Cloud Manager will use.
func PlanUpgradeProvision(ctx context.Context, dyn dynamic.Interface, profile version.Profile, id, target string) (*Plan, error) {
	up := buildUpgradePlan(ctx, dyn, profile, id, target)
	return up.plan, up.err
}

// PlanChangeHardwareProfile renders the request change for a node group's
// hardware profile.
func PlanChangeHardwareProfile(ctx context.Context, dyn dynamic.Interface, id, group, profile string) (*Plan, error) {
	up := buildHardwareProfilePlan(ctx, dyn, id, group, profile)
	return up.plan, up.err
}

// mutationPlan is the shared rendering path for update, upgrade and
// hardware-profile mutations. patch is the complete merge-patch body; plan is
// the full rendered result used for review.
type mutationPlan struct {
	plan                *Plan
	patch               map[string]any
	expectedSpec        map[string]any
	baseResourceVersion string
	err                 error
}

func buildUpdatePlan(ctx context.Context, dyn dynamic.Interface, id string, params map[string]any, operation string) *mutationPlan {
	pr, err := dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, id, metav1.GetOptions{})
	if err != nil {
		return &mutationPlan{err: fmt.Errorf("reading ProvisioningRequest %s: %w", id, err)}
	}
	current, _, _ := unstructured.NestedMap(pr.Object, "spec", "templateParameters")
	merged := mergePatch(current, params)
	desired := pr.DeepCopy()
	// Set the map directly: values loaded from a file are JSON-normalized, but
	// callers and tests may pass Go ints, which unstructured.SetNestedMap
	// rejects before schema validation can report the problem.
	spec, _ := desired.Object["spec"].(map[string]any)
	if spec == nil {
		spec = map[string]any{}
		desired.Object["spec"] = spec
	}
	spec["templateParameters"] = merged
	plan := BuildPlan(operation, id, pr, desired)
	up := &mutationPlan{
		plan:                plan,
		patch:               map[string]any{"spec": map[string]any{"templateParameters": params}},
		expectedSpec:        nestedMap(desired.Object, "spec"),
		baseResourceVersion: pr.GetResourceVersion(),
	}
	if !plan.HasChanges() {
		return up
	}
	up.plan.Warnings = ImmutableWarnings(pr, plan.LegacyDiff())
	ct, err := FindTemplate(ctx, dyn, str(pr, "spec", "templateName"), str(pr, "spec", "templateVersion"))
	if err != nil {
		up.err = err
		return up
	}
	if err := ValidateParameters(ct, merged); err != nil {
		up.err = err
	}
	return up
}

// nestedMap reads a map without unstructured.NestedMap's JSON deep copy, which
// rejects Go ints supplied by library callers and tests.
func nestedMap(obj map[string]any, fields ...string) map[string]any {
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

func (u *mutationPlan) apply(ctx context.Context, dyn dynamic.Interface, id string, dryRun bool, checkpoint ...CheckpointOptions) ([]string, []string, string, error) {
	if u == nil || u.plan == nil {
		if u == nil {
			return nil, nil, "", fmt.Errorf("planning ProvisioningRequest %s", id)
		}
		return nil, nil, "", u.err
	}
	diff := u.plan.LegacyDiff()
	warnings := u.plan.Warnings
	if u.err != nil {
		return diff, warnings, "", u.err
	}
	if !u.plan.HasChanges() {
		return diff, warnings, "unchanged", nil
	}
	if dryRun {
		return diff, warnings, "would update", nil
	}
	if len(checkpoint) > 0 && checkpoint[0].Enabled {
		opts := checkpoint[0]
		if opts.Operation == "" {
			opts.Operation = u.plan.Operation
		}
		if u.baseResourceVersion != "" {
			live, err := dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, id, metav1.GetOptions{})
			if err != nil {
				return diff, warnings, "", fmt.Errorf("re-reading ProvisioningRequest %s before checkpoint: %w", id, err)
			}
			if live.GetResourceVersion() != u.baseResourceVersion {
				return diff, warnings, "", fmt.Errorf("ProvisioningRequest %s changed after planning; re-run the command", id)
			}
		}
		if _, _, err := CreateCheckpoint(ctx, dyn, id, opts, u.expectedSpec); err != nil {
			return diff, warnings, "", fmt.Errorf("checkpoint before %s: %w", u.plan.Operation, err)
		}
	}
	patch, err := json.Marshal(u.patch)
	if err != nil {
		return diff, warnings, "", err
	}
	if _, err := dyn.Resource(kube.GVRProvisioningRequest).Patch(ctx, id, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return diff, warnings, "", fmt.Errorf("patching ProvisioningRequest %s: %w", id, err)
	}
	return diff, warnings, "updated", nil
}

func buildUpgradePlan(ctx context.Context, dyn dynamic.Interface, profile version.Profile, id, target string) *mutationPlan {
	pr, err := dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, id, metav1.GetOptions{})
	if err != nil {
		return &mutationPlan{err: fmt.Errorf("reading ProvisioningRequest %s: %w", id, err)}
	}
	templateName := str(pr, "spec", "templateName")
	current := str(pr, "spec", "templateVersion")
	ct, err := FindTemplate(ctx, dyn, templateName, target)
	if err != nil {
		return &mutationPlan{err: err}
	}
	if !templateValidated(ct) {
		return &mutationPlan{err: fmt.Errorf("ClusterTemplate %s/%s is not validated; see `ocloud template validate %s/%s`",
			ct.GetNamespace(), ct.GetName(), ct.GetNamespace(), ct.GetName())}
	}
	if current == target {
		return &mutationPlan{plan: BuildPlan("upgrade", id, pr, pr)}
	}
	warnings, checkErr := checkUpgrade(ctx, dyn, profile, pr, ct)
	desired := pr.DeepCopy()
	_ = unstructured.SetNestedField(desired.Object, target, "spec", "templateVersion")
	plan := BuildPlan("upgrade", id, pr, desired)
	plan.Warnings = warnings
	for i := range plan.Entries {
		if plan.Entries[i].Path == "spec.templateVersion" {
			plan.Entries[i].Reason = fmt.Sprintf("ClusterTemplate %s/%s", ct.GetNamespace(), ct.GetName())
		}
	}
	plan.UpgradeMechanism = upgradeMechanism(ct, pr)
	return &mutationPlan{
		plan:                plan,
		patch:               map[string]any{"spec": map[string]any{"templateVersion": target}},
		expectedSpec:        nestedMap(desired.Object, "spec"),
		baseResourceVersion: pr.GetResourceVersion(),
		err:                 checkErr,
	}
}

func upgradeMechanism(ct, pr *unstructured.Unstructured) string {
	defaults, _, _ := unstructured.NestedMap(ct.Object, "spec", "templateDefaults", "upgradeDefaults")
	params, _, _ := unstructured.NestedMap(pr.Object, "spec", "templateParameters", "upgradeParameters")
	has := func(kind string) bool {
		_, inDefaults := defaults[kind]
		_, inParams := params[kind]
		return inDefaults || inParams
	}
	cv, ibu := has(render.UpgradeClusterVersion), has(render.UpgradeImageBased)
	switch {
	case cv && ibu:
		return ""
	case cv:
		return "ClusterVersion"
	case ibu:
		return "IBGU"
	}
	return ""
}

func buildHardwareProfilePlan(ctx context.Context, dyn dynamic.Interface, id, group, profile string) *mutationPlan {
	pr, params, changed, err := hardwareProfileParams(ctx, dyn, id, group, profile)
	if err != nil {
		return &mutationPlan{err: err}
	}
	if !changed {
		return &mutationPlan{plan: BuildPlan("hwprofile-change", id, pr, pr)}
	}
	return buildUpdatePlan(ctx, dyn, id, params, "hwprofile-change")
}

func hardwareProfileParams(ctx context.Context, dyn dynamic.Interface, id, group, profile string) (*unstructured.Unstructured, map[string]any, bool, error) {
	pr, err := dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, id, metav1.GetOptions{})
	if err != nil {
		return nil, nil, false, fmt.Errorf("reading ProvisioningRequest %s: %w", id, err)
	}
	if _, err := GetHardwareProfile(ctx, dyn, profile); err != nil {
		return nil, nil, false, err
	}
	ct, err := FindTemplate(ctx, dyn, str(pr, "spec", "templateName"), str(pr, "spec", "templateVersion"))
	if err != nil {
		return nil, nil, false, err
	}
	defaults, _, _ := unstructured.NestedSlice(ct.Object, "spec", "templateDefaults", "hwMgmtDefaults", "nodeGroupData")
	given, _, _ := unstructured.NestedSlice(pr.Object, "spec", "templateParameters", "hwMgmtParameters", "nodeGroupData")
	inDefaults, inRequest := nodeGroup(defaults, group), nodeGroup(given, group)
	if inDefaults == nil && inRequest == nil {
		return nil, nil, false, fmt.Errorf("ProvisioningRequest %s has no node group %q", id, group)
	}
	current, _ := inRequest["hwProfile"].(string)
	if current == "" {
		current, _ = inDefaults["hwProfile"].(string)
	}
	if current == profile {
		return pr, nil, false, nil
	}
	if inRequest == nil {
		inRequest = map[string]any{"name": group}
		given = append(given, inRequest)
	}
	inRequest["hwProfile"] = profile
	return pr, map[string]any{"hwMgmtParameters": map[string]any{"nodeGroupData": given}}, true, nil
}
