package cmd

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// TestSmokeCommandTree renders help for every command in the tree. A broken
// cobra registration (duplicate flag, missing parent, panic in the Long text)
// fails here instead of in a user's shell, and it costs nothing: no hub, no
// network.
func TestSmokeCommandTree(t *testing.T) {
	root := NewRootCommand("v-test")

	var leaves [][]string
	var walk func(c *cobra.Command, path []string)
	walk = func(c *cobra.Command, path []string) {
		if !c.HasSubCommands() {
			leaves = append(leaves, path)
			return
		}
		for _, sub := range c.Commands() {
			walk(sub, append(append([]string{}, path...), sub.Name()))
		}
	}
	walk(root, nil)

	// The tree is wide; a sudden drop means commands stopped being registered.
	if len(leaves) < 30 {
		t.Fatalf("only %d leaf commands; the command tree did not build", len(leaves))
	}
	for _, path := range leaves {
		args := append(append([]string{}, path...), "--help")
		out, err := run(t, args...)
		if err != nil {
			t.Errorf("ocloud %s: %v", strings.Join(args, " "), err)
			continue
		}
		if !strings.Contains(out, "Usage:") {
			t.Errorf("ocloud %s printed no usage:\n%s", strings.Join(args, " "), out)
		}
	}
}

// TestSmokeCompletion checks that the shell completion scripts generate. They
// are part of the shipped binary and easy to break with a command rename.
func TestSmokeCompletion(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "fish"} {
		out, err := run(t, "completion", shell)
		if err != nil {
			t.Errorf("completion %s: %v", shell, err)
			continue
		}
		if len(out) < 100 {
			t.Errorf("completion %s printed %d bytes", shell, len(out))
		}
	}
}

func TestSmokeVersion(t *testing.T) {
	// run() builds the root with the version "test".
	out, err := run(t, "version")
	if err != nil || !strings.Contains(out, "ocloud version test") {
		t.Errorf("version = %q, %v", out, err)
	}
}
