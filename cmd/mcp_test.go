package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMCPToolsReadOnly(t *testing.T) {
	tools := mcpTools(NewRootCommand("test"))
	names := map[string]bool{}
	for _, tool := range tools {
		names[tool.Name] = true
		for _, flag := range tool.Flags {
			switch flag.Name {
			case "confirm", "allow-reboot", "kubeconfig", "context", "ca-file", "output", "file", "out", "token", "password":
				t.Errorf("%s exposes --%s", tool.Name, flag.Name)
			}
		}
	}
	for _, want := range []string{"ocloud_version", "ocloud_provision_status", "ocloud_schema", "ocloud_server_list"} {
		if !names[want] {
			t.Errorf("missing read tool %s", want)
		}
	}
	for _, unwanted := range []string{
		"ocloud_provision_create", "ocloud_server_remove", "ocloud_server_onboard",
		"ocloud_qe_token", "ocloud_spoke_kubeconfig", "ocloud_hub_ca_fetch",
		"ocloud_mcp_serve", "ocloud_completion", "ocloud_server_add",
	} {
		if names[unwanted] {
			t.Errorf("unexpected tool %s", unwanted)
		}
	}
}

func TestMCPToolAnnotations(t *testing.T) {
	for _, tool := range mcpTools(NewRootCommand("test")) {
		if tool.Mutation == "read" && !tool.Idempotent {
			t.Errorf("%s read tool is not idempotent", tool.Name)
		}
		if tool.Mutation == "destructive" && tool.Idempotent && !strings.Contains(tool.Name, "delete") &&
			!strings.Contains(tool.Name, "remove") && !strings.Contains(tool.Name, "power") &&
			!strings.Contains(tool.Name, "teardown") && !strings.Contains(tool.Name, "cleanup") &&
			!strings.Contains(tool.Name, "restore") {
			t.Errorf("%s destructive idempotency looks wrong", tool.Name)
		}
	}
}

func TestMCPServeRequiresPolicyForWrites(t *testing.T) {
	_, err := run(t, "mcp", "serve", "--allow-write")
	if err == nil || !strings.Contains(err.Error(), "--policy") {
		t.Errorf("err = %v", err)
	}
}

func TestMCPServeProtocol(t *testing.T) {
	root := NewRootCommand("test")
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetIn(strings.NewReader("" +
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n"))
	root.SetArgs([]string{"mcp", "serve"})
	if err := root.ExecuteContext(context.Background()); err != nil {
		t.Fatalf("serve: %v\n%s", err, errOut.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("responses = %d: %s", len(lines), out.String())
	}
	var init map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &init); err != nil {
		t.Fatal(err)
	}
	result := init["result"].(map[string]any)
	if result["protocolVersion"] != "2024-11-05" {
		t.Errorf("init = %v", result)
	}
	var list map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &list); err != nil {
		t.Fatal(err)
	}
	tools := list["result"].(map[string]any)["tools"].([]any)
	if len(tools) == 0 {
		t.Error("no tools listed")
	}
}

func TestMCPServeWithPolicyAndAudit(t *testing.T) {
	dir := t.TempDir()
	policy := filepath.Join(dir, "policy.yaml")
	if err := os.WriteFile(policy, []byte("version: v1\nallow:\n  - command: o2.alarms.ack\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	audit := filepath.Join(dir, "audit.jsonl")
	root := NewRootCommand("test")
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetIn(strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n"))
	root.SetArgs([]string{"mcp", "serve", "--allow-write", "--policy", policy, "--audit-file", audit})
	if err := root.ExecuteContext(context.Background()); err != nil {
		t.Fatalf("serve: %v\n%s", err, errOut.String())
	}
	if !strings.Contains(out.String(), "ocloud_o2_alarms_ack") {
		t.Errorf("tools = %s", out.String())
	}
}

func TestRunMCPTool(t *testing.T) {
	stdout, stderr, err := runMCPTool(context.Background(), &options{}, "test", []string{"version"})
	if err != nil {
		t.Fatalf("run: %v\n%s", err, stderr)
	}
	if !strings.Contains(stdout, `"version"`) {
		t.Errorf("stdout = %q", stdout)
	}
}
