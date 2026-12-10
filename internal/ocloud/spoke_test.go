package ocloud

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	kfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

const sampleKubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: spoke
  cluster:
    server: https://api.spoke.example.com:6443
    insecure-skip-tls-verify: true
contexts:
- name: admin
  context: {cluster: spoke, user: admin}
current-context: admin
users:
- name: admin
  user: {token: abc}
`

func TestSpokeKubeconfig(t *testing.T) {
	k := kfake.NewClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "spoke", Name: "spoke-admin-kubeconfig"},
		Data: map[string][]byte{"kubeconfig": []byte(sampleKubeconfig)}})
	data, err := SpokeKubeconfig(context.Background(), k, "spoke")
	if err != nil || !strings.Contains(string(data), "api.spoke.example.com") {
		t.Errorf("data = %q, err = %v", data, err)
	}
	if _, err := SpokeKubeconfig(context.Background(), k, "absent"); err == nil {
		t.Error("absent secret: expected an error")
	}
	k = kfake.NewClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "spoke", Name: "spoke-admin-kubeconfig"}})
	if _, err := SpokeKubeconfig(context.Background(), k, "spoke"); err == nil || !strings.Contains(err.Error(), "no kubeconfig key") {
		t.Errorf("no key: %v", err)
	}
}

func TestRewriteServer(t *testing.T) {
	out, err := RewriteServer([]byte(sampleKubeconfig), "10.0.0.5")
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, "server: https://10.0.0.5:6443") || !strings.Contains(s, "tls-server-name: api.spoke.example.com") {
		t.Errorf("rewritten:\n%s", s)
	}

	// An existing tls-server-name is kept.
	kept := strings.Replace(sampleKubeconfig, "insecure-skip-tls-verify: true", "tls-server-name: other.example.com", 1)
	if out, err := RewriteServer([]byte(kept), "10.0.0.5"); err != nil || !strings.Contains(string(out), "tls-server-name: other.example.com") {
		t.Errorf("kept: %s, %v", out, err)
	}

	if _, err := RewriteServer([]byte(sampleKubeconfig), "not-an-ip"); err == nil {
		t.Error("bad ip: expected an error")
	}
	if _, err := RewriteServer([]byte("::: not yaml"), "10.0.0.5"); err == nil {
		t.Error("bad kubeconfig: expected an error")
	}
	noServer := strings.Replace(sampleKubeconfig, "    server: https://api.spoke.example.com:6443\n", "", 1)
	if _, err := RewriteServer([]byte(noServer), "10.0.0.5"); err == nil || !strings.Contains(err.Error(), "no server") {
		t.Errorf("no server: %v", err)
	}
}

func TestServerHost(t *testing.T) {
	cases := map[string]string{
		"https://api.example.com:6443": "api.example.com",
		"https://api.example.com":      "api.example.com",
		"http://api.example.com/x":     "api.example.com",
	}
	for in, want := range cases {
		if got := serverHost(in); got != want {
			t.Errorf("serverHost(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRewriteServerInvalidConfig(t *testing.T) {
	if _, err := RewriteServer([]byte("apiVersion: v1\nkind: Config\nclusters: 5\n"), "10.0.0.5"); err == nil {
		t.Error("clusters is not a list: expected an error")
	}
}

// spoke builds a ManagedCluster; template is empty for a cluster that was
// only imported.
func spoke(name, template, available, joined string) *unstructured.Unstructured {
	mc := kubetest.Obj("cluster.open-cluster-management.io/v1", "ManagedCluster", "", name, map[string]any{
		"status": map[string]any{"conditions": []any{
			map[string]any{"type": conditionMCAvailable, "status": available, "reason": "Available"},
			map[string]any{"type": conditionMCJoined, "status": joined, "reason": "Joined"},
		}},
	})
	if template != "" {
		mc.SetLabels(map[string]string{version.LabelTemplateID: template})
	}
	return mc
}

func TestListSpokes(t *testing.T) {
	c := kubetest.Clients(nil,
		spoke("zulu", "", "True", "True"),
		spoke("beta", "tmpl-b", "True", "True"),
		spoke("alpha", "tmpl-a", "False", "Unknown"),
		// ACM's record of the hub itself is not a spoke.
		spoke("local-cluster", "", "True", "True"),
		// alpha's template is on the hub; beta's was deleted.
		kubetest.Obj("clcm.openshift.io/v1alpha1", "ClusterTemplate", "templates", "sno.v1",
			map[string]any{"spec": map[string]any{"templateId": "tmpl-a"}}),
	)
	spokes, err := ListSpokes(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	// Managed clusters first, then by name.
	want := []SpokeSummary{
		{Name: "alpha", Template: "templates/sno.v1", TemplateID: "tmpl-a", Available: "False", Joined: "Unknown"},
		{Name: "beta", Template: "tmpl-b", TemplateID: "tmpl-b", Available: "True", Joined: "True"},
		{Name: "zulu", Available: "True", Joined: "True"},
	}
	if len(spokes) != len(want) {
		t.Fatalf("spokes = %+v", spokes)
	}
	for i := range want {
		if spokes[i] != want[i] {
			t.Errorf("spoke %d = %+v, want %+v", i, spokes[i], want[i])
		}
	}
}

func TestListSpokesEmpty(t *testing.T) {
	spokes, err := ListSpokes(context.Background(), kubetest.Clients(nil))
	if err != nil || len(spokes) != 0 {
		t.Fatalf("empty hub = %+v, %v", spokes, err)
	}
	// An empty list, not null, so -o json stays a JSON array.
	if spokes == nil {
		t.Error("spokes = nil, want an empty slice")
	}
}

func TestListSpokesNotFound(t *testing.T) {
	// A hub without ACM has no ManagedCluster CRD; that is an empty list.
	c := kubetest.Clients(nil)
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("list", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(schema.GroupResource{Resource: "managedclusters"}, "")
	})
	spokes, err := ListSpokes(context.Background(), c)
	if err != nil || len(spokes) != 0 {
		t.Errorf("no ACM = %+v, %v", spokes, err)
	}
}

func TestListSpokesError(t *testing.T) {
	c := kubetest.Clients(nil)
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("list", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("forbidden")
	})
	if _, err := ListSpokes(context.Background(), c); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Errorf("err = %v", err)
	}
}

func TestListSpokesTemplateFallback(t *testing.T) {
	c := kubetest.Clients(nil, spoke("alpha", "tmpl-a", "True", "True"))
	breakList(t, c, "clustertemplates")
	spokes, err := ListSpokes(context.Background(), c)
	if err != nil || len(spokes) != 1 || spokes[0].Template != "tmpl-a" {
		t.Errorf("unlistable templates should fall back to the ID: %+v, %v", spokes, err)
	}

	// A hub with only imported clusters never lists ClusterTemplates.
	c = kubetest.Clients(nil, spoke("zulu", "", "True", "True"))
	breakList(t, c, "clustertemplates")
	if spokes, err := ListSpokes(context.Background(), c); err != nil || spokes[0].Template != "" {
		t.Errorf("imported only: %+v, %v", spokes, err)
	}
}
