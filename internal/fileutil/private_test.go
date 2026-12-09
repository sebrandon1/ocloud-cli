package fileutil

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWritePrivate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil { //nolint:gosec // the loose mode is the case under test
		t.Fatal(err)
	}
	for _, p := range []string{path, filepath.Join(dir, "new")} {
		if err := WritePrivate(p, []byte("secret")); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		info, err := os.Stat(p)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %v, %v", p, info.Mode().Perm(), err)
		}
		if got, err := os.ReadFile(p); err != nil || string(got) != "secret" {
			t.Errorf("%s = %q, %v", p, got, err)
		}
	}

	if err := WritePrivate(dir, nil); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("directory: %v", err)
	}
	if err := WritePrivate(filepath.Join(path, "below-a-file"), nil); err == nil {
		t.Error("parent is a file: expected an error")
	}
	if err := WritePrivate(filepath.Join(dir, "absent", "token"), nil); err == nil {
		t.Error("absent directory: expected an error")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
		t.Errorf("temporary files left: %v, %v", entries, err)
	}
}
