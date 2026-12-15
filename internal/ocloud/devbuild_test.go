package ocloud

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSplitImageTag(t *testing.T) {
	cases := []struct{ image, repo, tag string }{
		{"quay.io/me/oran-o2ims:dev", "quay.io/me/oran-o2ims", "dev"},
		{"quay.io/me/oran-o2ims", "quay.io/me/oran-o2ims", "latest"},
		{"localhost:5000/oran-o2ims:v1", "localhost:5000/oran-o2ims", "v1"},
		{"", "", ""},
	}
	for _, c := range cases {
		repo, tag := splitImageTag(c.image)
		if repo != c.repo || tag != c.tag {
			t.Errorf("splitImageTag(%q) = %q, %q; want %q, %q", c.image, repo, tag, c.repo, c.tag)
		}
	}
}

// useBuildSeams replaces the make and git commands for one test.
func useBuildSeams(t *testing.T, makeFn func(context.Context, string, ...string) error,
	gitFn func(context.Context, string, ...string) (string, error)) {
	t.Helper()
	prevMake, prevGit := runMake, gitOutput
	t.Cleanup(func() { runMake, gitOutput = prevMake, prevGit })
	runMake, gitOutput = makeFn, gitFn
}

func TestBuildDevBundle(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Makefile"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var calls [][]string
	useBuildSeams(t,
		func(_ context.Context, d string, args ...string) error {
			calls = append(calls, append([]string{d}, args...))
			return nil
		},
		func(_ context.Context, _ string, args ...string) (string, error) {
			if len(args) == 2 && args[1] == "HEAD" {
				return "a1b2c3d4\n", nil
			}
			return "my-branch\n", nil
		})

	result, err := BuildDevBundle(context.Background(), DevBuildOptions{RepoDir: dir, Image: "quay.io/me/oran-o2ims:dev", Build: true})
	if err != nil {
		t.Fatalf("BuildDevBundle: %v", err)
	}
	if result.BundleDir != filepath.Join(dir, "bundle") || result.Commit != "a1b2c3d4" || result.Branch != "my-branch" {
		t.Errorf("result = %+v", result)
	}
	if len(calls) != 2 {
		t.Fatalf("commands = %v", calls)
	}
	if len(calls[0]) != 2 || calls[0][1] != "bundle" {
		t.Errorf("first command = %v", calls[0])
	}
	build := strings.Join(calls[1], " ")
	for _, want := range []string{"IMAGE_TAG_BASE=quay.io/me/oran-o2ims", "VERSION=dev", "docker-build", "docker-push"} {
		if !strings.Contains(build, want) {
			t.Errorf("build command %q missing %q", build, want)
		}
	}
}

func TestBuildDevBundleErrors(t *testing.T) {
	ctx := context.Background()
	if _, err := BuildDevBundle(ctx, DevBuildOptions{}); err == nil || !strings.Contains(err.Error(), "--repo") {
		t.Errorf("no repo = %v", err)
	}
	if _, err := BuildDevBundle(ctx, DevBuildOptions{RepoDir: t.TempDir()}); err == nil ||
		!strings.Contains(err.Error(), "not look like") {
		t.Errorf("no Makefile = %v", err)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Makefile"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	useBuildSeams(t,
		func(context.Context, string, ...string) error { return errors.New("boom") },
		func(context.Context, string, ...string) (string, error) { return "", errors.New("no git") })
	if _, err := BuildDevBundle(ctx, DevBuildOptions{RepoDir: dir}); err == nil ||
		!strings.Contains(err.Error(), "make bundle: boom") {
		t.Errorf("make failure = %v", err)
	}

	// A missing --image stops a --build.
	useBuildSeams(t,
		func(context.Context, string, ...string) error { return nil },
		func(context.Context, string, ...string) (string, error) { return "", errors.New("no git") })
	if _, err := BuildDevBundle(ctx, DevBuildOptions{RepoDir: dir, Build: true}); err == nil ||
		!strings.Contains(err.Error(), "--build needs --image") {
		t.Errorf("--build without an image = %v", err)
	}

	// Git being unavailable leaves the identity empty, not an error.
	result, err := BuildDevBundle(ctx, DevBuildOptions{RepoDir: dir})
	if err != nil || result.Commit != "" || result.Branch != "" {
		t.Errorf("without git = %+v, %v", result, err)
	}
}

func TestDevBuildLogf(t *testing.T) {
	var got string
	DevBuildOptions{Log: func(line string) { got = line }}.logf("hello %s", "world")
	if got != "hello world" {
		t.Errorf("logged = %q", got)
	}
	DevBuildOptions{}.logf("nothing to log")
}

// TestDefaultBuildCommands exercises the real make and git runners, which the
// other tests replace with seams.
func TestDefaultBuildCommands(t *testing.T) {
	if err := runMake(context.Background(), t.TempDir(), "--version"); err != nil {
		t.Errorf("make --version: %v", err)
	}
	out, err := gitOutput(context.Background(), t.TempDir(), "--version")
	if err != nil || !strings.Contains(out, "git") {
		t.Errorf("git --version = %q, %v", out, err)
	}
}

func TestBuildDevBundleDockerBuildFails(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Makefile"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	useBuildSeams(t,
		func(context.Context, string, ...string) error {
			calls++
			if calls == 2 {
				return errors.New("push denied")
			}
			return nil
		},
		func(context.Context, string, ...string) (string, error) { return "", nil })
	if _, err := BuildDevBundle(context.Background(), DevBuildOptions{
		RepoDir: dir, Image: "quay.io/me/oran-o2ims:dev", Build: true}); err == nil ||
		!strings.Contains(err.Error(), "push denied") {
		t.Errorf("docker-build failure = %v", err)
	}
}
