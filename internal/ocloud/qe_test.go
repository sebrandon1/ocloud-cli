package ocloud

import (
	"context"
	"errors"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/o2"
)

const qeNS = "oran-o2ims"

func qeInventory(cloudID, smoURL, smoStatus string) runtime.Object {
	spec := map[string]any{}
	if cloudID != "" {
		spec["cloudID"] = cloudID
	}
	if smoURL != "" {
		spec["smo"] = map[string]any{"url": smoURL}
	}
	var conds []any
	if smoStatus != "" {
		conds = append(conds, map[string]any{"type": "SmoRegistrationCompleted", "status": smoStatus, "message": "smo says no"})
	}
	return kubetest.Obj("ocloud.openshift.io/v1alpha1", "Inventory", qeNS, "default", map[string]any{
		"spec": spec, "status": map[string]any{"conditions": conds},
	})
}

func qeTemplateObj(name, affix, version, validated string) runtime.Object {
	return kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", name+"-"+affix, name+"."+affix+"-"+version,
		map[string]any{
			"spec":   map[string]any{"name": name, "version": affix + "-" + version},
			"status": map[string]any{"conditions": []any{map[string]any{"type": "ClusterTemplateValidated", "status": validated}}},
		})
}

func qeAgent(name string, labeled bool, installed string) runtime.Object {
	a := kubetest.Obj("agent-install.openshift.io/v1beta1", "Agent", "pool", name, map[string]any{
		"status": map[string]any{"conditions": []any{map[string]any{"type": "Installed", "status": installed}}},
	})
	if labeled {
		a.SetLabels(map[string]string{qeAgentTemplateLabel: "id"})
	}
	return a
}

func qeIngressConfig(domain string) runtime.Object {
	return kubetest.Obj("config.openshift.io/v1", "Ingress", "", "cluster", map[string]any{
		"spec": map[string]any{"domain": domain},
	})
}

func qeMockSMO(available corev1.ConditionStatus) runtime.Object {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: qeMockSMODeployment, Namespace: QEDefaultSMONamespace},
		Status: appsv1.DeploymentStatus{Conditions: []appsv1.DeploymentCondition{
			{Type: appsv1.DeploymentAvailable, Status: available},
		}},
	}
}

func qeSMOIngress(host string) runtime.Object {
	return &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: "smo", Namespace: QEDefaultSMONamespace},
		Spec:       networkingv1.IngressSpec{Rules: []networkingv1.IngressRule{{Host: host}}},
	}
}

func qeTestClientSA() runtime.Object {
	return &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: QEDefaultTestClient, Namespace: qeNS}}
}

type fakeQEO2 struct {
	types     []o2.ClusterResourceType
	resources []o2.ClusterResource
	err       error
}

func (f fakeQEO2) ClusterResourceTypes(context.Context) ([]o2.ClusterResourceType, error) {
	return f.types, f.err
}

func (f fakeQEO2) ClusterResources(context.Context) ([]o2.ClusterResource, error) {
	return f.resources, nil
}

func qeFind(t *testing.T, checks []Check, prefix string) Check {
	t.Helper()
	for _, c := range checks {
		if strings.HasPrefix(c.Name, prefix) {
			return c
		}
	}
	t.Fatalf("no check named %q in %+v", prefix, checks)
	return Check{}
}

func TestQEPrecheckReadyHub(t *testing.T) {
	c := kubetest.Clients(
		[]runtime.Object{qeTestClientSA(), qeMockSMO(corev1.ConditionTrue), qeSMOIngress("smo.apps.hub.example.com")},
		qeInventory("cloud-1", "https://smo.apps.hub.example.com", "True"),
		qeIngressConfig("apps.hub.example.com"),
		qeTemplateObj("sno-ran-du", "v4-22", "v1", "True"),
		qeAgent("a1", true, "True"),
	)
	typeID := "t1"
	result := QEPrecheck(context.Background(), c, QEOptions{
		OCMNamespace: qeNS,
		O2: fakeQEO2{
			types:     []o2.ClusterResourceType{{ClusterResourceTypeID: typeID, Name: "X86_64 CPU with 104 Cores"}},
			resources: []o2.ClusterResource{{ClusterResourceTypeID: typeID}},
		},
		Spoke: func(context.Context) (string, error) { return "v1.35.0", nil },
	})
	for _, prefix := range []string{"test client", "Inventory cloudID", "SMO registration", "mock SMO oran-smo",
		"mock SMO host", "ClusterTemplate sno-ran-du.v4-22-v1", "ORAN-eligible Agents", "O2 IMS API",
		"ClusterResourceTypes", "spoke cluster"} {
		if got := qeFind(t, result.Checks, prefix); got.Status != CheckOK {
			t.Errorf("%s = %s: %s", prefix, got.Status, got.Detail)
		}
	}
	want := QEEnv{AppsDomain: "apps.hub.example.com", OCMNamespace: qeNS, TemplateName: "sno-ran-du",
		TemplateAffix: "v4-22", SMONamespace: QEDefaultSMONamespace, SMOSubdomain: "smo", TestClient: QEDefaultTestClient}
	if result.Env != want {
		t.Errorf("env = %+v, want %+v", result.Env, want)
	}
	if got := qeFind(t, result.Checks, "Keycloak"); got.Status != CheckWarn {
		t.Errorf("Keycloak without the CRD = %s", got.Status)
	}
	if got := qeFind(t, result.Checks, "provisioning templates"); got.Status != CheckWarn ||
		!strings.Contains(got.Detail, "v7") || strings.Contains(got.Detail, "v13") {
		t.Errorf("provisioning templates = %+v", got)
	}
}

func TestQEPrecheckBareHub(t *testing.T) {
	c := kubetest.Clients(nil,
		qeInventory("", "", ""),
		qeAgent("unlabeled", false, "True"),
		qeAgent("not-installed", true, "False"),
	)
	result := QEPrecheck(context.Background(), c, QEOptions{OCMNamespace: qeNS, O2Skipped: "--skip-o2"})
	if !AnyFailed(result.Checks) {
		t.Fatal("a bare hub should fail")
	}
	for prefix, want := range map[string]string{
		"test client":            "not found",
		"Inventory cloudID":      "89890",
		"SMO registration":       "400 callback URL validation failed",
		"mock SMO":               "not deployed",
		"ClusterTemplate family": "no ClusterTemplate",
		"ORAN-eligible Agents":   "none",
	} {
		got := qeFind(t, result.Checks, prefix)
		if got.Status != CheckFail || !strings.Contains(got.Detail, want) {
			t.Errorf("%s = %s %q, want FAIL containing %q", prefix, got.Status, got.Detail, want)
		}
	}
	for _, prefix := range []string{"O2 IMS API", "spoke cluster"} {
		if got := qeFind(t, result.Checks, prefix); got.Status != CheckWarn {
			t.Errorf("%s = %s, want WARN when skipped", prefix, got.Status)
		}
	}
}

func TestQECheckSMORegistrationNotDone(t *testing.T) {
	inv := qeInventory("c", "https://smo.example.com", "False")
	c := kubetest.Clients(nil, inv)
	got := qeCheckSMORegistration(mustInventory(t, c))
	if got.Status != CheckFail || !strings.Contains(got.Detail, "smo says no") {
		t.Errorf("got %+v", got)
	}
	c = kubetest.Clients(nil, qeInventory("c", "https://smo.example.com", ""))
	if got := qeCheckSMORegistration(mustInventory(t, c)); got.Status != CheckFail || !strings.Contains(got.Detail, "no SmoRegistrationCompleted") {
		t.Errorf("no condition: %+v", got)
	}
}

func mustInventory(t *testing.T, c *kube.Clients) *unstructured.Unstructured {
	t.Helper()
	inv, err := FindInventory(context.Background(), c.Dyn, qeNS, "")
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

func TestQECheckMockSMOHostMismatch(t *testing.T) {
	c := kubetest.Clients([]runtime.Object{qeMockSMO(corev1.ConditionTrue), qeSMOIngress("other.example.com")})
	checks := qeCheckMockSMO(context.Background(), c, QEDefaultSMONamespace, "https://smo.example.com")
	if got := qeFind(t, checks, "mock SMO host"); got.Status != CheckFail || !strings.Contains(got.Detail, "other.example.com") {
		t.Errorf("mismatch = %+v", got)
	}
	c = kubetest.Clients([]runtime.Object{qeMockSMO(corev1.ConditionFalse)})
	checks = qeCheckMockSMO(context.Background(), c, QEDefaultSMONamespace, "https://smo.example.com")
	if len(checks) != 1 || checks[0].Status != CheckFail || !strings.Contains(checks[0].Detail, "not available") {
		t.Errorf("unavailable = %+v", checks)
	}
}

func TestQECheckTemplates(t *testing.T) {
	ctx := context.Background()
	two := kubetest.Clients(nil, qeTemplateObj("a", "x", "v1", "True"), qeTemplateObj("b", "y", "v1", "True"))
	checks, _, _ := qeCheckTemplates(ctx, two, "", "")
	if len(checks) != 1 || checks[0].Status != CheckWarn || !strings.Contains(checks[0].Detail, "--template") {
		t.Errorf("two families = %+v", checks)
	}
	checks, name, affix := qeCheckTemplates(ctx, two, "b", "y")
	if name != "b" || affix != "y" || qeFind(t, checks, "ClusterTemplate b.y-v1").Status != CheckOK {
		t.Errorf("chosen family = %s %s %+v", name, affix, checks)
	}
	// The lab naming that broke 82941/82942: versions without the v.
	lab := kubetest.Clients(nil, qeTemplateObj("sno", "v4-22", "1", "True"))
	checks, _, _ = qeCheckTemplates(ctx, lab, "", "")
	if got := qeFind(t, checks, "ClusterTemplate sno.v4-22-v1"); got.Status != CheckFail || !strings.Contains(got.Detail, "82941") {
		t.Errorf("missing v1 = %+v", got)
	}
	invalid := kubetest.Clients(nil, qeTemplateObj("sno", "v4-22", "v1", "False"))
	checks, _, _ = qeCheckTemplates(ctx, invalid, "", "")
	if got := qeFind(t, checks, "ClusterTemplate sno.v4-22-v1"); got.Status != CheckFail {
		t.Errorf("unvalidated v1 = %+v", got)
	}
	all := []runtime.Object{qeTemplateObj("sno", "v4-22", "v1", "True")}
	for _, v := range QEProvisionTemplateVersions {
		all = append(all, qeTemplateObj("sno", "v4-22", v, "True"))
	}
	checks, _, _ = qeCheckTemplates(ctx, kubetest.Clients(nil, all...), "", "")
	if got := qeFind(t, checks, "provisioning templates"); got.Status != CheckOK {
		t.Errorf("full family = %+v", got)
	}
}

func TestQECheckKeycloak(t *testing.T) {
	done := kubetest.Obj("k8s.keycloak.org/v2alpha1", "KeycloakRealmImport", "rhbk-operator", "oran-realm-import",
		map[string]any{"status": map[string]any{"conditions": []any{map[string]any{"type": "Done", "status": "True"}}}})
	if got := qeCheckKeycloak(context.Background(), kubetest.Clients(nil, done)); got.Status != CheckOK ||
		!strings.Contains(got.Detail, "rhbk-operator/oran-realm-import") {
		t.Errorf("done = %+v", got)
	}
	pending := kubetest.Obj("k8s.keycloak.org/v2alpha1", "KeycloakRealmImport", "rhbk-operator", "oran-realm-import", nil)
	if got := qeCheckKeycloak(context.Background(), kubetest.Clients(nil, pending)); got.Status != CheckWarn ||
		!strings.Contains(got.Detail, "no realm import") {
		t.Errorf("pending = %+v", got)
	}
}

func TestQECheckO2(t *testing.T) {
	ctx := context.Background()
	got := qeCheckO2(ctx, QEOptions{O2: fakeQEO2{err: errors.New("x509: unknown authority")}})
	if len(got) != 1 || got[0].Status != CheckFail || !strings.Contains(got[0].Detail, "x509") {
		t.Errorf("error = %+v", got)
	}
	got = qeCheckO2(ctx, QEOptions{O2: fakeQEO2{
		types: []o2.ClusterResourceType{
			{ClusterResourceTypeID: "used", Name: "104 Cores"},
			{ClusterResourceTypeID: "stale", Name: "8 Cores"},
		},
		resources: []o2.ClusterResource{{ClusterResourceTypeID: "used"}},
	}})
	if c := qeFind(t, got, "ClusterResourceTypes"); c.Status != CheckWarn || !strings.Contains(c.Detail, "8 Cores") ||
		strings.Contains(c.Detail, "104") {
		t.Errorf("orphans = %+v", c)
	}
}

func TestQECheckSpokeError(t *testing.T) {
	got := qeCheckSpoke(context.Background(), func(context.Context) (string, error) {
		return "", errors.New("x509: certificate signed by unknown authority")
	})
	if got.Status != CheckFail || !strings.Contains(got.Detail, "x509") {
		t.Errorf("got %+v", got)
	}
}

func TestSMOSubdomain(t *testing.T) {
	for _, tc := range []struct{ url, domain, want string }{
		{"https://smo.apps.hub.example.com", "apps.hub.example.com", "smo"},
		{"https://smo.apps.hub.example.com:443/x", "apps.hub.example.com", "smo"},
		{"https://smo.elsewhere.com", "apps.hub.example.com", ""},
		{"", "apps.hub.example.com", ""},
		{"https://smo.apps.hub.example.com", "", ""},
	} {
		if got := smoSubdomain(tc.url, tc.domain); got != tc.want {
			t.Errorf("smoSubdomain(%q, %q) = %q, want %q", tc.url, tc.domain, got, tc.want)
		}
	}
}
