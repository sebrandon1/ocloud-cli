package ocloud

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

const (
	prUUID    = "11111111-2222-3333-4444-555555555555"
	otherUUID = "99999999-2222-3333-4444-555555555555"
)

// provisionTemplate is a ClusterTemplate whose schema needs nodeClusterName
// (a string) and replicas (an integer).
func provisionTemplate(validated string) *unstructured.Unstructured {
	ct := clusterTemplate(validated, nil)
	_ = unstructured.SetNestedField(ct.Object, map[string]any{
		"type":     "object",
		"required": []any{"nodeClusterName"},
		"properties": map[string]any{
			"nodeClusterName": map[string]any{"type": "string"},
			"replicas":        map[string]any{"type": "integer", "maximum": int64(3)},
		},
	}, "spec", "templateParameterSchema")
	return ct
}

func provisionValues() *ProvisionValues {
	return &ProvisionValues{
		Name: "example", TemplateName: "example", TemplateVersion: "v1",
		TemplateParameters: map[string]any{"nodeClusterName": "example", "replicas": int64(1)},
	}
}

// provisioningRequest is a request for cluster "example" in the given phase.
func provisioningRequest(id string, phase Phase) *unstructured.Unstructured {
	obj := ProvisionObject(id, provisionValues())
	obj.Object["status"] = map[string]any{
		"provisioningStatus": map[string]any{
			"provisioningPhase": string(phase), "provisioningDetails": "details " + string(phase),
			"updateTime": "2026-01-01T00:00:00Z",
		},
	}
	return obj
}

func writeFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadProvisionValues(t *testing.T) {
	v, err := LoadProvisionValues(writeFile(t, `name: example
uuid: `+prUUID+`
templateName: example
templateVersion: v1
templateParameters:
  replicas: 1
  ratio: 0.5
  nested: {list: [1, two]}
`))
	if err != nil {
		t.Fatal(err)
	}
	if v.UUID != prUUID || v.TemplateParameters["replicas"] != int64(1) || v.TemplateParameters["ratio"] != 0.5 {
		t.Errorf("values = %+v", v)
	}
	// The normalized parameters go into an unstructured object without panicking.
	_ = ProvisionObject(v.UUID, v).DeepCopy()

	for name, body := range map[string]string{
		"no name":     "templateName: a\ntemplateVersion: b\ntemplateParameters: {a: 1}\n",
		"no template": "name: a\ntemplateParameters: {a: 1}\n",
		"no params":   "name: a\ntemplateName: a\ntemplateVersion: b\n",
		"bad uuid":    "name: a\nuuid: nope\ntemplateName: a\ntemplateVersion: b\ntemplateParameters: {a: 1}\n",
		"not yaml":    "name: [",
	} {
		if _, err := LoadProvisionValues(writeFile(t, body)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	if _, err := LoadProvisionValues(filepath.Join(t.TempDir(), "absent.yaml")); err == nil {
		t.Error("absent: expected an error")
	}
}

func TestRoundTripUnsupported(t *testing.T) {
	if _, err := roundTrip(map[string]any{"f": func() {}}); err == nil {
		t.Error("expected an error")
	}
}

func TestResolveUUID(t *testing.T) {
	ctx := context.Background()
	prev := newUUID
	newUUID = func() string { return "generated" }
	t.Cleanup(func() { newUUID = prev })

	empty := kubetest.Clients(nil).Dyn
	onHub := kubetest.Clients(nil, provisioningRequest(prUUID, PhaseFulfilled)).Dyn
	withUUID := func(id string) *ProvisionValues { v := provisionValues(); v.UUID = id; return v }

	check := func(name string, got string, fresh bool, err error, want string, wantFresh bool) {
		t.Helper()
		if err != nil || got != want || fresh != wantFresh {
			t.Errorf("%s: got %q fresh=%v err=%v, want %q fresh=%v", name, got, fresh, err, want, wantFresh)
		}
	}
	id, fresh, err := ResolveUUID(ctx, empty, withUUID(prUUID), "saved")
	check("values uuid", id, fresh, err, prUUID, false)
	id, fresh, err = ResolveUUID(ctx, onHub, provisionValues(), "saved")
	check("on hub", id, fresh, err, prUUID, false)
	id, fresh, err = ResolveUUID(ctx, empty, provisionValues(), "saved")
	check("saved", id, fresh, err, "saved", false)
	id, fresh, err = ResolveUUID(ctx, empty, provisionValues(), "")
	check("new", id, fresh, err, "generated", true)

	if _, _, err := ResolveUUID(ctx, onHub, withUUID(otherUUID), ""); err == nil || !strings.Contains(err.Error(), "already belongs") {
		t.Errorf("conflict: %v", err)
	}
	if _, _, err := ResolveUUID(ctx, failingList(t, "provisioningrequests"), provisionValues(), ""); err == nil {
		t.Error("list error: expected an error")
	}
}

// failingList is a hub whose lists of resource fail.
func failingList(t *testing.T, resource string, objs ...runtime.Object) *dynfake.FakeDynamicClient {
	t.Helper()
	d, ok := kubetest.Clients(nil, objs...).Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("list", resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewInternalError(errors.New("boom"))
	})
	return d
}

func TestPrepareProvision(t *testing.T) {
	ctx := context.Background()
	hub := kubetest.Clients(nil, provisionTemplate("True")).Dyn
	if err := PrepareProvision(ctx, hub, provisionValues()); err != nil {
		t.Errorf("valid: %v", err)
	}

	bad := provisionValues()
	bad.TemplateParameters = map[string]any{"replicas": int64(5)}
	err := PrepareProvision(ctx, hub, bad)
	if err == nil || !strings.Contains(err.Error(), "nodeClusterName") || !strings.Contains(err.Error(), "maximum") {
		t.Errorf("invalid params: %v", err)
	}

	missing := provisionValues()
	missing.TemplateVersion = "v9"
	if err := PrepareProvision(ctx, hub, missing); err == nil || !strings.Contains(err.Error(), "no ClusterTemplate") {
		t.Errorf("missing template: %v", err)
	}
	if err := PrepareProvision(ctx, kubetest.Clients(nil, provisionTemplate("False")).Dyn, provisionValues()); err == nil ||
		!strings.Contains(err.Error(), "not validated") {
		t.Errorf("unvalidated: %v", err)
	}
	if err := PrepareProvision(ctx, failingList(t, "clustertemplates"), provisionValues()); err == nil {
		t.Error("list error: expected an error")
	}
}

func TestValidateParametersSchemaProblems(t *testing.T) {
	noSchema := clusterTemplate("True", nil)
	unstructured.RemoveNestedField(noSchema.Object, "spec", "templateParameterSchema")
	if err := ValidateParameters(noSchema, nil); err == nil || !strings.Contains(err.Error(), "no templateParameterSchema") {
		t.Errorf("no schema: %v", err)
	}
	badSchema := clusterTemplate("True", nil)
	_ = unstructured.SetNestedField(badSchema.Object, "not-a-type", "spec", "templateParameterSchema", "type")
	if err := ValidateParameters(badSchema, map[string]any{}); err == nil || !strings.Contains(err.Error(), "compiling") {
		t.Errorf("bad schema: %v", err)
	}
	unmarshalable := clusterTemplate("True", nil)
	_ = unstructured.SetNestedField(unmarshalable.Object, map[string]any{"type": "object"}, "spec", "templateParameterSchema")
	if err := ValidateParameters(unmarshalable, map[string]any{"f": func() {}}); err == nil || !strings.Contains(err.Error(), "reading templateParameters") {
		t.Errorf("bad params: %v", err)
	}
	unmarshalable.Object["spec"].(map[string]any)["templateParameterSchema"] = map[string]any{"f": func() {}}
	if err := ValidateParameters(unmarshalable, nil); err == nil || !strings.Contains(err.Error(), "reading templateParameterSchema") {
		t.Errorf("bad schema doc: %v", err)
	}
}

func TestApplyProvision(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil)
	obj := ProvisionObject(prUUID, provisionValues())

	if res, err := ApplyProvision(ctx, c.Dyn, obj, true); err != nil || res.Action != "would create" {
		t.Errorf("dry run: %+v, %v", res, err)
	}
	if res, err := ApplyProvision(ctx, c.Dyn, obj, false); err != nil || res.Action != "created" {
		t.Errorf("create: %+v, %v", res, err)
	}
	// The same spec with a float64 number (as from YAML) is unchanged.
	again := ProvisionObject(prUUID, provisionValues())
	_ = unstructured.SetNestedField(again.Object, float64(1), "spec", "templateParameters", "replicas")
	if res, err := ApplyProvision(ctx, c.Dyn, again, false); err != nil || res.Action != "unchanged" {
		t.Errorf("unchanged: %+v, %v", res, err)
	}
	changed := provisionValues()
	changed.Description = "new"
	if _, err := ApplyProvision(ctx, c.Dyn, ProvisionObject(prUUID, changed), false); err == nil || !strings.Contains(err.Error(), "different spec") {
		t.Errorf("changed: %v", err)
	}
	// A dry run reports the conflict too, rather than "would create".
	if _, err := ApplyProvision(ctx, c.Dyn, ProvisionObject(prUUID, changed), true); err == nil || !strings.Contains(err.Error(), "different spec") {
		t.Errorf("changed, dry run: %v", err)
	}

	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("create", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewBadRequest("webhook says no")
	})
	if _, err := ApplyProvision(ctx, c.Dyn, ProvisionObject(otherUUID, provisionValues()), false); err == nil || !strings.Contains(err.Error(), "webhook says no") {
		t.Errorf("create error: %v", err)
	}
	d.PrependReactor("get", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(kube.GVRProvisioningRequest.GroupResource(), prUUID, errors.New("no"))
	})
	if _, err := ApplyProvision(ctx, c.Dyn, obj, false); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Errorf("get error: %v", err)
	}
	bad := ProvisionObject(prUUID, provisionValues())
	bad.Object["spec"] = map[string]any{"f": func() {}}
	if _, err := sameJSON(bad.Object["spec"], nil); err == nil {
		t.Error("sameJSON a: expected an error")
	}
	if _, err := sameJSON(nil, bad.Object["spec"]); err == nil {
		t.Error("sameJSON b: expected an error")
	}
}

func TestApplyProvisionCompareError(t *testing.T) {
	c := kubetest.Clients(nil, ProvisionObject(prUUID, provisionValues()))
	bad := ProvisionObject(prUUID, provisionValues())
	bad.Object["spec"] = map[string]any{"f": func() {}}
	if _, err := ApplyProvision(context.Background(), c.Dyn, bad, false); err == nil {
		t.Error("expected an error")
	}
}

func TestListProvisions(t *testing.T) {
	b := provisioningRequest(otherUUID, PhaseProgressing)
	_ = unstructured.SetNestedField(b.Object, "aaa", "spec", "name")
	c := kubetest.Clients(nil, provisioningRequest(prUUID, PhaseFulfilled), b)
	prs, err := ListProvisions(context.Background(), c.Dyn)
	if err != nil || len(prs) != 2 {
		t.Fatalf("prs = %+v, %v", prs, err)
	}
	if prs[0].Cluster != "aaa" || prs[1].UUID != prUUID || prs[1].Phase != PhaseFulfilled ||
		prs[1].Template != "example.v1" || prs[1].Details != "details fulfilled" || prs[1].Updated == "" {
		t.Errorf("prs = %+v", prs)
	}
	if _, err := ListProvisions(context.Background(), failingList(t, "provisioningrequests")); err == nil {
		t.Error("list error: expected an error")
	}
}
