package ocloud

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"sort"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

// FlattenPaths renders a nested map as dotted leaf paths, for diffs.
func FlattenPaths(v any) map[string]string {
	out := map[string]string{}
	var walk func(prefix string, value any)
	walk = func(prefix string, value any) {
		switch t := value.(type) {
		case map[string]any:
			for k, child := range t {
				walk(joinPath(prefix, k), child)
			}
		case []any:
			for i, child := range t {
				walk(fmt.Sprintf("%s[%d]", prefix, i), child)
			}
		default:
			out[prefix] = fmt.Sprint(t)
		}
	}
	walk("", v)
	delete(out, "")
	return out
}

func joinPath(prefix, key string) string {
	if prefix == "" {
		return key
	}
	return prefix + "." + key
}

// DiffParameters lists the parameter changes between current and next.
func DiffParameters(current, next map[string]any) []string {
	now, want := FlattenPaths(current), FlattenPaths(next)
	keys := map[string]bool{}
	for k := range now {
		keys[k] = true
	}
	for k := range want {
		keys[k] = true
	}
	sorted := make([]string, 0, len(keys))
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	var diff []string
	for _, k := range sorted {
		old, hadOld := now[k]
		next, hasNew := want[k]
		switch {
		case hadOld && !hasNew:
			diff = append(diff, fmt.Sprintf("- remove templateParameters.%s (was %s)", k, old))
		case !hadOld && hasNew:
			diff = append(diff, fmt.Sprintf("+ set templateParameters.%s: %s", k, next))
		case old != next:
			diff = append(diff, fmt.Sprintf("~ change templateParameters.%s: %s -> %s", k, old, next))
		}
	}
	return diff
}

// ImmutableWarnings returns the changes a fulfilled request will reject.
// Once the ClusterInstance is rendered, the operator only accepts changes
// it can re-render safely; anything in the cluster instance parameters is
// treated as immutable here.
func ImmutableWarnings(pr *unstructured.Unstructured, diff []string) []string {
	if len(diff) == 0 {
		return nil
	}
	rendered := false
	for _, c := range conditionsOf(pr) {
		if c.Type == "ClusterInstanceRendered" && c.Status == "True" {
			rendered = true
		}
	}
	if !rendered {
		return nil
	}
	var warnings []string
	for _, d := range diff {
		if strings.Contains(d, "templateParameters.clusterInstanceParameters") {
			warnings = append(warnings, d+" — cluster instance parameters are fixed after install; a rejected update leaves the request unchanged")
		}
	}
	return warnings
}

// mergePatch returns what current becomes under a JSON merge patch: maps
// merge, lists and scalars replace, and a null removes the key.
func mergePatch(current, patch map[string]any) map[string]any {
	out := maps.Clone(current)
	if out == nil {
		out = map[string]any{}
	}
	for k, v := range patch {
		switch child := v.(type) {
		case nil:
			delete(out, k)
		case map[string]any:
			old, _ := out[k].(map[string]any)
			out[k] = mergePatch(old, child)
		default:
			out[k] = v
		}
	}
	return out
}

// UpdateProvision merges params into a request's templateParameters. The diff
// and the action describe the merged result, which must match the template's
// schema.
func UpdateProvision(ctx context.Context, dyn dynamic.Interface, id string, params map[string]any, dryRun bool) ([]string, []string, string, error) {
	pr, err := dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, id, metav1.GetOptions{})
	if err != nil {
		return nil, nil, "", fmt.Errorf("reading ProvisioningRequest %s: %w", id, err)
	}
	current, _, _ := unstructured.NestedMap(pr.Object, "spec", "templateParameters")
	merged := mergePatch(current, params)
	diff := DiffParameters(current, merged)
	warnings := ImmutableWarnings(pr, diff)
	if len(diff) == 0 {
		return diff, warnings, "unchanged", nil
	}
	ct, err := FindTemplate(ctx, dyn, str(pr, "spec", "templateName"), str(pr, "spec", "templateVersion"))
	if err != nil {
		return diff, warnings, "", err
	}
	if err := ValidateParameters(ct, merged); err != nil {
		return diff, warnings, "", err
	}
	if dryRun {
		return diff, warnings, "would update", nil
	}
	patch, err := json.Marshal(map[string]any{"spec": map[string]any{"templateParameters": params}})
	if err != nil {
		return diff, warnings, "", err
	}
	if _, err := dyn.Resource(kube.GVRProvisioningRequest).Patch(ctx, id, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return diff, warnings, "", fmt.Errorf("patching ProvisioningRequest %s: %w", id, err)
	}
	return diff, warnings, "updated", nil
}

// UpgradeProvision moves a request to another ClusterTemplate version. It
// refuses a target that asks for an upgrade the operator cannot run, and warns
// when moving to it upgrades nothing.
func UpgradeProvision(ctx context.Context, dyn dynamic.Interface, profile version.Profile, id, target string, dryRun bool) (diff, warnings []string, action string, err error) {
	pr, err := dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, id, metav1.GetOptions{})
	if err != nil {
		return nil, nil, "", fmt.Errorf("reading ProvisioningRequest %s: %w", id, err)
	}
	templateName := str(pr, "spec", "templateName")
	current := str(pr, "spec", "templateVersion")
	ct, err := FindTemplate(ctx, dyn, templateName, target)
	if err != nil {
		return nil, nil, "", err
	}
	if !templateValidated(ct) {
		return nil, nil, "", fmt.Errorf("ClusterTemplate %s/%s is not validated; see `ocloud template validate %s/%s`",
			ct.GetNamespace(), ct.GetName(), ct.GetNamespace(), ct.GetName())
	}
	if current == target {
		return nil, nil, "unchanged", nil
	}
	diff = []string{fmt.Sprintf("~ change spec.templateVersion: %s -> %s (ClusterTemplate %s/%s)", current, target, ct.GetNamespace(), ct.GetName())}
	warnings, err = checkUpgrade(ctx, dyn, profile, pr, ct)
	if err != nil {
		return diff, warnings, "", err
	}
	if dryRun {
		return diff, warnings, "would update", nil
	}
	patch, err := json.Marshal(map[string]any{"spec": map[string]any{"templateVersion": target}})
	if err != nil {
		return diff, warnings, "", err
	}
	if _, err := dyn.Resource(kube.GVRProvisioningRequest).Patch(ctx, id, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return diff, warnings, "", fmt.Errorf("patching ProvisioningRequest %s: %w", id, err)
	}
	return diff, warnings, "updated", nil
}

// ChangeHardwareProfile sets a node group's hardware profile on the request,
// in templateParameters.hwMgmtParameters, which is where O-Cloud Manager reads
// it: an AllocatedNode changed by hand is reverted or ignored. Other node
// groups and settings are kept.
func ChangeHardwareProfile(ctx context.Context, dyn dynamic.Interface, id, group, profile string, dryRun bool) ([]string, []string, string, error) {
	pr, err := dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, id, metav1.GetOptions{})
	if err != nil {
		return nil, nil, "", fmt.Errorf("reading ProvisioningRequest %s: %w", id, err)
	}
	if _, err := GetHardwareProfile(ctx, dyn, profile); err != nil {
		return nil, nil, "", err
	}
	ct, err := FindTemplate(ctx, dyn, str(pr, "spec", "templateName"), str(pr, "spec", "templateVersion"))
	if err != nil {
		return nil, nil, "", err
	}
	defaults, _, _ := unstructured.NestedSlice(ct.Object, "spec", "templateDefaults", "hwMgmtDefaults", "nodeGroupData")
	given, _, _ := unstructured.NestedSlice(pr.Object, "spec", "templateParameters", "hwMgmtParameters", "nodeGroupData")
	inDefaults, inRequest := nodeGroup(defaults, group), nodeGroup(given, group)
	if inDefaults == nil && inRequest == nil {
		return nil, nil, "", fmt.Errorf("ProvisioningRequest %s has no node group %q", id, group)
	}
	current, _ := inRequest["hwProfile"].(string)
	if current == "" {
		current, _ = inDefaults["hwProfile"].(string)
	}
	if current == profile {
		return nil, nil, "unchanged", nil
	}
	if inRequest == nil {
		inRequest = map[string]any{"name": group}
		given = append(given, inRequest)
	}
	inRequest["hwProfile"] = profile
	return UpdateProvision(ctx, dyn, id, map[string]any{"hwMgmtParameters": map[string]any{"nodeGroupData": given}}, dryRun)
}

// nodeGroup returns the entry of a nodeGroupData list with this name.
func nodeGroup(list []any, name string) map[string]any {
	for _, item := range list {
		if m, ok := item.(map[string]any); ok && m["name"] == name {
			return m
		}
	}
	return nil
}

const conditionHardwareConfigured = "HardwareConfigured"

// HardwareConfigured reports whether O-Cloud Manager says the request's
// hardware settings are applied.
func HardwareConfigured(pr *unstructured.Unstructured) bool {
	c := findCondition(pr, conditionHardwareConfigured)
	return c != nil && c["status"] == string(metav1.ConditionTrue)
}

// ConditionTransitions records when each condition last changed.
func ConditionTransitions(u *unstructured.Unstructured) map[string]time.Time {
	out := map[string]time.Time{}
	raw, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, r := range raw {
		m, ok := r.(map[string]any)
		if !ok {
			continue
		}
		typ, _ := m["type"].(string)
		ts, _ := m["lastTransitionTime"].(string)
		if t, err := time.Parse(time.RFC3339, ts); err == nil {
			out[typ] = t
		}
	}
	return out
}

// WaitRequest waits until O-Cloud Manager has finished with a request's
// current spec: it has seen that generation and reports it fulfilled or failed.
// done, when set, must also hold for the fulfilled request.
// Condition times cannot tell: a condition that stays True keeps its old
// lastTransitionTime.
func WaitRequest(ctx context.Context, get func(context.Context) (*unstructured.Unstructured, error), what string, done func(*unstructured.Unstructured) bool, interval, timeout time.Duration, report func(string)) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	last := ""
	var failed failures
	return poll(ctx, interval, what, func() (bool, error) {
		u, err := get(ctx)
		if err != nil {
			if failed.tolerate(ctx, err, report) {
				return false, nil
			}
			return false, err
		}
		failed.ok()
		observed, _, _ := unstructured.NestedInt64(u.Object, "status", "observedGeneration")
		phase := Phase(str(u, "status", "provisioningStatus", "provisioningPhase"))
		details := str(u, "status", "provisioningStatus", "provisioningDetails")
		seen := observed >= u.GetGeneration()
		line := "waiting for O-Cloud Manager to see the change"
		if seen {
			line = string(phase) + ": " + details
		}
		if line != last {
			report(line)
			last = line
		}
		if seen && phase == PhaseFailed {
			return false, fmt.Errorf("%s failed: %s", what, details)
		}
		return seen && phase == PhaseFulfilled && (done == nil || done(u)), nil
	})
}

// ProvisionGetter reads the request by name.
func ProvisionGetter(dyn dynamic.Interface, id string) func(context.Context) (*unstructured.Unstructured, error) {
	return func(ctx context.Context) (*unstructured.Unstructured, error) {
		return dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, id, metav1.GetOptions{})
	}
}
