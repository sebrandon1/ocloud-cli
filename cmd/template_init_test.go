package cmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/render"
)

// initDir has the files a new values file points at.
func initDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Dir(writeCheckValues(t))
	if err := os.Remove(filepath.Join(dir, "values.yaml")); err != nil {
		t.Fatal(err)
	}
	return dir
}

func initArgs(file string, extra ...string) []string {
	return append([]string{"template", "init", "-f", file, "--non-interactive",
		"--name", "example", "--base-domain", "example.com", "--machine-network", "192.0.2.0/24",
		"--boot-interface", "ens3f0", "--pull-secret-file", "ps.json", "--ssh-public-key-file", "key.pub"}, extra...)
}

func TestTemplateInitThenCheckAndScaffold(t *testing.T) {
	c := checkHub("4.22.3")
	useClients(t, c)
	useImageChecker(t, func(context.Context, string, []byte) error { return nil })
	file := filepath.Join(initDir(t), "values.yaml")

	mustRun(t, initArgs(file)...)
	v, err := render.ReadValues(file)
	if err != nil {
		t.Fatal(err)
	}
	// The image set, release, version and server type came from the hub.
	if v.ImageSet != "img4.22.1-x86-64-appsub" || v.Release != "4.22.1" || v.Version != "v4-22-1" ||
		v.ServerType != "example-type" || v.Namespace != "example" || v.OCMVersion != "" {
		t.Errorf("values = %+v", v)
	}
	mustRun(t, "template", "check", "-f", file)
	mustRun(t, "template", "scaffold", "-f", file, "--dry-run")

	before, _ := os.ReadFile(file)
	_, stderr, err := runStreams(t, "template", "init", "-f", file, "--non-interactive")
	if after, _ := os.ReadFile(file); err != nil || !strings.Contains(stderr, "unchanged") || string(after) != string(before) {
		t.Errorf("re-run: %v %s\n%s", err, stderr, after)
	}
	mustRun(t, "template", "init", "-f", file, "--non-interactive", "--root-disk", "/dev/sda",
		"--ntp-sources", "a.example.com, b.example.com", "--topology", "std", "--workers", "3")
	if v, err = render.ReadValues(file); err != nil || v.RootDisk != "/dev/sda" || len(v.NTPSources) != 2 || v.Workers != 3 || v.Name != "example" {
		t.Errorf("update: %v %+v", err, v)
	}
}

func TestTemplateInitKeepsAHandWrittenFile(t *testing.T) {
	useClients(t, checkHub("4.22.3"))
	values := writeCheckValues(t)
	mustRun(t, "template", "init", "-f", values, "--non-interactive")
	// namespace and topology are left to their defaults.
	if got, _ := os.ReadFile(values); string(got) != templateValuesYAML {
		t.Errorf("rewritten:\n%s", got)
	}
}

func TestTemplateInitRecordsANewerLayout(t *testing.T) {
	useClients(t, checkHub("5.1.0"))
	file := filepath.Join(initDir(t), "sub", "values.yaml")
	mustRun(t, initArgs(file)...)
	if v, err := render.ReadValues(file); err != nil || v.OCMVersion != "5.1" {
		t.Errorf("%v %+v", err, v)
	}
}

func TestTemplateInitErrors(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no kubeconfig") }
	t.Cleanup(func() { newClients = prev })
	file := filepath.Join(t.TempDir(), "values.yaml")

	_, stderr, err := runStreams(t, initArgs(file)...)
	if err == nil || !strings.Contains(err.Error(), "--image-set, --release, --template-version, --server-type") ||
		!strings.Contains(stderr, "not read from the hub") {
		t.Errorf("%v\n%s", err, stderr)
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("wrote an incomplete file")
	}
	full := []string{"--offline", "--image-set", "i", "--release", "4.22.1", "--server-type", "t"}
	for _, bad := range [][]string{{"--topology", "pair"}, {"--topology", "std", "--workers", "many"}} {
		if _, err := run(t, initArgs(file, append(full, bad...)...)...); err == nil {
			t.Errorf("%v: expected an error", bad)
		}
	}
	if err := os.WriteFile(file, []byte("nme: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, initArgs(file, full...)...); err == nil || !strings.Contains(err.Error(), "nme") {
		t.Errorf("unknown key: %v", err)
	}
}

// runInteractive answers `template init` as a terminal user would.
func runInteractive(t *testing.T, answers string, args ...string) (string, error) {
	t.Helper()
	prev := stdinIsTerminal
	stdinIsTerminal = func(io.Reader) bool { return true }
	t.Cleanup(func() { stdinIsTerminal = prev })
	root := NewRootCommand("test")
	var out, errOut bytes.Buffer
	root.SetIn(strings.NewReader(answers))
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs(args)
	err := root.ExecuteContext(context.Background())
	return errOut.String(), err
}

func TestTemplateInitAsks(t *testing.T) {
	useClients(t, checkHub("4.22.3"))
	file := filepath.Join(initDir(t), "values.yaml")
	answers := strings.Join([]string{
		"",            // topology: sno
		"", "example", // name is required, so it is asked again
		"", // namespace: the name
		"example.com", "192.0.2.0/24",
		"", "", "", // image set, release, version from the hub
		"",                   // server type
		"ens3f0", "", "", "", // boot interface, root disk, NTP, extra IPs
		"ps.json", "key.pub",
	}, "\n") + "\n"
	prompts, err := runInteractive(t, answers, "template", "init", "-f", file)
	if err != nil || !strings.Contains(prompts, "on the hub: img4.22.1-x86-64-appsub") {
		t.Fatalf("%v\n%s", err, prompts)
	}
	if v, err := render.ReadValues(file); err != nil || v.Name != "example" || v.Version != "v4-22-1" || v.SSHPublicKeyFile != "key.pub" {
		t.Errorf("%v %+v", err, v)
	}
	// Input that ends early is an error, not a half-written file.
	other := filepath.Join(t.TempDir(), "values.yaml")
	if _, err := runInteractive(t, "sno\n", "template", "init", "-f", other); !errors.Is(err, io.EOF) {
		t.Errorf("EOF: %v", err)
	}
}

func TestStdinIsTerminal(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	if stdinIsTerminal(strings.NewReader("")) || stdinIsTerminal(f) {
		t.Error("neither a reader nor a file is a terminal")
	}
}

func TestHomeRelative(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home")
	}
	for in, want := range map[string]string{
		filepath.Join(home, ".ssh", "id.pub"): "~/.ssh/id.pub",
		"/elsewhere/id.pub":                   "/elsewhere/id.pub",
		"":                                    "",
	} {
		if got := homeRelative(in); got != want {
			t.Errorf("homeRelative(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestTemplateInitWorkers(t *testing.T) {
	useClients(t, checkHub("4.22.3"))
	file := filepath.Join(initDir(t), "values.yaml")
	if _, err := run(t, initArgs(file, "--workers", "3")...); err == nil || !strings.Contains(err.Error(), "std topology") {
		t.Errorf("sno with --workers: %v", err)
	}
	mustRun(t, initArgs(file, "--topology", "std", "--workers", "3")...)
	// A re-run keeps the count the file has.
	mustRun(t, "template", "init", "-f", file, "--non-interactive")
	if v, err := render.ReadValues(file); err != nil || v.Workers != 3 {
		t.Errorf("%v %+v", err, v)
	}
}

func TestTemplateInitHubReadErrors(t *testing.T) {
	c := checkHub("4.22.3")
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	for _, resource := range []string{"clusterimagesets", "baremetalhosts"} {
		d.PrependReactor("list", resource, func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("forbidden " + resource)
		})
	}
	useClients(t, c)
	file := filepath.Join(initDir(t), "values.yaml")
	_, stderr, err := runStreams(t, initArgs(file, "--image-set", "i", "--release", "4.22.1", "--server-type", "t")...)
	if err != nil || !strings.Contains(stderr, "forbidden clusterimagesets") || !strings.Contains(stderr, "forbidden baremetalhosts") {
		t.Errorf("%v\n%s", err, stderr)
	}
}

func TestTemplateInitUneditableFile(t *testing.T) {
	useClients(t, checkHub("4.22.3"))
	values := writeCheckValues(t)
	body := templateValuesYAML + "...\n"
	if err := os.WriteFile(values, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := run(t, "template", "init", "-f", values, "--non-interactive", "--root-disk", "/dev/sda")
	if got, _ := os.ReadFile(values); err == nil || !strings.Contains(err.Error(), "by hand") || string(got) != body {
		t.Errorf("%v\n%s", err, got)
	}
}
