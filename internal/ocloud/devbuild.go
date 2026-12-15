package ocloud

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// DevBuildOptions says how to build a branch's bundle before deploying it.
type DevBuildOptions struct {
	// RepoDir is the oran-o2ims checkout to build from.
	RepoDir string
	// Image is the tag to build and push when Build is set.
	Image string
	// Build runs docker-build and docker-push as well as make bundle.
	Build bool
	Log   func(line string)
}

// DevBuildResult is what a build produced.
type DevBuildResult struct {
	BundleDir string
	Commit    string
	Branch    string
}

// runMake and gitOutput are seams for tests.
var runMake = func(ctx context.Context, dir string, args ...string) error {
	cmd := exec.CommandContext(ctx, "make", args...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	return cmd.Run()
}

var gitOutput = func(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// BuildDevBundle runs `make bundle` in a checkout, and with Build also
// `docker-build docker-push` for Image, then reports the bundle to deploy and
// the commit and branch it was built from.
func BuildDevBundle(ctx context.Context, opts DevBuildOptions) (*DevBuildResult, error) {
	if opts.RepoDir == "" {
		return nil, fmt.Errorf("--repo is required")
	}
	if _, err := os.Stat(filepath.Join(opts.RepoDir, "Makefile")); err != nil {
		return nil, fmt.Errorf("%s does not look like an oran-o2ims checkout: %w", opts.RepoDir, err)
	}
	opts.logf("make bundle in %s", opts.RepoDir)
	if err := runMake(ctx, opts.RepoDir, "bundle"); err != nil {
		return nil, fmt.Errorf("make bundle: %w", err)
	}
	if opts.Build {
		base, tag := splitImageTag(opts.Image)
		if base == "" {
			return nil, fmt.Errorf("--build needs --image")
		}
		opts.logf("docker-build docker-push for %s:%s", base, tag)
		if err := runMake(ctx, opts.RepoDir, "IMAGE_TAG_BASE="+base, "VERSION="+tag,
			"docker-build", "docker-push"); err != nil {
			return nil, fmt.Errorf("building %s:%s: %w", base, tag, err)
		}
	}
	result := &DevBuildResult{BundleDir: filepath.Join(opts.RepoDir, "bundle")}
	if commit, err := gitOutput(ctx, opts.RepoDir, "rev-parse", "HEAD"); err == nil {
		result.Commit = strings.TrimSpace(commit)
	} else {
		opts.logf("reading the commit: %v", err)
	}
	if branch, err := gitOutput(ctx, opts.RepoDir, "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
		result.Branch = strings.TrimSpace(branch)
	} else {
		opts.logf("reading the branch: %v", err)
	}
	return result, nil
}

// splitImageTag splits quay.io/me/oran-o2ims:dev into its repository and tag.
// A tagless image takes "latest", as docker does.
func splitImageTag(image string) (string, string) {
	slash := strings.LastIndex(image, "/")
	colon := strings.LastIndex(image, ":")
	if colon > slash {
		return image[:colon], image[colon+1:]
	}
	if image == "" {
		return "", ""
	}
	return image, "latest"
}

// logf writes a progress line when a logger is set.
func (o DevBuildOptions) logf(format string, args ...any) {
	if o.Log != nil {
		o.Log(fmt.Sprintf(format, args...))
	}
}
