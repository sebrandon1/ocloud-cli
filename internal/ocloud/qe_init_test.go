package ocloud

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

const (
	qeInitDomain  = "apps.hub.example.com"
	qeInitTmplNS  = "sno-v4-22"
	qeInitRouteCA = "-----BEGIN CERTIFICATE-----\nrouter\n-----END CERTIFICATE-----\n"
)

// qeInitSource is a validated lab template named the way that broke 82941:
// version 1, not v1.
func qeInitSource(annotations map[string]any) *unstructured.Unstructured {
	return kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", qeInitTmplNS, "sno.v4-22-1", map[string]any{
		"metadata": map[string]any{"annotations": annotations},
		"spec": map[string]any{
			"name": "sno", "version": "v4-22-1", "release": "4.22.1",
			"templateId": "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
			"templateDefaults": map[string]any{
				"clusterInstanceDefaults": "ci-defaults-v1",
				"policyTemplateDefaults":  "pt-defaults-v1",
			},
		},
		"status": map[string]any{"conditions": []any{map[string]any{"type": "ClusterTemplateValidated", "status": "True"}}},
	})
}

func qeInitHub(inventory runtime.Object, typedExtra []runtime.Object, dynExtra ...runtime.Object) *kube.Clients {
	typed := append([]runtime.Object{
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: qeRouterCAConfigMap, Namespace: qeRouterCANamespace},
			Data: map[string]string{qeCABundleKey: qeInitRouteCA}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "ci-defaults-v1", Namespace: qeInitTmplNS},
			Data: map[string]string{"clusterinstance-defaults": "a: b\n"}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "pt-defaults-v1", Namespace: qeInitTmplNS},
			Data: map[string]string{"policytemplate-defaults": "x: y\n"}},
	}, typedExtra...)
	dyn := append([]runtime.Object{inventory, qeIngressConfig(qeInitDomain)}, dynExtra...)
	return kubetest.Clients(typed, dyn...)
}

func qeInitInventory(c *kube.Clients, t *testing.T) *unstructured.Unstructured {
	t.Helper()
	inv, err := FindInventory(context.Background(), c.Dyn, qeNS, "")
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

func qeInitOpts() QEInitOptions {
	return QEInitOptions{OCMNamespace: qeNS, Profile: p422}
}

func TestQEInitBareHub(t *testing.T) {
	ctx := context.Background()
	c := qeInitHub(qeInventory("", "", ""), nil, qeInitSource(nil))

	dry := qeInitOpts()
	dry.DryRun = true
	res, err := QEInit(ctx, c, dry)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res {
		if !strings.HasPrefix(string(r.Action), "would") {
			t.Errorf("dry run %s %s = %s", r.Kind, r.Name, r.Action)
		}
	}
	if inv := qeInitInventory(c, t); str(inv, "spec", "cloudID") != "" || str(inv, "spec", "smo", "url") != "" {
		t.Fatalf("dry run changed the Inventory: %v", inv.Object["spec"])
	}

	res, err = QEInit(ctx, c, qeInitOpts())
	if err != nil {
		t.Fatalf("init: %v (%s)", err, actions(res))
	}

	inv := qeInitInventory(c, t)
	if str(inv, "spec", "cloudID") == "" {
		t.Error("cloudID not set")
	}
	if got := str(inv, "spec", "smo", "url"); got != "https://smo."+qeInitDomain {
		t.Errorf("smo.url = %q", got)
	}
	if got := str(inv, "spec", "smo", "registrationEndpoint"); got != qeSMORegistrationEndpoint {
		t.Errorf("registrationEndpoint = %q", got)
	}
	if got := str(inv, "spec", "caBundleName"); got != QESMOCABundle {
		t.Errorf("caBundleName = %q", got)
	}
	cm, err := c.Kube.CoreV1().ConfigMaps(qeNS).Get(ctx, QESMOCABundle, metav1.GetOptions{})
	if err != nil || cm.Data[qeCABundleKey] != qeInitRouteCA {
		t.Errorf("CA bundle = %v, %v", cm, err)
	}

	v1, err := GetTemplate(ctx, c.Dyn, qeInitTmplNS, "sno.v4-22-v1")
	if err != nil {
		t.Fatalf("v1 template: %v", err)
	}
	if id := str(v1, "spec", "templateId"); id != "" {
		t.Errorf("v1 copied the source's templateId %s", id)
	}

	d, err := c.Kube.AppsV1().Deployments(QEDefaultSMONamespace).Get(ctx, qeMockSMODeployment, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, e := range d.Spec.Template.Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	if env["USE_KUBERNETES_AUTH"] != "false" || env["SMO_URL"] != "https://smo."+qeInitDomain {
		t.Errorf("deployment env = %v", env)
	}
	route, err := c.Dyn.Resource(kube.GVRRoute).Namespace(QEDefaultSMONamespace).Get(ctx, "oran-smo", metav1.GetOptions{})
	if err != nil || str(route, "spec", "host") != "smo."+qeInitDomain {
		t.Errorf("route = %v, %v", route, err)
	}
	for _, name := range []string{"oran-smo-server-rolebinding", "oran-smo-token-reviewer-rolebinding", "oran-smo-test-client-rolebinding"} {
		if _, err := c.Kube.RbacV1().ClusterRoleBindings().Get(ctx, name, metav1.GetOptions{}); err != nil {
			t.Errorf("binding %s: %v", name, err)
		}
	}

	// A second run finds everything in place. The SMO deployment now exists,
	// so the SMO step is skipped as a whole.
	cloudID := str(inv, "spec", "cloudID")
	res, err = QEInit(ctx, c, qeInitOpts())
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(res); got != "Inventory:unchanged,ClusterTemplate:unchanged,Deployment:skipped,Inventory:unchanged" {
		t.Errorf("second run = %s", got)
	}
	if str(qeInitInventory(c, t), "spec", "cloudID") != cloudID {
		t.Error("second run changed the cloudID")
	}
}

func TestQEInitLeavesOthersAlone(t *testing.T) {
	ctx := context.Background()
	existing := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: qeMockSMODeployment, Namespace: QEDefaultSMONamespace}}
	c := qeInitHub(qeInventory("cloud-1", "https://smo.elsewhere.example.com", "True"),
		[]runtime.Object{existing},
		qeInitSource(map[string]any{qeArgoTrackingAnnotation: "clusters:clcm.openshift.io/ClusterTemplate:x"}))

	res, err := QEInit(ctx, c, qeInitOpts())
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(res); got != "Inventory:unchanged,ClusterTemplate:skipped,Deployment:skipped,Inventory:skipped" {
		t.Errorf("actions = %s", got)
	}
	for _, r := range res {
		if r.Kind == "ClusterTemplate" && !strings.Contains(r.Detail, "Argo CD") {
			t.Errorf("template skip reason = %q", r.Detail)
		}
		if r.Kind == "Inventory" && r.Action == ActionSkipped && !strings.Contains(r.Detail, "smo.elsewhere.example.com") {
			t.Errorf("inventory skip reason = %q", r.Detail)
		}
	}
	inv := qeInitInventory(c, t)
	if str(inv, "spec", "smo", "url") != "https://smo.elsewhere.example.com" || str(inv, "spec", "caBundleName") != "" {
		t.Errorf("Inventory changed: %v", inv.Object["spec"])
	}
	if _, err := GetTemplate(ctx, c.Dyn, qeInitTmplNS, "sno.v4-22-v1"); err == nil {
		t.Error("copied an Argo CD managed template")
	}
}

func TestQEInitKeepsCABundle(t *testing.T) {
	ctx := context.Background()
	inv := qeInventory("cloud-1", "", "")
	_ = unstructured.SetNestedField(inv.(*unstructured.Unstructured).Object, "corp-ca", "spec", "caBundleName")
	c := qeInitHub(inv, nil)
	opts := qeInitOpts()
	opts.SkipTemplate = true
	res, err := QEInit(ctx, c, opts)
	if err != nil {
		t.Fatal(err)
	}
	last := res[len(res)-1]
	if last.Kind != "Inventory" || last.Action != ActionUpdated || !strings.Contains(last.Detail, "caBundleName corp-ca is kept") {
		t.Errorf("registration = %+v", last)
	}
	if got := str(qeInitInventory(c, t), "spec", "caBundleName"); got != "corp-ca" {
		t.Errorf("caBundleName = %q", got)
	}
	if _, err := c.Kube.CoreV1().ConfigMaps(qeNS).Get(ctx, QESMOCABundle, metav1.GetOptions{}); err == nil {
		t.Error("created the SMO CA bundle although the Inventory keeps its own")
	}
}

func TestQEInitErrors(t *testing.T) {
	ctx := context.Background()
	c := qeInitHub(qeInventory("", "", ""), nil)
	opts := qeInitOpts()
	opts.CloudID = "not-a-uuid"
	if _, err := QEInit(ctx, c, opts); err == nil || !strings.Contains(err.Error(), "not a UUID") {
		t.Errorf("bad cloud ID: %v", err)
	}

	// No apps domain: the SMO route has no host.
	bare := kubetest.Clients(nil, qeInventory("cloud-1", "", ""))
	opts = qeInitOpts()
	opts.SkipTemplate = true
	if _, err := QEInit(ctx, bare, opts); err == nil || !strings.Contains(err.Error(), "apps domain") {
		t.Errorf("no apps domain: %v", err)
	}

	// No family: the template step is skipped, not fatal.
	opts = qeInitOpts()
	opts.SkipSMO = true
	res, err := QEInit(ctx, c, opts)
	if err != nil || actions(res) != "Inventory:updated,ClusterTemplate:skipped" {
		t.Errorf("no family = %s, %v", actions(res), err)
	}
}

func TestQETeardown(t *testing.T) {
	ctx := context.Background()
	old := qeSMOConditionWait
	qeSMOConditionWait = 50 * time.Millisecond
	t.Cleanup(func() { qeSMOConditionWait = old })

	c := qeInitHub(qeInventory("", "", ""), nil, qeInitSource(nil))
	if _, err := QEInit(ctx, c, qeInitOpts()); err != nil {
		t.Fatal(err)
	}
	cloudID := str(qeInitInventory(c, t), "spec", "cloudID")

	dry := qeInitOpts()
	dry.DryRun = true
	res, err := QETeardown(ctx, c, dry)
	if err != nil {
		t.Fatal(err)
	}
	if str(qeInitInventory(c, t), "spec", "smo", "url") == "" {
		t.Fatal("dry run unregistered the SMO")
	}
	for _, r := range res {
		if r.Action != "would update" && r.Action != "would delete" && r.Action != ActionSkipped {
			t.Errorf("dry run %s %s = %s", r.Kind, r.Name, r.Action)
		}
	}

	// The fake hub has no operator to flip the condition, so the wait times
	// out; that is reported, not fatal.
	res, err = QETeardown(ctx, c, qeInitOpts())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res[0].Detail, "a later qe init re-registers") {
		t.Errorf("unregister detail = %q", res[0].Detail)
	}
	inv := qeInitInventory(c, t)
	if str(inv, "spec", "smo", "url") != "" || str(inv, "spec", "caBundleName") != "" {
		t.Errorf("Inventory still registers the SMO: %v", inv.Object["spec"])
	}
	if str(inv, "spec", "cloudID") != cloudID {
		t.Error("teardown changed the cloudID")
	}
	if _, err := c.Kube.CoreV1().Namespaces().Get(ctx, QEDefaultSMONamespace, metav1.GetOptions{}); err == nil {
		t.Error("mock SMO namespace still exists")
	}
	if _, err := GetTemplate(ctx, c.Dyn, qeInitTmplNS, "sno.v4-22-v1"); err != nil {
		t.Errorf("teardown removed the v1 template: %v", err)
	}

	// Nothing left: a second teardown reports not found.
	res, err = QETeardown(ctx, c, qeInitOpts())
	if err != nil {
		t.Fatal(err)
	}
	if res[0].Action != ActionUnchanged || res[len(res)-3].Action != ActionNotFound {
		t.Errorf("second teardown = %s", actions(res))
	}
}

func TestQETeardownLeavesForeignSMO(t *testing.T) {
	ctx := context.Background()
	inv := qeInventory("cloud-1", "https://smo.elsewhere.example.com", "True")
	_ = unstructured.SetNestedField(inv.(*unstructured.Unstructured).Object, "corp-ca", "spec", "caBundleName")
	c := qeInitHub(inv, []runtime.Object{
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: QESMOCABundle, Namespace: qeNS}},
	})
	res, err := QETeardown(ctx, c, qeInitOpts())
	if err != nil {
		t.Fatal(err)
	}
	if res[0].Action != ActionSkipped {
		t.Errorf("foreign SMO = %+v", res[0])
	}
	if got := str(qeInitInventory(c, t), "spec", "smo", "url"); got != "https://smo.elsewhere.example.com" {
		t.Errorf("smo.url = %q", got)
	}
	for _, r := range res {
		if r.Kind == "ConfigMap" {
			t.Errorf("touched the CA bundle although the Inventory uses its own: %+v", r)
		}
	}
}

func TestQEInitReregistersRedeployedSMO(t *testing.T) {
	ctx := context.Background()
	old := qeSMOConditionWait
	qeSMOConditionWait = 50 * time.Millisecond
	t.Cleanup(func() { qeSMOConditionWait = old })

	smoURL := "https://smo." + qeInitDomain
	opts := qeInitOpts()
	opts.SkipTemplate = true

	// The Inventory registers the URL, and the condition is still True,
	// but the mock SMO is gone. The fake operator never reports False, so
	// re-registering times out, and the SMO must be put back.
	inv := qeInventory("cloud-1", smoURL, "True")
	_ = unstructured.SetNestedField(inv.(*unstructured.Unstructured).Object, qeSMORegistrationEndpoint, "spec", "smo", "registrationEndpoint")
	c := qeInitHub(inv, nil)
	_, err := QEInit(ctx, c, opts)
	if err == nil || !strings.Contains(err.Error(), "re-registering") {
		t.Fatalf("expected a re-registration timeout, got %v", err)
	}
	got := qeInitInventory(c, t)
	if str(got, "spec", "smo", "url") != smoURL || str(got, "spec", "smo", "registrationEndpoint") != qeSMORegistrationEndpoint {
		t.Errorf("SMO not restored after a failed re-registration: %v", got.Object["spec"])
	}

	// When the condition is not True, O-Cloud Manager registers on its own.
	c = qeInitHub(qeInventory("cloud-1", smoURL, "False"), nil)
	res, err := QEInit(ctx, c, opts)
	if err != nil {
		t.Fatal(err)
	}
	if last := res[len(res)-1]; last.Kind != "Inventory" || !strings.Contains(last.Detail, "registration pending") {
		t.Errorf("pending = %+v", last)
	}
}

func TestQEWaitSMORegistered(t *testing.T) {
	ctx := context.Background()
	smoURL := "https://smo." + qeInitDomain
	var lines []string
	report := func(l string) { lines = append(lines, l) }

	registered := qeInventory("c", smoURL, "True").(*unstructured.Unstructured)
	_ = unstructured.SetNestedSlice(registered.Object, []any{map[string]any{
		"type": qeSMORegistered, "status": "True", "message": "Registered with SMO at: " + smoURL,
	}}, "status", "conditions")
	done := kubetest.Clients(nil, registered)
	if err := QEWaitSMORegistered(ctx, done.Dyn, qeNS, smoURL, time.Millisecond, time.Second, report); err != nil {
		t.Errorf("registered: %v", err)
	}
	pending := kubetest.Clients(nil, qeInventory("c", smoURL, "False"))
	err := QEWaitSMORegistered(ctx, pending.Dyn, qeNS, smoURL, time.Millisecond, 20*time.Millisecond, report)
	if err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Errorf("pending: %v", err)
	}
	other := kubetest.Clients(nil, qeInventory("c", "https://smo.other.example.com", "True"))
	if err := QEWaitSMORegistered(ctx, other.Dyn, qeNS, smoURL, time.Millisecond, 20*time.Millisecond, report); err == nil {
		t.Error("a True for another SMO counted")
	}
	if len(lines) == 0 {
		t.Error("nothing reported")
	}
}

func TestQEFindSpoke(t *testing.T) {
	ctx := context.Background()
	pr := func(name, template, cluster string) runtime.Object {
		return kubetest.Obj("clcm.openshift.io/v1alpha1", "ProvisioningRequest", "", name, map[string]any{
			"spec": map[string]any{
				"name": cluster, "templateName": template,
				"templateParameters": map[string]any{"clusterInstanceParameters": map[string]any{"clusterName": cluster}},
			},
			"status": map[string]any{"provisioningStatus": map[string]any{"provisioningPhase": "fulfilled"}},
		})
	}
	c := kubetest.Clients(nil, pr("pr-a", "sno", "spoke-a"), pr("pr-b", "other", "spoke-b"))

	got, err := QEFindSpoke(ctx, c, "", "sno", "")
	if err != nil || got.Cluster != "spoke-a" || got.Request.GetName() != "pr-a" {
		t.Fatalf("by template = %+v, %v", got, err)
	}
	if _, has := got.Request.Object["status"]; has {
		t.Error("exported request kept its status")
	}
	if got.Request.GetUID() != "" || got.Request.GetResourceVersion() != "" {
		t.Error("exported request kept server metadata")
	}
	if got, err := QEFindSpoke(ctx, c, "pr-b", "", "override"); err != nil || got.Cluster != "override" {
		t.Errorf("by name with --spoke = %+v, %v", got, err)
	}
	if _, err := QEFindSpoke(ctx, c, "", "", ""); err == nil || !strings.Contains(err.Error(), "several") {
		t.Errorf("ambiguous: %v", err)
	}
	if _, err := QEFindSpoke(ctx, c, "", "missing", ""); err == nil || !strings.Contains(err.Error(), "provision a spoke") {
		t.Errorf("none: %v", err)
	}
	if _, err := QEFindSpoke(ctx, c, "absent", "", ""); err == nil {
		t.Error("absent name: expected an error")
	}
}
