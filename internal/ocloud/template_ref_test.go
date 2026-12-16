package ocloud

import (
	"context"
	"errors"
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

// prCRD is the ProvisioningRequest CRD; scoped adds the namespace~name rule
// that hubs with the OCPBUGS-156492 fix carry.
func prCRD(scoped bool) *unstructured.Unstructured {
	templateName := map[string]any{"type": "string"}
	if scoped {
		templateName["x-kubernetes-validations"] = []any{
			"garbage",
			map[string]any{"rule": "self.matches('^[^~]+~[^~]+$')", "message": "spec.templateName must use the required namespace~name format"},
		}
	}
	return kubetest.Obj("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", provisioningRequestCRD, map[string]any{
		"spec": map[string]any{"versions": []any{
			"garbage",
			map[string]any{"name": "v1alpha1", "schema": map[string]any{"openAPIV3Schema": map[string]any{
				"properties": map[string]any{"spec": map[string]any{"properties": map[string]any{
					"templateName": templateName,
				}}},
			}}},
		}},
	})
}

func TestSplitTemplateRef(t *testing.T) {
	for _, tc := range []struct{ ref, ns, name string }{
		{"sno", "", "sno"},
		{"sno-ns~sno", "sno-ns", "sno"},
		{"", "", ""},
	} {
		if ns, name := SplitTemplateRef(tc.ref); ns != tc.ns || name != tc.name {
			t.Errorf("SplitTemplateRef(%q) = %q, %q", tc.ref, ns, name)
		}
	}
}

func TestScopedTemplateRefs(t *testing.T) {
	ctx := context.Background()
	if scoped, err := ScopedTemplateRefs(ctx, kubetest.Clients(nil, prCRD(true)).Dyn); err != nil || !scoped {
		t.Errorf("scoped CRD = %v, %v", scoped, err)
	}
	if scoped, err := ScopedTemplateRefs(ctx, kubetest.Clients(nil, prCRD(false)).Dyn); err != nil || scoped {
		t.Errorf("plain CRD = %v, %v", scoped, err)
	}
	if _, err := ScopedTemplateRefs(ctx, kubetest.Clients(nil).Dyn); err == nil || !strings.Contains(err.Error(), provisioningRequestCRD) {
		t.Errorf("missing CRD: %v", err)
	}
}

func TestFindTemplateScoped(t *testing.T) {
	ctx := context.Background()
	other := provisionTemplate("True")
	other.SetNamespace("other")
	d := kubetest.Clients(nil, provisionTemplate("True"), other).Dyn

	for ref, wantNS := range map[string]string{ctNS + "~example": ctNS, "other~example": "other"} {
		ct, err := FindTemplate(ctx, d, ref, "v1")
		if err != nil || ct.GetNamespace() != wantNS {
			t.Errorf("FindTemplate(%q) = %v, %v", ref, ct, err)
		}
	}
	if _, err := FindTemplate(ctx, d, "missing~example", "v1"); err == nil || !strings.Contains(err.Error(), "missing~example") {
		t.Errorf("wrong namespace: %v", err)
	}
	if _, err := FindTemplate(ctx, d, "example", "v1"); err != nil {
		t.Errorf("plain name: %v", err)
	}
}

func TestPrepareProvisionWritesHubRefForm(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name, given, want string
		hub               []runtime.Object
	}{
		{"scoped hub, plain name", "example", ctNS + "~example", []runtime.Object{prCRD(true)}},
		{"scoped hub, scoped name", ctNS + "~example", ctNS + "~example", []runtime.Object{prCRD(true)}},
		{"plain hub, scoped name", ctNS + "~example", "example", []runtime.Object{prCRD(false)}},
		{"plain hub, plain name", "example", "example", []runtime.Object{prCRD(false)}},
		{"unreadable CRD keeps the name", ctNS + "~example", ctNS + "~example", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := provisionValues()
			v.TemplateName = tc.given
			d := kubetest.Clients(nil, append(tc.hub, provisionTemplate("True"))...).Dyn
			if err := PrepareProvision(ctx, d, v); err != nil {
				t.Fatal(err)
			}
			if v.TemplateName != tc.want {
				t.Errorf("templateName = %q, want %q", v.TemplateName, tc.want)
			}
		})
	}
}

func TestPrepareProvisionCRDForbidden(t *testing.T) {
	d, ok := kubetest.Clients(nil, provisionTemplate("True")).Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("get", "customresourcedefinitions", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(kube.GVRCRD.GroupResource(), provisioningRequestCRD, errors.New("denied"))
	})
	v := provisionValues()
	if err := PrepareProvision(context.Background(), d, v); err != nil || v.TemplateName != "example" {
		t.Errorf("templateName = %q, err = %v", v.TemplateName, err)
	}
}

// A request created on a hub that takes namespace~name stores the scoped
// form; day-2 lookups must still resolve its template.
func TestUpgradeProvisionScopedRef(t *testing.T) {
	ctx := context.Background()
	pr := provisioningRequest(prUUID, PhaseFulfilled)
	_ = unstructured.SetNestedField(pr.Object, ctNS+"~example", "spec", "templateName")
	v2 := clusterTemplate("True", nil)
	v2.SetName("example.v2")
	_ = unstructured.SetNestedField(v2.Object, "v2", "spec", "version")
	c := kubetest.Clients(nil, pr, clusterTemplate("True", nil), v2)

	diff, _, _, err := UpgradeProvision(ctx, c.Dyn, p422, prUUID, "v2", true)
	if err != nil || len(diff) == 0 || !strings.Contains(diff[0], ctNS+"/example.v2") {
		t.Errorf("diff = %v, err = %v", diff, err)
	}
}
