package ocloud

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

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
	c := kubetest.Clients(typed, dyn...)
	// No controller runs in the fake, so mark new Deployments ready, as the
	// mock SMO's pod would be.
	c.Kube.(*kfake.Clientset).PrependReactor("create", "deployments", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if d, ok := action.(k8stesting.CreateAction).GetObject().(*appsv1.Deployment); ok {
			d.Status.ReadyReplicas = 1
		}
		return false, nil, nil
	})
	return c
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
	if got := actions(res); got != "Inventory:unchanged,ServiceAccount:unchanged,ClusterRoleBinding:unchanged,ClusterTemplate:unchanged,Deployment:skipped,Inventory:unchanged" {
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
	if got := actions(res); got != "Inventory:unchanged,ServiceAccount:created,ClusterRoleBinding:created,ClusterTemplate:skipped,Deployment:skipped,Inventory:skipped" {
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
	if err != nil || actions(res) != "Inventory:updated,ServiceAccount:created,ClusterRoleBinding:created,ClusterTemplate:skipped" {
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

	// When the condition is not True, O-Cloud Manager may be backing off
	// after calls to an SMO that was not serving. Changing spec.smo makes
	// it retry now, and the SMO ends up as it was.
	inv = qeInventory("cloud-1", smoURL, "False")
	_ = unstructured.SetNestedField(inv.(*unstructured.Unstructured).Object, qeSMORegistrationEndpoint, "spec", "smo", "registrationEndpoint")
	c = qeInitHub(inv, nil)
	res, err := QEInit(ctx, c, opts)
	if err != nil {
		t.Fatal(err)
	}
	if last := res[len(res)-1]; last.Kind != "Inventory" || last.Action != ActionUpdated || !strings.Contains(last.Detail, "retried now") {
		t.Errorf("nudge = %+v", last)
	}
	var patches int
	for _, a := range c.Dyn.(*dynamicfake.FakeDynamicClient).Actions() {
		if a.GetVerb() == "patch" && a.GetResource().Resource == "inventories" {
			patches++
		}
	}
	if patches != 2 {
		t.Errorf("Inventory patches = %d, want remove and restore", patches)
	}
	got = qeInitInventory(c, t)
	if str(got, "spec", "smo", "url") != smoURL || str(got, "spec", "smo", "registrationEndpoint") != qeSMORegistrationEndpoint {
		t.Errorf("SMO not restored after the nudge: %v", got.Object["spec"])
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
	// A hub that takes namespace~name references stores the scoped form.
	scoped := kubetest.Clients(nil, pr("pr-c", "sno-ns~sno", "spoke-c"))
	if got, err := QEFindSpoke(ctx, scoped, "", "sno", ""); err != nil || got.Cluster != "spoke-c" {
		t.Errorf("scoped reference = %+v, %v", got, err)
	}
	if _, err := QEFindSpoke(ctx, c, "", "missing", ""); err == nil || !strings.Contains(err.Error(), "provision a spoke") {
		t.Errorf("none: %v", err)
	}
	if _, err := QEFindSpoke(ctx, c, "absent", "", ""); err == nil {
		t.Error("absent name: expected an error")
	}
}

func TestQEInitMarksWhatItCreates(t *testing.T) {
	ctx := context.Background()
	c := qeInitHub(qeInventory("", "", ""), nil, qeInitSource(nil))
	if _, err := QEInit(ctx, c, qeInitOpts()); err != nil {
		t.Fatal(err)
	}
	ns, _ := c.Kube.CoreV1().Namespaces().Get(ctx, QEDefaultSMONamespace, metav1.GetOptions{})
	deploy, _ := c.Kube.AppsV1().Deployments(QEDefaultSMONamespace).Get(ctx, qeMockSMODeployment, metav1.GetOptions{})
	crb, _ := c.Kube.RbacV1().ClusterRoleBindings().Get(ctx, "oran-smo-server-rolebinding", metav1.GetOptions{})
	bundle, _ := c.Kube.CoreV1().ConfigMaps(qeNS).Get(ctx, QESMOCABundle, metav1.GetOptions{})
	route, _ := c.Dyn.Resource(kube.GVRRoute).Namespace(QEDefaultSMONamespace).Get(ctx, "oran-smo", metav1.GetOptions{})
	for name, labels := range map[string]map[string]string{
		"namespace": ns.GetLabels(), "deployment": deploy.GetLabels(), "binding": crb.GetLabels(),
		"CA bundle": bundle.GetLabels(), "route": route.GetLabels(),
	} {
		if !qeIsOwned(labels) {
			t.Errorf("%s not marked: %v", name, labels)
		}
	}
	// The selector must not change, so existing deployments stay valid.
	if _, has := deploy.Spec.Selector.MatchLabels[QEManagedByLabel]; has {
		t.Error("the mark leaked into the Deployment selector")
	}
	inv := qeInitInventory(c, t)
	if got := inv.GetAnnotations()[QERegisteredAnnotation]; got != "https://smo."+qeInitDomain {
		t.Errorf("registration annotation = %q", got)
	}
}

func TestQETeardownLeavesUnmarked(t *testing.T) {
	ctx := context.Background()
	old := qeSMOConditionWait
	qeSMOConditionWait = 50 * time.Millisecond
	t.Cleanup(func() { qeSMOConditionWait = old })

	smoURL := "https://smo." + qeInitDomain
	hub := func() *kube.Clients {
		inv := qeInventory("cloud-1", smoURL, "True").(*unstructured.Unstructured)
		_ = unstructured.SetNestedField(inv.Object, QESMOCABundle, "spec", "caBundleName")
		return qeInitHub(inv, []runtime.Object{
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: QEDefaultSMONamespace}},
			&rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "oran-smo-token-reviewer-role"}},
			&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: QESMOCABundle, Namespace: qeNS}},
		})
	}

	// Set up by someone else, or by qe init before it marked objects.
	c := hub()
	res, err := QETeardown(ctx, c, qeInitOpts())
	if err != nil {
		t.Fatal(err)
	}
	if res[0].Action != ActionSkipped || !strings.Contains(res[0].Detail, "--force") {
		t.Errorf("unmarked registration = %+v", res[0])
	}
	if str(qeInitInventory(c, t), "spec", "smo", "url") != smoURL {
		t.Error("removed a registration qe init did not make")
	}
	if _, err := c.Kube.CoreV1().Namespaces().Get(ctx, QEDefaultSMONamespace, metav1.GetOptions{}); err != nil {
		t.Errorf("deleted an unmarked namespace: %v", err)
	}
	if _, err := c.Kube.CoreV1().ConfigMaps(qeNS).Get(ctx, QESMOCABundle, metav1.GetOptions{}); err != nil {
		t.Errorf("deleted the CA bundle the Inventory still names: %v", err)
	}
	for _, r := range res {
		if r.Action == ActionDeleted {
			t.Errorf("deleted %s %s without --force", r.Kind, r.Name)
		}
	}

	// --force removes them.
	c = hub()
	force := qeInitOpts()
	force.Force = true
	if _, err := QETeardown(ctx, c, force); err != nil {
		t.Fatal(err)
	}
	inv := qeInitInventory(c, t)
	if str(inv, "spec", "smo", "url") != "" || str(inv, "spec", "caBundleName") != "" {
		t.Errorf("--force left the registration: %v", inv.Object["spec"])
	}
	if _, err := c.Kube.CoreV1().Namespaces().Get(ctx, QEDefaultSMONamespace, metav1.GetOptions{}); err == nil {
		t.Error("--force kept the namespace")
	}
	if _, err := c.Kube.CoreV1().ConfigMaps(qeNS).Get(ctx, QESMOCABundle, metav1.GetOptions{}); err == nil {
		t.Error("--force kept the CA bundle")
	}
}

func TestQEWaitNamespaceGone(t *testing.T) {
	ctx := context.Background()
	now := metav1.Now()
	terminating := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: QEDefaultSMONamespace, DeletionTimestamp: &now, Finalizers: []string{"kubernetes"},
	}}
	c := kubetest.Clients([]runtime.Object{terminating})
	err := qeWaitNamespaceGone(ctx, c, QEDefaultSMONamespace, 50*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "finish terminating") {
		t.Errorf("terminating: %v", err)
	}
	active := kubetest.Clients([]runtime.Object{&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: QEDefaultSMONamespace}}})
	if err := qeWaitNamespaceGone(ctx, active, QEDefaultSMONamespace, time.Second); err != nil {
		t.Errorf("active: %v", err)
	}
	if err := qeWaitNamespaceGone(ctx, kubetest.Clients(nil), QEDefaultSMONamespace, time.Second); err != nil {
		t.Errorf("absent: %v", err)
	}
}

func TestQEInitWaitsForTerminatingNamespace(t *testing.T) {
	ctx := context.Background()
	old := qeSMOConditionWait
	qeSMOConditionWait = 50 * time.Millisecond
	t.Cleanup(func() { qeSMOConditionWait = old })

	// Right after teardown: the namespace is terminating and still holds
	// the old Deployment. init must not take it for an existing SMO.
	now := metav1.Now()
	c := qeInitHub(qeInventory("cloud-1", "", ""), []runtime.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name: QEDefaultSMONamespace, DeletionTimestamp: &now, Finalizers: []string{"kubernetes"},
		}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: qeMockSMODeployment, Namespace: QEDefaultSMONamespace}},
	})
	opts := qeInitOpts()
	opts.SkipTemplate = true
	res, err := QEInit(ctx, c, opts)
	if err == nil || !strings.Contains(err.Error(), "finish terminating") {
		t.Fatalf("expected to wait for the namespace, got %v (%s)", err, actions(res))
	}
	if str(qeInitInventory(c, t), "spec", "smo", "url") != "" {
		t.Error("registered an SMO behind a terminating namespace")
	}
}

func TestQEWaitDeploymentReady(t *testing.T) {
	ctx := context.Background()
	deploy := func(ready int32) *kube.Clients {
		d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: qeMockSMODeployment, Namespace: QEDefaultSMONamespace}}
		d.Status.ReadyReplicas = ready
		return kubetest.Clients([]runtime.Object{d})
	}
	if err := qeWaitDeploymentReady(ctx, deploy(1), QEDefaultSMONamespace, time.Second); err != nil {
		t.Errorf("ready: %v", err)
	}
	err := qeWaitDeploymentReady(ctx, deploy(0), QEDefaultSMONamespace, 50*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "to be ready") {
		t.Errorf("not ready: %v", err)
	}
	err = qeWaitDeploymentReady(ctx, kubetest.Clients(nil), QEDefaultSMONamespace, time.Second)
	if err == nil || !strings.Contains(err.Error(), "reading deployment") {
		t.Errorf("missing: %v", err)
	}
}

func TestQEInitTestClient(t *testing.T) {
	ctx := context.Background()
	c := qeInitHub(qeInventory("cloud-1", "", ""), nil)
	opts := qeInitOpts()
	opts.TestClient = "qe-client"
	opts.SkipTemplate, opts.SkipSMO = true, true

	dry := opts
	dry.DryRun = true
	res, err := QEInit(ctx, c, dry)
	if err != nil || actions(res) != "Inventory:unchanged,ServiceAccount:would create,ClusterRoleBinding:would create" {
		t.Fatalf("dry run = %s, %v", actions(res), err)
	}
	if _, err := c.Kube.CoreV1().ServiceAccounts(qeNS).Get(ctx, "qe-client", metav1.GetOptions{}); err == nil {
		t.Fatal("dry run created the service account")
	}

	if _, err := QEInit(ctx, c, opts); err != nil {
		t.Fatal(err)
	}
	sa, err := c.Kube.CoreV1().ServiceAccounts(qeNS).Get(ctx, "qe-client", metav1.GetOptions{})
	if err != nil || !qeIsOwned(sa.Labels) {
		t.Fatalf("service account = %v, %v", sa, err)
	}
	b, err := c.Kube.RbacV1().ClusterRoleBindings().Get(ctx, "oran-o2ims-qe-client-binding", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if b.RoleRef.Name != qeO2AdminRole || len(b.Subjects) != 1 || b.Subjects[0].Name != "qe-client" || b.Subjects[0].Namespace != qeNS {
		t.Errorf("binding = %+v %+v", b.RoleRef, b.Subjects)
	}

	// The default test client gets upstream's binding name.
	if got := qeTestClientBinding(qeNS, QEDefaultTestClient).Name; got != "oran-o2ims-test-client-binding" {
		t.Errorf("default binding = %s", got)
	}

	skip := opts
	skip.SkipTestClient = true
	if res, err := QEInit(ctx, c, skip); err != nil || actions(res) != "Inventory:unchanged" {
		t.Errorf("--skip-test-client = %s, %v", actions(res), err)
	}
}

func TestQEInitTestClientErrors(t *testing.T) {
	ctx := context.Background()
	opts := qeInitOpts()
	opts.SkipTemplate, opts.SkipSMO = true, true
	for _, resource := range []string{"serviceaccounts", "clusterrolebindings"} {
		c := qeInitHub(qeInventory("cloud-1", "", ""), nil)
		c.Kube.(*kfake.Clientset).PrependReactor("create", resource, func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("denied")
		})
		if _, err := QEInit(ctx, c, opts); err == nil || !strings.Contains(err.Error(), "denied") {
			t.Errorf("%s create error = %v", resource, err)
		}
	}
}

func TestQETeardownTestClient(t *testing.T) {
	ctx := context.Background()
	opts := qeInitOpts()
	opts.SkipTemplate, opts.SkipSMO = true, true

	// Created by qe init: removed.
	c := qeInitHub(qeInventory("cloud-1", "", ""), nil)
	if _, err := QEInit(ctx, c, opts); err != nil {
		t.Fatal(err)
	}
	res, err := QETeardown(ctx, c, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"ServiceAccount", "ClusterRoleBinding"} {
		if r := qeFindResult(res, kind, ""); r == nil || r.Action != ActionDeleted {
			t.Errorf("%s = %+v", kind, r)
		}
	}
	if _, err := c.Kube.CoreV1().ServiceAccounts(qeNS).Get(ctx, QEDefaultTestClient, metav1.GetOptions{}); err == nil {
		t.Error("test client still exists")
	}

	// Made by hand, as from upstream's manifest: kept, even with --force.
	handMade := []runtime.Object{
		&corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: QEDefaultTestClient, Namespace: qeNS}},
		qeTestClientBinding(qeNS, QEDefaultTestClient),
	}
	c = qeInitHub(qeInventory("cloud-1", "", ""), handMade)
	force := opts
	force.Force = true
	res, err = QETeardown(ctx, c, force)
	if err != nil {
		t.Fatal(err)
	}
	if r := qeFindResult(res, "ServiceAccount", QEDefaultTestClient); r == nil || r.Action != ActionSkipped || strings.Contains(r.Detail, "--force") {
		t.Errorf("hand-made service account = %+v", r)
	}
	if _, err := c.Kube.CoreV1().ServiceAccounts(qeNS).Get(ctx, QEDefaultTestClient, metav1.GetOptions{}); err != nil {
		t.Errorf("--force deleted a hand-made test client: %v", err)
	}
}

// qeFindResult is the first result of kind, and name when given.
func qeFindResult(res []Result, kind, name string) *Result {
	for i := range res {
		if res[i].Kind == kind && (name == "" || res[i].Name == name) {
			return &res[i]
		}
	}
	return nil
}

const (
	qeLabTmplNS = "lab-tpl"
	qeLabSource = "sno.v5-0-3"
)

// qeLabHub has a validated template outside any family: sno.v5-0-3 in
// namespace lab-tpl, with defaults and an extra manifests ConfigMap.
func qeLabHub(defaults string, specName string) *kube.Clients {
	typed := []runtime.Object{
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "sno-ci-defaults-v5-0-3", Namespace: qeLabTmplNS},
			Data: map[string]string{clusterInstanceDefaultsKey: defaults}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "sno-pt-defaults-v5-0-3", Namespace: qeLabTmplNS},
			Data: map[string]string{"policytemplate-defaults": "x: y\n"}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "sno-extra-ips", Namespace: qeLabTmplNS},
			Data: map[string]string{"ips.yaml": "kind: NodeNetworkConfigurationPolicy\n"}},
	}
	source := kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", qeLabTmplNS, qeLabSource, map[string]any{
		"spec": map[string]any{
			"name": specName, "version": "v5-0-3", "release": "5.0.4",
			"templateId": "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee",
			"templateDefaults": map[string]any{
				"clusterInstanceDefaults": "sno-ci-defaults-v5-0-3",
				"policyTemplateDefaults":  "sno-pt-defaults-v5-0-3",
			},
		},
		"status": map[string]any{"conditions": []any{map[string]any{"type": "ClusterTemplateValidated", "status": "True"}}},
	})
	return qeInitHub(qeInventory("cloud-1", "", ""), typed, source)
}

func qeLabOpts() QEInitOptions {
	opts := qeInitOpts()
	opts.SkipTestClient, opts.SkipSMO = true, true
	opts.TemplateName, opts.TemplateAffix, opts.FromTemplate = "sno", "v5-0", qeLabTmplNS+"/"+qeLabSource
	return opts
}

func TestQEInitTemplateFromOtherNamespace(t *testing.T) {
	ctx := context.Background()
	c := qeLabHub("clusterType: SNO\nextraManifestsRefs:\n  - name: sno-extra-ips\n", "sno")
	const family = "sno-v5-0"
	policyNS := p422.PolicyNamespacePrefix + family

	dry := qeLabOpts()
	dry.DryRun = true
	res, err := QEInit(ctx, c, dry)
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(res); got != "Inventory:unchanged,Namespace:would create,Namespace:would create,"+
		"ConfigMap:would create,ConfigMap:would create,ConfigMap:would create,ClusterTemplate:would create" {
		t.Errorf("dry run = %s", got)
	}
	if _, err := c.Kube.CoreV1().Namespaces().Get(ctx, family, metav1.GetOptions{}); err == nil {
		t.Fatal("dry run created the namespace")
	}

	if _, err := QEInit(ctx, c, qeLabOpts()); err != nil {
		t.Fatal(err)
	}
	for _, ns := range []string{family, policyNS} {
		got, err := c.Kube.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
		if err != nil || !qeIsOwned(got.Labels) {
			t.Errorf("namespace %s = %v, %v", ns, got, err)
		}
	}
	v1, err := GetTemplate(ctx, c.Dyn, family, "sno.v5-0-v1")
	if err != nil {
		t.Fatal(err)
	}
	if id := str(v1, "spec", "templateId"); id != "" {
		t.Errorf("copied templateId %s", id)
	}
	if got := str(v1, "spec", "templateDefaults", "clusterInstanceDefaults"); got != "sno-ci-defaults-v5-0-v1" {
		t.Errorf("clusterInstanceDefaults = %s", got)
	}
	for _, cm := range []string{"sno-ci-defaults-v5-0-v1", "sno-pt-defaults-v5-0-v1", "sno-extra-ips"} {
		if _, err := c.Kube.CoreV1().ConfigMaps(family).Get(ctx, cm, metav1.GetOptions{}); err != nil {
			t.Errorf("ConfigMap %s/%s: %v", family, cm, err)
		}
	}
	if _, err := GetTemplate(ctx, c.Dyn, qeLabTmplNS, qeLabSource); err != nil {
		t.Errorf("source changed: %v", err)
	}

	// The family now exists, so a second run finds v1 in place.
	res, err = QEInit(ctx, c, qeLabOpts())
	if err != nil || actions(res) != "Inventory:unchanged,ClusterTemplate:unchanged" {
		t.Errorf("second run = %s, %v", actions(res), err)
	}
}

func TestQEInitTemplateIntoExistingFamily(t *testing.T) {
	// The family exists without v1: a namespace/name source elsewhere fills
	// it in, keeps the family namespace and adds the missing policy namespace.
	ctx := context.Background()
	const family = "sno-v5-0"
	c := qeLabHub("clusterType: SNO\n", "sno")
	if _, err := c.Kube.CoreV1().Namespaces().Create(ctx,
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: family}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	member := kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", family, "sno.v5-0-v7", map[string]any{
		"spec": map[string]any{"name": "sno", "version": "v5-0-v7"},
	})
	if _, err := c.Dyn.Resource(kube.GVRClusterTemplate).Namespace(family).Create(ctx, member, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	res, err := QEInit(ctx, c, qeLabOpts())
	if err != nil {
		t.Fatal(err)
	}
	if got := actions(res); got != "Inventory:unchanged,Namespace:unchanged,Namespace:created,ConfigMap:created,ConfigMap:created,ClusterTemplate:created" {
		t.Errorf("actions = %s", got)
	}
	if _, err := GetTemplate(ctx, c.Dyn, family, "sno.v5-0-v1"); err != nil {
		t.Error(err)
	}
}

func TestQEInitTemplateFromOtherNamespaceSkips(t *testing.T) {
	ctx := context.Background()
	defaults := "clusterType: SNO\n"

	// Without --template and --affix there is no family to start.
	opts := qeLabOpts()
	opts.TemplateAffix = ""
	res, err := QEInit(ctx, qeLabHub(defaults, "sno"), opts)
	if err != nil || actions(res) != "Inventory:unchanged,ClusterTemplate:skipped" {
		t.Errorf("no affix = %s, %v", actions(res), err)
	}

	// The copy keeps spec.name, so it must match --template.
	res, err = QEInit(ctx, qeLabHub(defaults, "other"), qeLabOpts())
	if r := qeFindResult(res, "ClusterTemplate", ""); err != nil || r == nil || r.Action != ActionSkipped || !strings.Contains(r.Detail, `spec.name "other"`) {
		t.Errorf("spec.name mismatch = %+v, %v", r, err)
	}
}

func TestQEInitTemplateFromOtherNamespaceErrors(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		defaults, from string
	}{
		"bad reference":           {"clusterType: SNO\n", qeLabTmplNS + "/"},
		"missing source":          {"clusterType: SNO\n", qeLabTmplNS + "/absent"},
		"missing extra manifests": {"extraManifestsRefs:\n  - name: absent\n", qeLabTmplNS + "/" + qeLabSource},
		"unparseable defaults":    {"extraManifestsRefs: [\n", qeLabTmplNS + "/" + qeLabSource},
	} {
		opts := qeLabOpts()
		opts.FromTemplate = tc.from
		if _, err := QEInit(ctx, qeLabHub(tc.defaults, "sno"), opts); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}

	c := qeLabHub("clusterType: SNO\n", "sno")
	c.Kube.(*kfake.Clientset).PrependReactor("create", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("denied")
	})
	if _, err := QEInit(ctx, c, qeLabOpts()); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Errorf("namespace create error = %v", err)
	}
}
