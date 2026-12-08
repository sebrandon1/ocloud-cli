package render

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestReadValuesRejectsUnknownKeys(t *testing.T) {
	for _, key := range []string{"extraIP", "instalTimeout"} {
		if _, err := ReadValues(writeFile(t, "name: x\n"+key+": y\n")); err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%s: err = %v", key, err)
		}
	}
	if v, err := ReadValues(writeFile(t, "# only a comment\n")); err != nil || v.Name != "" {
		t.Errorf("empty file: %v %+v", err, v)
	}
}

func TestDeclares(t *testing.T) {
	p := writeFile(t, "name: x\nextraIPs: []\n")
	for key, want := range map[string]bool{"extraIPs": true, "name": true, "ocmVersion": false} {
		if got, err := Declares(p, key); err != nil || got != want {
			t.Errorf("Declares(%s) = %v, %v", key, got, err)
		}
	}
	if _, err := Declares(writeFile(t, "- a\n"), "name"); err == nil {
		t.Error("not a mapping: expected an error")
	}
	if _, err := Declares(filepath.Join(t.TempDir(), "absent"), "name"); err == nil {
		t.Error("absent: expected an error")
	}
}

func TestSetValuesAppendsWithoutTouchingTheRest(t *testing.T) {
	const body = "name: x            # aligned comment\n\n# trailing"
	p := writeFile(t, body)
	wrote, err := SetValues(p, []Field{{"extraIPs", []string{"192.0.2.1", "fd00::1"}}, {"ocmVersion", "5.1"}, {"name", "x"}})
	if err != nil || !wrote {
		t.Fatal(wrote, err)
	}
	if got := read(t, p); !strings.HasPrefix(got, body+"\n") {
		t.Errorf("existing text changed:\n%s", got)
	}
	v, err := ReadValues(p)
	if err != nil || len(v.ExtraIPs) != 2 || v.ExtraIPs[1] != "fd00::1" || v.OCMVersion != "5.1" {
		t.Errorf("%v %+v\n%s", err, v, read(t, p))
	}
}

func TestSetValuesChangesAKeyKeepingComments(t *testing.T) {
	p := writeFile(t, "# head\nname: x # the name\nworkers: 2\n")
	if _, err := SetValues(p, []Field{{"name", "other"}, {"workers", 2}, {"rootDisk", "/dev/sda"}}); err != nil {
		t.Fatal(err)
	}
	got := read(t, p)
	for _, want := range []string{"# head", "name: other # the name", "workers: 2", "rootDisk: /dev/sda"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
}

func TestSetValuesNewFileAndUnchanged(t *testing.T) {
	p := filepath.Join(t.TempDir(), "new.yaml")
	if _, err := SetValues(p, []Field{{"name", "x"}}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, p); got != "# yaml-language-server: $schema="+SchemaURL+"\nname: x\n" {
		t.Errorf("new file = %q", got)
	}
	if info, err := os.Stat(p); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, %v", info.Mode(), err)
	}
	if wrote, err := SetValues(p, []Field{{"name", "x"}}); err != nil || wrote {
		t.Errorf("unchanged: wrote=%v, %v", wrote, err)
	}
}

func TestSetValuesFlowMapping(t *testing.T) {
	p := writeFile(t, "{name: x}\n")
	if _, err := SetValues(p, []Field{{"version", "v1"}}); err != nil {
		t.Fatal(err)
	}
	if v, err := ReadValues(p); err != nil || v.Name != "x" || v.Version != "v1" {
		t.Errorf("%v %+v\n%s", err, v, read(t, p))
	}
}

func TestSetValuesErrors(t *testing.T) {
	// A file that cannot be edited is left alone, including one whose
	// document ends before any appended line.
	for _, body := range []string{"name: x\n...\n", "- a\n", "name: [\n"} {
		p := writeFile(t, body)
		if _, err := SetValues(p, []Field{{"version", "v1"}}); err == nil {
			t.Errorf("%q: expected an error", body)
		}
		if got := read(t, p); got != body {
			t.Errorf("%q was rewritten to %q", body, got)
		}
	}
	if _, err := SetValues(t.TempDir(), nil); err == nil {
		t.Error("directory: expected an error")
	}
	if _, err := SetValues(filepath.Join(t.TempDir(), "no", "dir.yaml"), []Field{{"name", "x"}}); err == nil {
		t.Error("missing directory: expected an error")
	}
}
