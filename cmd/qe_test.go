package cmd

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/home/u/.config/hub.kubeconfig": "/home/u/.config/hub.kubeconfig",
		"apps.hub.example.com":           "apps.hub.example.com",
		"":                               "''",
		"has space":                      "'has space'",
		"it's":                           `'it'\''s'`,
		"$(rm -rf)":                      "'$(rm -rf)'",
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestPrintQEEnv(t *testing.T) {
	old := ocloudBinary
	ocloudBinary = func() string { return "/bin/ocloud" }
	t.Cleanup(func() { ocloudBinary = old })
	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	env := ocloud.QEEnv{AppsDomain: "apps.hub.example.com", OCMNamespace: "oran-o2ims", TemplateAffix: "v4-22",
		SMONamespace: "oran-smo", SMOSubdomain: "smo", TestClient: "test-client"}
	if err := printQEEnv(cmd, &options{kubeconfig: "/k/hub config"}, qePrecheckFlags{spokeKubeconfig: "/k/spoke"}, env); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		"export ECO_TEST_FEATURES=oran\n",
		"export ECO_CNF_RAN_KUBECONFIG_HUB='/k/hub config'\n",
		"export KUBECONFIG=/k/spoke\n",
		"export ECO_CNF_RAN_HUB_APPS_DOMAIN=apps.hub.example.com\n",
		"export ECO_CNF_RAN_CLUSTER_TEMPLATE_AFFIX=v4-22\n",
		"export ECO_CNF_RAN_MOCK_SMO_SUBDOMAIN=smo\n",
		`export ECO_CNF_RAN_O2IMS_TOKEN="$(/bin/ocloud --kubeconfig '/k/hub config' qe token -n oran-o2ims)"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "eyJ") {
		t.Error("printed a token value")
	}
	if strings.Contains(got, "ECO_CNF_RAN_SPOKE1_NAME") {
		t.Errorf("precheck --print-env exported a spoke name it does not know:\n%s", got)
	}
}

func TestQEEnvLinesOptional(t *testing.T) {
	old := ocloudBinary
	ocloudBinary = func() string { return "/bin/ocloud" }
	t.Cleanup(func() { ocloudBinary = old })
	got := strings.Join(qeEnvLines(qeEnvInputs{
		hubContext: "hub", requestPath: "/d/pr.yaml", spokeName: "spoke 1",
		env: ocloud.QEEnv{TestClient: "other"},
	}), "\n")
	for _, want := range []string{
		"export ECO_CNF_RAN_PROVISIONING_REQUEST_PATH=/d/pr.yaml",
		"export ECO_CNF_RAN_SPOKE1_NAME='spoke 1'",
		`"$(/bin/ocloud --context hub qe token --test-client other)"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "KUBECONFIG") {
		t.Errorf("empty kubeconfigs exported:\n%s", got)
	}
	if lines := qeEnvLines(qeEnvInputs{}); len(lines) != 1 {
		t.Errorf("no inputs = %v", lines)
	}
}

func TestTokenDurationLimits(t *testing.T) {
	for _, args := range [][]string{
		{"qe", "token", "--duration", "100000h"},
		{"o2", "login", "--endpoint", "https://o2.example.test", "--service-account", "ns/sa", "--duration", "48h"},
	} {
		if _, err := run(t, args...); err == nil || !strings.Contains(err.Error(), "--allow-long-token") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if _, err := run(t, "qe", "token", "--duration", "1m"); err == nil || !strings.Contains(err.Error(), "too short") {
		t.Errorf("short: %v", err)
	}
}
