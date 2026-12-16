package ocloud

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/sebrandon1/go-toolbox/yamlx"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

// Phase is a ProvisioningRequest's status.provisioningStatus.provisioningPhase.
type Phase string

// Provisioning phases, as defined by O-Cloud Manager.
const (
	PhasePending     Phase = "pending"
	PhaseProgressing Phase = "progressing"
	PhaseFulfilled   Phase = "fulfilled"
	PhaseFailed      Phase = "failed"
	PhaseDeleting    Phase = "deleting"
)

const provisioningRequestKind = "ProvisioningRequest"

// ProvisionValues is a pr-values.yaml file.
type ProvisionValues struct {
	// UUID is the ProvisioningRequest name. Leave it empty to reuse the
	// UUID of an existing request for the same cluster, or a saved one.
	UUID               string         `yaml:"uuid,omitempty"`
	Name               string         `yaml:"name"`
	Description        string         `yaml:"description,omitempty"`
	TemplateName       string         `yaml:"templateName"`
	TemplateVersion    string         `yaml:"templateVersion"`
	TemplateParameters map[string]any `yaml:"templateParameters"`
}

// LoadProvisionValues reads and checks a pr-values.yaml.
func LoadProvisionValues(path string) (*ProvisionValues, error) {
	var v ProvisionValues
	if err := yamlx.LoadFile(path, &v); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	switch {
	case v.Name == "":
		return nil, fmt.Errorf("%s: name (the cluster name) is required", path)
	case v.TemplateName == "" || v.TemplateVersion == "":
		return nil, fmt.Errorf("%s: templateName and templateVersion are required", path)
	case len(v.TemplateParameters) == 0:
		return nil, fmt.Errorf("%s: templateParameters is required", path)
	}
	params, err := roundTrip(v.TemplateParameters)
	if err != nil {
		return nil, fmt.Errorf("%s: templateParameters: %w", path, err)
	}
	v.TemplateParameters, _ = params.(map[string]any)
	if v.UUID != "" {
		if _, err := uuid.Parse(v.UUID); err != nil {
			return nil, fmt.Errorf("%s: uuid %q is not a UUID", path, v.UUID)
		}
	}
	return &v, nil
}

// roundTrip passes v through JSON, giving values the types the API server
// uses (int64, float64), so YAML-decoded data can go into an unstructured
// object and compares equal to what the hub returns.
func roundTrip(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	// Valid JSON just produced by Marshal always unmarshals.
	_ = utiljson.Unmarshal(b, &out)
	return out, nil
}

// newUUID makes ProvisioningRequest names; tests replace it.
var newUUID = uuid.NewString

// ResolveUUID picks the ProvisioningRequest name for v. In order: the uuid
// in the values file, the request already on the hub for the same cluster,
// the UUID saved from an earlier run, or a new one (fresh is true).
func ResolveUUID(ctx context.Context, dyn dynamic.Interface, v *ProvisionValues, saved string) (id string, fresh bool, err error) {
	list, err := dyn.Resource(kube.GVRProvisioningRequest).List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", false, fmt.Errorf("listing ProvisioningRequests: %w", err)
	}
	var existing string
	for i := range list.Items {
		if str(&list.Items[i], "spec", "name") == v.Name {
			existing = list.Items[i].GetName()
		}
	}
	switch {
	case v.UUID != "" && existing != "" && existing != v.UUID:
		return "", false, fmt.Errorf("cluster %s already belongs to ProvisioningRequest %s, not %s", v.Name, existing, v.UUID)
	case v.UUID != "":
		return v.UUID, false, nil
	case existing != "":
		return existing, false, nil
	case saved != "":
		return saved, false, nil
	}
	return newUUID(), true, nil
}

// templateRefSeparator splits a scoped ClusterTemplate reference,
// namespace~name. O-Cloud Manager builds with the OCPBUGS-156492 fix require
// that form in spec.templateName; older ones take the plain name.
const templateRefSeparator = "~"

// SplitTemplateRef splits a namespace~name reference. A plain name has no
// namespace.
func SplitTemplateRef(ref string) (namespace, name string) {
	if ns, n, ok := strings.Cut(ref, templateRefSeparator); ok {
		return ns, n
	}
	return "", ref
}

// provisioningRequestCRD is the CRD whose templateName validation shows which
// reference form the hub takes.
const provisioningRequestCRD = "provisioningrequests.clcm.openshift.io"

// ScopedTemplateRefs reports whether the hub requires spec.templateName in
// namespace~name form. It reads the ProvisioningRequest CRD: such hubs
// validate templateName with a rule that matches on "~". Reading the schema
// works the same on every release the fix was backported to.
func ScopedTemplateRefs(ctx context.Context, dyn dynamic.Interface) (bool, error) {
	crd, err := dyn.Resource(kube.GVRCRD).Get(ctx, provisioningRequestCRD, metav1.GetOptions{})
	if err != nil {
		return false, fmt.Errorf("reading CRD %s: %w", provisioningRequestCRD, err)
	}
	versions, _, _ := unstructured.NestedSlice(crd.Object, "spec", "versions")
	for _, raw := range versions {
		v, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		rules, _, _ := unstructured.NestedSlice(v, "schema", "openAPIV3Schema", "properties", "spec",
			"properties", "templateName", "x-kubernetes-validations")
		for _, r := range rules {
			if rule, ok := r.(map[string]any); ok {
				if expr, _ := rule["rule"].(string); strings.Contains(expr, templateRefSeparator) {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

// TemplateRef is how a request on this hub refers to ct: namespace~name when
// scoped, else the plain name.
func TemplateRef(ct *unstructured.Unstructured, scoped bool) string {
	name := str(ct, "spec", "name")
	if scoped {
		return ct.GetNamespace() + templateRefSeparator + name
	}
	return name
}

// FindTemplate finds the ClusterTemplate a request refers to. name is the
// plain name, searched in every namespace, or namespace~name.
func FindTemplate(ctx context.Context, dyn dynamic.Interface, name, version string) (*unstructured.Unstructured, error) {
	list, err := dyn.Resource(kube.GVRClusterTemplate).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing ClusterTemplates: %w", err)
	}
	namespace, base := SplitTemplateRef(name)
	for i := range list.Items {
		ct := &list.Items[i]
		if (namespace == "" || ct.GetNamespace() == namespace) &&
			str(ct, "spec", "name") == base && str(ct, "spec", "version") == version {
			return &list.Items[i], nil
		}
	}
	return nil, fmt.Errorf("no ClusterTemplate %s version %s on the hub", name, version)
}

// schemaURL names the schema in validation errors.
const schemaURL = "urn:ocloud:templateParameterSchema"

// ValidateParameters checks templateParameters against the template's
// templateParameterSchema, as O-Cloud Manager will.
func ValidateParameters(ct *unstructured.Unstructured, params map[string]any) error {
	schemaDoc, ok, _ := unstructured.NestedFieldNoCopy(ct.Object, "spec", "templateParameterSchema")
	if !ok {
		return fmt.Errorf("ClusterTemplate %s/%s has no templateParameterSchema", ct.GetNamespace(), ct.GetName())
	}
	schema, err := jsonDoc(schemaDoc)
	if err != nil {
		return fmt.Errorf("reading templateParameterSchema: %w", err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(schemaURL, schema); err != nil {
		return fmt.Errorf("loading templateParameterSchema: %w", err)
	}
	compiled, err := c.Compile(schemaURL)
	if err != nil {
		return fmt.Errorf("compiling templateParameterSchema: %w", err)
	}
	inst, err := jsonDoc(params)
	if err != nil {
		return fmt.Errorf("reading templateParameters: %w", err)
	}
	if err := compiled.Validate(inst); err != nil {
		return fmt.Errorf("templateParameters do not match the template schema: %w", err)
	}
	return nil
}

// jsonDoc round-trips v through JSON so numbers have the types the schema
// library expects.
func jsonDoc(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return jsonschema.UnmarshalJSON(bytes.NewReader(b))
}

// ProvisionObject builds the ProvisioningRequest for v.
func ProvisionObject(id string, v *ProvisionValues) *unstructured.Unstructured {
	spec := map[string]any{
		"name":               v.Name,
		"templateName":       v.TemplateName,
		"templateVersion":    v.TemplateVersion,
		"templateParameters": v.TemplateParameters,
	}
	if v.Description != "" {
		spec["description"] = v.Description
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": kube.GVRProvisioningRequest.GroupVersion().String(),
		"kind":       provisioningRequestKind,
		"metadata":   map[string]any{"name": id},
		"spec":       spec,
	}}
}

// ApplyProvision creates the ProvisioningRequest. An existing request with
// the same spec is left alone; one with a different spec is refused, since
// editing a request in flight changes what the cluster becomes.
func ApplyProvision(ctx context.Context, dyn dynamic.Interface, obj *unstructured.Unstructured, dryRun bool) (Result, error) {
	res := Result{Kind: provisioningRequestKind, Name: obj.GetName()}
	client := dyn.Resource(kube.GVRProvisioningRequest)
	existing, err := client.Get(ctx, obj.GetName(), metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		if dryRun {
			res.Action = "would create"
			return res, nil
		}
		if _, err := client.Create(ctx, obj, metav1.CreateOptions{}); err != nil {
			return res, fmt.Errorf("creating ProvisioningRequest %s: %w", obj.GetName(), err)
		}
		res.Action = "created"
		return res, nil
	case err != nil:
		return res, fmt.Errorf("reading ProvisioningRequest %s: %w", obj.GetName(), err)
	}
	same, err := SameJSON(existing.Object["spec"], obj.Object["spec"])
	if err != nil {
		return res, err
	}
	if !same {
		return res, fmt.Errorf("ProvisioningRequest %s already exists with a different spec; editing a request is not supported yet", obj.GetName())
	}
	res.Action = "unchanged"
	return res, nil
}

// SameJSON compares two values by their JSON encoding, so int64 from the
// API server equals float64 from a YAML file.
func SameJSON(a, b any) (bool, error) {
	ja, err := roundTrip(a)
	if err != nil {
		return false, err
	}
	jb, err := roundTrip(b)
	if err != nil {
		return false, err
	}
	return reflect.DeepEqual(ja, jb), nil
}

// ProvisionSummary is a row of `provision list`.
type ProvisionSummary struct {
	UUID     string `json:"uuid" yaml:"uuid"`
	Cluster  string `json:"cluster" yaml:"cluster"`
	Template string `json:"template" yaml:"template"`
	Phase    Phase  `json:"phase" yaml:"phase"`
	Details  string `json:"details,omitempty" yaml:"details,omitempty"`
	Updated  string `json:"updated,omitempty" yaml:"updated,omitempty"`
}

// ListProvisions lists ProvisioningRequests, by cluster name.
func ListProvisions(ctx context.Context, dyn dynamic.Interface) ([]ProvisionSummary, error) {
	list, err := dyn.Resource(kube.GVRProvisioningRequest).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing ProvisioningRequests: %w", err)
	}
	out := make([]ProvisionSummary, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, summarize(&list.Items[i]))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Cluster < out[j].Cluster })
	return out, nil
}

func summarize(pr *unstructured.Unstructured) ProvisionSummary {
	return ProvisionSummary{
		UUID:     pr.GetName(),
		Cluster:  str(pr, "spec", "name"),
		Template: str(pr, "spec", "templateName") + "." + str(pr, "spec", "templateVersion"),
		Phase:    Phase(str(pr, "status", "provisioningStatus", "provisioningPhase")),
		Details:  str(pr, "status", "provisioningStatus", "provisioningDetails"),
		Updated:  str(pr, "status", "provisioningStatus", "updateTime"),
	}
}

// str reads a string field, or "" when it is absent or not a string.
func str(u *unstructured.Unstructured, fields ...string) string {
	s, _, _ := unstructured.NestedString(u.Object, fields...)
	return s
}

// PrepareProvision finds the request's ClusterTemplate, requires that O-Cloud
// Manager has validated it, and checks the parameters against its schema.
// It then rewrites v.TemplateName in the form the hub takes (namespace~name
// or the plain name), so one values file works on both. When the CRD cannot
// be read, the name is left as written.
func PrepareProvision(ctx context.Context, dyn dynamic.Interface, v *ProvisionValues) error {
	ct, err := FindTemplate(ctx, dyn, v.TemplateName, v.TemplateVersion)
	if err != nil {
		return err
	}
	if !templateValidated(ct) {
		return fmt.Errorf("ClusterTemplate %s/%s is not validated; see `ocloud template validate %s/%s`",
			ct.GetNamespace(), ct.GetName(), ct.GetNamespace(), ct.GetName())
	}
	if err := ValidateParameters(ct, v.TemplateParameters); err != nil {
		return err
	}
	if scoped, err := ScopedTemplateRefs(ctx, dyn); err == nil {
		v.TemplateName = TemplateRef(ct, scoped)
	}
	return nil
}

// SNODNSPreflight warns when a single-node template's DNS is written for a
// multi-node install. An SNO serves the API and the console from its own
// address, so api and the console name on different addresses means the hub
// cannot import the cluster unless the node carries those addresses before
// install. It never fails a create: the names may resolve only after the
// cluster exists, and a wrong record is cheaper to fix once it is seen.
func SNODNSPreflight(ctx context.Context, c *kube.Clients, v *ProvisionValues) []string {
	ct, err := FindTemplate(ctx, c.Dyn, v.TemplateName, v.TemplateVersion)
	if err != nil {
		return nil
	}
	defaults, check := readDefaults(ctx, c, ct)
	if check.Status == CheckFail {
		return nil
	}
	if clusterType, _, _ := unstructured.NestedString(defaults, "clusterType"); clusterType != "SNO" {
		return nil
	}
	baseDomain, _, _ := unstructured.NestedString(defaults, "baseDomain")
	cluster, _, _ := unstructured.NestedString(v.TemplateParameters, "clusterInstanceParameters", "clusterName")
	if cluster == "" {
		cluster, _, _ = unstructured.NestedString(v.TemplateParameters, "nodeClusterName")
	}
	if cluster == "" || baseDomain == "" {
		return nil
	}

	names := ClusterNames(cluster, baseDomain)
	api, apiErr := LookupHost(names[0])
	console, consoleErr := LookupHost(names[2])
	if apiErr != nil && consoleErr != nil {
		// No DNS for this cluster yet: there is nothing to judge.
		return nil
	}
	var warnings []string
	if apiErr != nil {
		warnings = append(warnings, fmt.Sprintf("%s does not resolve: %v", names[0], apiErr))
	}
	if consoleErr != nil {
		warnings = append(warnings, fmt.Sprintf("%s does not resolve: %v", names[2], consoleErr))
	}
	// A template that ships extra manifests is already adding the addresses on
	// the node at day 0, so the multi-node shape is handled.
	if refs, _, _ := unstructured.NestedSlice(defaults, "extraManifestsRefs"); len(refs) > 0 {
		return warnings
	}
	if apiErr == nil && consoleErr == nil && !sameAddresses(api, console) {
		warnings = append(warnings, fmt.Sprintf(
			"api resolves to %s but the console to %s, the multi-node shape; this is a single-node template, so the hub cannot import the cluster unless the node carries both addresses: render them with `ocloud template scaffold --from-dns`, or add them with `ocloud lab extra-ips`",
			strings.Join(sortedCopy(api), ", "), strings.Join(sortedCopy(console), ", ")))
	}
	return warnings
}

// sameAddresses compares two DNS answers irrespective of order.
func sameAddresses(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	return slices.Equal(sortedCopy(a), sortedCopy(b))
}

func sortedCopy(items []string) []string {
	out := append([]string(nil), items...)
	sort.Strings(out)
	return out
}
