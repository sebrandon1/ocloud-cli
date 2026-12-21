package cmd

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestSchemaCommand(t *testing.T) {
	out := mustRun(t, "schema", "provision.create")
	var env SchemaEnvelope
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("schema: %v\n%s", err, out)
	}
	if env.Schema != "ocloud/v1" || env.Kind != "CommandSchema" || env.Command == nil {
		t.Fatalf("envelope = %+v", env)
	}
	if env.Command.Path != "provision create" || env.Command.Mutation != MutationWrite {
		t.Errorf("command = %+v", env.Command)
	}
	if len(env.ExitCodes) == 0 || len(env.ErrorCodes) < 15 {
		t.Errorf("contract tables missing: %d exits, %d errors", len(env.ExitCodes), len(env.ErrorCodes))
	}
	var globals []string
	for _, flag := range env.Command.Flags {
		if flag.Global {
			globals = append(globals, flag.Name)
		}
	}
	for _, want := range []string{"kubeconfig", "context", "ca-file", "output", "verbose"} {
		found := false
		for _, name := range globals {
			if name == want {
				found = true
			}
		}
		if !found {
			t.Errorf("global flag %s missing from %v", want, globals)
		}
	}
}

func TestSchemaJSONSchema(t *testing.T) {
	out := mustRun(t, "schema", "provision.create", "--format", "jsonschema")
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["$schema"] != "https://json-schema.org/draft/2020-12/schema" {
		t.Errorf("schema = %v", doc["$schema"])
	}
	x, ok := doc["x-ocloud"].(map[string]any)
	if !ok || x["path"] != "provision create" || x["mutation"] != string(MutationWrite) {
		t.Errorf("x-ocloud = %v", doc["x-ocloud"])
	}
	flags := doc["properties"].(map[string]any)["flags"].(map[string]any)
	if _, ok := flags["properties"].(map[string]any)["file"]; !ok {
		t.Error("file flag missing from JSON Schema")
	}
	full := mustRun(t, "schema", "--format", "jsonschema")
	var all map[string]any
	if err := json.Unmarshal([]byte(full), &all); err != nil {
		t.Fatal(err)
	}
	if len(all["oneOf"].([]any)) < 100 {
		t.Errorf("oneOf has %d commands", len(all["oneOf"].([]any)))
	}
}

func TestSchemaUnknownCommand(t *testing.T) {
	_, err := run(t, "schema", "no.such.command")
	if err == nil || ErrorCodeOf(err) != string(CodeNotFound) {
		t.Errorf("err = %v (%s)", err, ErrorCodeOf(err))
	}
}

func TestSchemaCoversEveryCommand(t *testing.T) {
	root := NewRootCommand("test")
	infos := allCommandInfos(root)
	if len(infos) < 100 {
		t.Fatalf("only %d commands described", len(infos))
	}
	seen := map[string]bool{}
	for _, info := range infos {
		seen[info.Path] = true
		if len(info.OutputModes) == 0 || info.Mutation == "" {
			t.Errorf("%s: missing output modes or mutation", info.Path)
		}
		if len(info.ErrorCodes) < 15 || len(info.ExitCodes) != 7 {
			t.Errorf("%s: incomplete contract", info.Path)
		}
	}
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		if !cmd.Hidden && cmd.Name() != "help" && !seen[commandPath(cmd)] {
			t.Errorf("%s missing from schema", commandPath(cmd))
		}
		for _, sub := range cmd.Commands() {
			walk(sub)
		}
	}
	walk(root)
}

func TestSchemaTextOnlyAndSensitive(t *testing.T) {
	root := NewRootCommand("test")
	for _, path := range []string{"qe token", "provision logs", "mcp serve", "completion"} {
		info := commandInfo(findCommand(root, path))
		if !info.TextOnly {
			t.Errorf("%s should be text-only", path)
		}
	}
	for _, path := range []string{"qe token", "spoke kubeconfig", "hub ca fetch", "o2 login", "ztp backup"} {
		info := commandInfo(findCommand(root, path))
		if !info.Sensitive {
			t.Errorf("%s should be sensitive", path)
		}
	}
}

func TestSchemaYAML(t *testing.T) {
	out := mustRun(t, "schema", "version", "-o", "yaml")
	if !strings.Contains(out, "schema: ocloud/v1") || !strings.Contains(out, "path: version") {
		t.Errorf("yaml = %s", out)
	}
}
