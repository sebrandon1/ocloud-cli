package cmd

import (
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// TestEveryFlagDocumented fails when a command has a flag that neither
// docs/commands.md nor docs/configuration.md mentions as --name, so the
// reference cannot drift from the binary again.
func TestEveryFlagDocumented(t *testing.T) {
	var docs strings.Builder
	for _, path := range []string{"../docs/commands.md", "../docs/configuration.md"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		docs.Write(raw)
	}
	text := docs.String()

	missing := map[string][]string{}
	var walk func(*cobra.Command)
	walk = func(c *cobra.Command) {
		if c.Hidden || c.Name() == "help" {
			return
		}
		c.LocalFlags().VisitAll(func(f *pflag.Flag) {
			// Match the whole name: --server must not count as documented
			// because --server-type is.
			documented := regexp.MustCompile(`--` + regexp.QuoteMeta(f.Name) + `([^A-Za-z0-9-]|$)`)
			if f.Hidden || f.Name == "help" || documented.MatchString(text) {
				return
			}
			missing["--"+f.Name] = append(missing["--"+f.Name], c.CommandPath())
		})
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(NewRootCommand("test"))

	names := make([]string, 0, len(missing))
	for name := range missing {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		t.Errorf("%s (%s) is not in docs/commands.md or docs/configuration.md", name, strings.Join(missing[name], ", "))
	}
}
