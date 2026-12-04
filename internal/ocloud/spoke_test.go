package ocloud

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kfake "k8s.io/client-go/kubernetes/fake"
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
