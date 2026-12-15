package cmd

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// placeholder matches a value the reader supplies, such as <uuid>. It is
// removed before the shell-syntax check so the angle bracket is not mistaken
// for a redirect.
var placeholder = regexp.MustCompile(`<[^>]*>`)

// exampleLines splits a command's Example block into the lines a reader would
// paste, trimmed of the cosmetic indent cobra prints verbatim.
func exampleLines(c *cobra.Command) []string {
	var lines []string
	for _, line := range strings.Split(c.Example, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// documentedCommands walks the tree the way the help menus present it, so the
// tests below cover every page a user can reach. help and completion are cobra
// and go-toolbox output, not ours to annotate, and a hidden command has no page.
func documentedCommands() []*cobra.Command {
	var cmds []*cobra.Command
	var walk func(*cobra.Command)
	walk = func(c *cobra.Command) {
		if c.Hidden || c.Name() == "help" || c.Name() == "completion" {
			return
		}
		cmds = append(cmds, c)
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(NewRootCommand("test"))
	return cmds
}

// TestEveryCommandHasExample fails when a help page has no Examples block, so a
// new command cannot ship with only a one-line summary.
func TestEveryCommandHasExample(t *testing.T) {
	var missing []string
	for _, c := range documentedCommands() {
		if len(exampleLines(c)) == 0 {
			missing = append(missing, c.CommandPath())
		}
	}
	sort.Strings(missing)
	for _, path := range missing {
		t.Errorf("%s has no Example", path)
	}
}

// exampleProblem runs one example line back through the command tree and
// returns what is wrong with it, or "" when it would run as typed. A group page
// shows its main subcommand; a leaf page shows itself.
func exampleProblem(root, page *cobra.Command, line string) string {
	// Shell syntax is stripped of the placeholders first, so the angle bracket
	// of <uuid> is not read as a redirect. An example is pasted as typed, and a
	// pipeline or comment would not be.
	for _, forbidden := range []string{"|", "$(", ";", " #", ">"} {
		if strings.Contains(placeholder.ReplaceAllString(line, ""), forbidden) {
			return fmt.Sprintf("contains %q; keep examples to one plain command", forbidden)
		}
	}

	fields := strings.Fields(line)
	if len(fields) < 2 || fields[0] != "ocloud" {
		return "does not start with the ocloud binary"
	}

	target, rest, err := root.Find(fields[1:])
	if err != nil {
		return fmt.Sprintf("does not resolve: %v", err)
	}
	if !strings.HasPrefix(target.CommandPath(), page.CommandPath()) {
		return fmt.Sprintf("resolves to %s, which is not in that command", target.CommandPath())
	}
	if err := target.ParseFlags(rest); err != nil {
		return fmt.Sprintf("has a flag the command does not take: %v", err)
	}
	if target.Args != nil {
		if err := target.Args(target, target.Flags().Args()); err != nil {
			return fmt.Sprintf("has the wrong arguments: %v", err)
		}
	}
	return ""
}

// TestExampleCommandsParse applies exampleProblem to every example, so a renamed
// flag or a misspelled subcommand fails here instead of in a reader's shell.
func TestExampleCommandsParse(t *testing.T) {
	root := NewRootCommand("test")
	for _, page := range documentedCommands() {
		for _, line := range exampleLines(page) {
			if problem := exampleProblem(root, page, line); problem != "" {
				t.Errorf("%s: example %q %s", page.CommandPath(), line, problem)
			}
		}
	}
}

// TestExampleProblemCatchesMistakes keeps the check itself honest: each case
// below is what the guard exists to reject, so a guard that stopped rejecting
// them would fail here rather than let the tree pass.
func TestExampleProblemCatchesMistakes(t *testing.T) {
	root := NewRootCommand("test")
	devDeploy, _, err := root.Find([]string{"hub", "dev-deploy"})
	if err != nil {
		t.Fatal(err)
	}
	narShow, _, err := root.Find([]string{"nar", "show"})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		page *cobra.Command
		line string
	}{
		{"unknown flag", devDeploy, "ocloud hub dev-deploy --image quay.io/me/dev --bunlde ./bundle"},
		{"misspelled subcommand", devDeploy, "ocloud hub dev-deploi --image quay.io/me/dev"},
		{"missing argument", narShow, "ocloud nar show"},
		{"example for another command", devDeploy, "ocloud hub info"},
		{"pipeline", devDeploy, "ocloud hub dev-deploy --image quay.io/me/dev | head"},
		{"comment", devDeploy, "ocloud hub dev-deploy --image quay.io/me/dev # dev build"},
		{"redirect", devDeploy, "ocloud hub dev-deploy --image quay.io/me/dev > out.txt"},
		{"no binary", devDeploy, "hub dev-deploy --image quay.io/me/dev"},
	} {
		if problem := exampleProblem(root, tc.page, tc.line); problem == "" {
			t.Errorf("%s: %q passed the check but should not have", tc.name, tc.line)
		}
	}

	if problem := exampleProblem(root, devDeploy,
		"ocloud hub dev-deploy --image quay.io/me/oran-o2ims:dev --bundle ./bundle --dry-run"); problem != "" {
		t.Errorf("a good example was rejected: %s", problem)
	}
	// The placeholder's angle bracket must not read as a redirect.
	if problem := exampleProblem(root, narShow, "ocloud nar show <request>"); problem != "" {
		t.Errorf("a placeholder was rejected: %s", problem)
	}
}

// TestExamplesAreDocumented keeps the help menus and docs/commands.md from
// drifting: every line the help prints is also in the reference, which is where
// a reader looks when the help is not at hand.
func TestExamplesAreDocumented(t *testing.T) {
	raw, err := os.ReadFile("../docs/commands.md")
	if err != nil {
		t.Fatal(err)
	}
	docs := string(raw)

	var missing []string
	for _, c := range documentedCommands() {
		for _, line := range exampleLines(c) {
			if !strings.Contains(docs, line) {
				missing = append(missing, c.CommandPath()+": "+line)
			}
		}
	}
	sort.Strings(missing)
	for _, entry := range missing {
		t.Errorf("not in docs/commands.md: %s", entry)
	}
}
