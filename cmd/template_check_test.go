package cmd

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

// testSSHKey is a well-formed ed25519 public key with an all-zero body.
var testSSHKey = "ssh-ed25519 " + base64.StdEncoding.EncodeToString(
	append([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20"), make([]byte, 32)...))

func ocmCSV(v string) runtime.Object {
	return kubetest.Obj("operators.coreos.com/v1alpha1", "ClusterServiceVersion", "oran-o2ims", "o-cloud-manager.v"+v, map[string]any{
		"spec": map[string]any{"version": v}, "status": map[string]any{"phase": "Succeeded"},
	})
}

// checkHub serves one image set, one server type and an operator version.
func checkHub(ocm string) *kube.Clients {
	return kubetest.Clients(nil, ocmCSV(ocm),
		cisObj("img4.22.1-x86-64-appsub", "quay.io/r@sha256:a"),
		kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "pool", "server-1", map[string]any{
			"metadata": map[string]any{"name": "server-1", "namespace": "pool",
				"labels": map[string]any{"resourceselector.clcm.openshift.io/server-type": "example-type"}},
		}))
}

// writeCheckValues is writeTemplateValues with a key that parses.
func writeCheckValues(t *testing.T, replace ...string) string {
	t.Helper()
	values := writeTemplateValues(t)
	if err := os.WriteFile(filepath.Join(filepath.Dir(values), "key.pub"), []byte(testSSHKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	body := strings.NewReplacer(replace...).Replace(templateValuesYAML)
	if err := os.WriteFile(values, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return values
}

// runChecks runs `template check` and returns the status of each check.
func runChecks(t *testing.T, args ...string) (map[string]ocloud.Check, error) {
	t.Helper()
	out, err := run(t, append([]string{"template", "check", "-o", "json"}, args...)...)
	var checks []ocloud.Check
	if jerr := json.Unmarshal([]byte(out), &checks); jerr != nil {
		t.Fatalf("%v: %v\n%s", args, jerr, out)
	}
	byName := map[string]ocloud.Check{}
	for _, c := range checks {
		byName[c.Name] = c
	}
	return byName, err
}

func TestTemplateCheckPasses(t *testing.T) {
	c := checkHub("4.22.3")
	useClients(t, c)
	useImageChecker(t, func(context.Context, string, []byte) error { return nil })
	useLookup(t, map[string][]string{"": {"192.0.2.10"}})

	checks, err := runChecks(t, "-f", writeCheckValues(t), "--node-ip", "192.0.2.10", "--from-dns", "--ocm-version", "4.22")
	if err != nil {
		t.Errorf("%v: %+v", err, checks)
	}
	for _, name := range []string{"values", "pull secret", "ssh public key", "base domain", "node address",
		"image set", "release", "release image", "O-Cloud Manager", "dns api.example.com"} {
		if checks[name].Status != ocloud.CheckOK {
			t.Errorf("%s = %+v", name, checks[name])
		}
	}
}

func TestTemplateCheckFails(t *testing.T) {
	useClients(t, checkHub("5.1.0"))
	useImageChecker(t, func(context.Context, string, []byte) error { return errors.New("manifest unknown") })
	useLookup(t, map[string][]string{"": {"192.0.2.99"}})

	for _, tc := range []struct {
		check   string
		replace []string
		args    []string
	}{
		{check: "image set", replace: []string{"img4.22.1", "img4.99.0"}},
		{check: "release", replace: []string{"release: 4.22.1", "release: 4.21.0"}},
		{check: "release image"},
		{check: "values", replace: []string{"serverType: example-type\n", ""}},
		{check: "base domain", replace: []string{"baseDomain: example.com", "baseDomain: Not_A_Domain"}},
		{check: "node address", args: []string{"--node-ip", "198.51.100.1"}},
		{check: "node address", args: []string{"--node-ip", "nope"}},
		{check: "O-Cloud Manager", args: []string{"--ocm-version", "4.22"}},
		{check: "extra IPs", replace: []string{"name: example\n", "name: example\nextraIPs: [nope]\n"}},
		{check: "dns", args: []string{"--from-dns"}},
		{check: "dns api.other.example.com", args: []string{"--from-dns", "--cluster", "other", "--node-ip", "192.0.2.10"}},
	} {
		checks, err := runChecks(t, append([]string{"-f", writeCheckValues(t, tc.replace...)}, tc.args...)...)
		if !errors.Is(err, errChecksFailed) || checks[tc.check].Status != ocloud.CheckFail {
			t.Errorf("%s %v %v: %v %+v", tc.check, tc.replace, tc.args, err, checks[tc.check])
		}
	}
}

func TestTemplateCheckSecretsAndKeys(t *testing.T) {
	for _, tc := range []struct {
		file, body, check string
		status            ocloud.CheckStatus
	}{
		{"ps.json", "hunter2-not-json", "pull secret", ocloud.CheckFail},
		{"ps.json", `{"auths":{}}`, "pull secret", ocloud.CheckFail},
		{"key.pub", "-----BEGIN OPENSSH KEY-----", "ssh public key", ocloud.CheckFail},
		{"key.pub", "ssh-ed25519 AAAAexample", "ssh public key", ocloud.CheckFail},
		{"key.pub", "ssh-rsa " + strings.Fields(testSSHKey)[1], "ssh public key", ocloud.CheckFail},
		{"key.pub", "", "ssh public key", ocloud.CheckWarn},
	} {
		values := writeCheckValues(t)
		if err := os.WriteFile(filepath.Join(filepath.Dir(values), tc.file), []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		checks, _ := runChecks(t, "-f", values, "--offline")
		got := checks[tc.check]
		if got.Status != tc.status || strings.Contains(got.Detail, "hunter2") {
			t.Errorf("%s %q: %+v", tc.file, tc.body, got)
		}
		if _, hub := checks["image set"]; hub {
			t.Error("--offline read the hub")
		}
	}
}

func TestTemplateCheckWithoutAHub(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no kubeconfig") }
	t.Cleanup(func() { newClients = prev })

	checks, err := runChecks(t, "-f", writeCheckValues(t))
	if err == nil || !strings.Contains(checks["hub"].Detail, "--offline") || checks["values"].Status != ocloud.CheckOK {
		t.Errorf("%v %+v", err, checks)
	}
	// A file that does not load is one failed check.
	checks, err = runChecks(t, "-f", writeCheckValues(t, "name: example", "nme: example"))
	if err == nil || !strings.Contains(checks["values"].Detail, "nme") {
		t.Errorf("%v %+v", err, checks)
	}
	// Extra addresses outside the node network are only a warning.
	checks, err = runChecks(t, "-f", writeCheckValues(t, "name: example\n", "name: example\nextraIPs: [198.51.100.7]\n"), "--offline")
	if err != nil || checks["extra IPs"].Status != ocloud.CheckWarn {
		t.Errorf("%v %+v", err, checks)
	}
}

func TestTemplateScaffoldSavesRender(t *testing.T) {
	values := writeTemplateValues(t)
	before, err := os.ReadFile(values)
	if err != nil {
		t.Fatal(err)
	}
	c := checkHub("5.1.0")
	useClients(t, c)
	mustRun(t, "template", "scaffold", "-f", values, "--dry-run", "--extra-ips", "192.0.2.32")
	if got, _ := os.ReadFile(values); string(got) != string(before) {
		t.Errorf("--dry-run wrote:\n%s", got)
	}

	first := mustRun(t, "template", "scaffold", "-f", values, "--ocm-version", "5.1", "--extra-ips", "192.0.2.48,192.0.2.32")
	saved, _ := os.ReadFile(values)
	if !strings.HasPrefix(string(saved), string(before)) || !strings.Contains(string(saved), "extraIPs: [192.0.2.32, 192.0.2.48]") ||
		!strings.Contains(string(saved), `ocmVersion: "5.1"`) {
		t.Errorf("saved:\n%s", saved)
	}
	// The file alone, and the file with agreeing flags, render the same.
	for _, extra := range [][]string{nil, {"--extra-ips", "192.0.2.32, 192.0.2.48,"}} {
		if got := mustRun(t, append([]string{"template", "scaffold", "-f", values}, extra...)...); got != first {
			t.Errorf("%v rendered differently", extra)
		}
	}
	for _, ips := range []string{"192.0.2.32", "192.0.2.32,192.0.2.64"} {
		if _, err := run(t, "template", "scaffold", "-f", values, "--extra-ips", ips); err == nil ||
			!strings.Contains(err.Error(), "edit the file or drop the flags") {
			t.Errorf("%s: %v", ips, err)
		}
	}
	// A hub on another release wins over the file, and says so.
	useClients(t, checkHub("4.22.3"))
	_, stderr, err := runStreams(t, "template", "scaffold", "-f", values, "--dry-run")
	if err != nil || !strings.Contains(stderr, "the values file says ocmVersion 5.1") {
		t.Errorf("%v\n%s", err, stderr)
	}
}

func TestTemplateScaffoldFromDNSPartialLookup(t *testing.T) {
	useLookup(t, map[string][]string{"api.": {"192.0.2.32"}, "api-int.": nil, "console": {"192.0.2.32"}})
	values := writeTemplateValues(t)
	_, stderr, err := runStreams(t, "template", "scaffold", "-f", values, "--from-dns", "--node-ip", "192.0.2.10")
	if err != nil || !strings.Contains(stderr, "not saved") {
		t.Errorf("%v\n%s", err, stderr)
	}
	if got, _ := os.ReadFile(values); strings.Contains(string(got), "extraIPs") {
		t.Errorf("saved a partial lookup:\n%s", got)
	}
}

// useLookup answers DNS by the first matching name prefix; "" matches all and
// a nil answer is a failed lookup.
func useLookup(t *testing.T, answers map[string][]string) {
	t.Helper()
	prev := ocloud.LookupHost
	t.Cleanup(func() { ocloud.LookupHost = prev })
	ocloud.LookupHost = func(host string) ([]string, error) {
		for prefix, addrs := range answers {
			if strings.HasPrefix(host, prefix) {
				if addrs == nil {
					break
				}
				return addrs, nil
			}
		}
		return nil, errors.New("no such host")
	}
}

func TestTemplateScaffoldUnsavableValues(t *testing.T) {
	values := writeTemplateValues(t)
	// A closed document cannot take the key, as a read-only file cannot.
	if err := os.WriteFile(values, []byte(templateValuesYAML+"...\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, stderr, err := runStreams(t, "template", "scaffold", "-f", values, "--extra-ips", "192.0.2.32")
	if err != nil || !strings.Contains(stderr, "not saved to the values file") || !strings.Contains(out, "extraManifestsRefs") {
		t.Errorf("%v\n%s", err, stderr)
	}
}
