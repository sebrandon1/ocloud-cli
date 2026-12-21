package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testTools() []Tool {
	return []Tool{
		{
			Name: "ocloud_version", Command: []string{"version"}, Description: "version",
			Mutation: "read", OpenWorld: false, Idempotent: true,
			Flags: []Flag{{Name: "token", Type: "string", Usage: "test token"}},
		},
		{
			Name: "ocloud_provision_status", Command: []string{"provision", "status"}, Description: "status",
			Mutation: "read", OpenWorld: true, Idempotent: true,
			Flags: []Flag{{Name: "namespace", Type: "string", Usage: "namespace"}},
		},
		{
			Name: "ocloud_provision_create", Command: []string{"provision", "create"}, Description: "create",
			Mutation: "write", OpenWorld: true,
			Flags: []Flag{{Name: "file", Type: "string", Usage: "values", Required: true}},
		},
		{
			Name: "ocloud_server_remove", Command: []string{"server", "remove"}, Description: "remove",
			Mutation: "destructive", OpenWorld: true, HasConfirm: true,
			Flags: []Flag{{Name: "namespace", Type: "string", Usage: "namespace"}},
		},
		{
			Name: "ocloud_server_onboard", Command: []string{"server", "onboard"}, Description: "onboard",
			Mutation: "destructive", OpenWorld: true, HasConfirm: true, HasReboot: true,
		},
	}
}

func testServer(t *testing.T, mutate func(*Options)) (*Server, *bytes.Buffer) {
	t.Helper()
	audit := &bytes.Buffer{}
	opts := Options{
		Tools:     testTools(),
		Audit:     audit,
		Now:       func() time.Time { return time.Unix(1700000000, 0) },
		ErrorCode: func(_ error) string { return "OCM_TEST" },
		ExitCode:  func(error) int { return 1 },
		Executor: func(_ context.Context, tool Tool, _ []string) (string, string, error) {
			return `{"tool":"` + tool.Name + `"}`, "", nil
		},
	}
	if mutate != nil {
		mutate(&opts)
	}
	return NewServer(opts), audit
}

func call(t *testing.T, s *Server, method string, params any) map[string]any {
	t.Helper()
	req := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method}
	if params != nil {
		req["params"] = params
	}
	line, _ := json.Marshal(req)
	var out bytes.Buffer
	if err := s.Serve(context.Background(), strings.NewReader(string(line)+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	var resp map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &resp); err != nil {
		t.Fatalf("response %q: %v", out.String(), err)
	}
	if errObj, ok := resp["error"]; ok {
		t.Fatalf("rpc error: %v", errObj)
	}
	return resp["result"].(map[string]any)
}

func TestLoadPolicy(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) string {
		path := dir + "/policy.yaml"
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	policy, err := LoadPolicy(write("version: v1\nallow:\n  - command: provision.status\n    namespaces: [spoke-*]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if policy.Allow[0].Command != "provision status" {
		t.Errorf("command = %q", policy.Allow[0].Command)
	}
	for _, bad := range []string{
		"version: v2\n",
		"version: v1\nallow:\n  - command: 'provision.*'\n",
		"version: v1\nallow:\n  - command: provision.status\n    namespaces: ['[']\n",
		"version: v1\nallow:\n  - namespaces: [x]\n",
	} {
		if _, err := LoadPolicy(write(bad)); err == nil {
			t.Errorf("accepted policy:\n%s", bad)
		}
	}
}

func TestAuthorize(t *testing.T) {
	policy := &Policy{Version: "v1", Allow: []Grant{
		{Command: "provision status", Namespaces: []string{"spoke-*"}},
		{Command: "o2 alarms ack", Targets: []string{"alarm-*"}},
		{Command: "server remove", Namespaces: []string{"pool-*"}, Destructive: true},
		{Command: "server onboard", Destructive: true},
	}}
	s, _ := testServer(t, func(opts *Options) {
		opts.AllowWrite = true
		opts.Policy = policy
	})
	read := s.tools["ocloud_version"]
	if err := s.authorize(read, nil, nil); err != nil {
		t.Errorf("read denied: %v", err)
	}
	write := s.tools["ocloud_provision_create"]
	if err := s.authorize(write, map[string]any{"file": "x"}, nil); err == nil {
		t.Error("write without grant allowed")
	}
	status := s.tools["ocloud_provision_status"]
	if err := s.authorize(status, map[string]any{"namespace": "spoke-1"}, nil); err != nil {
		t.Errorf("status: %v", err)
	}
	// Use a tool that is in the policy with target constraints.
	targetTool := Tool{Name: "ocloud_o2_alarms_ack", Command: []string{"o2", "alarms", "ack"}, Mutation: "write"}
	s.tools[targetTool.Name] = targetTool
	if err := s.authorize(targetTool, nil, []string{"alarm-1"}); err != nil {
		t.Errorf("target allowed: %v", err)
	}
	if err := s.authorize(targetTool, nil, []string{"other-1"}); err == nil {
		t.Error("target outside policy allowed")
	}
	remove := s.tools["ocloud_server_remove"]
	if err := s.authorize(remove, map[string]any{"namespace": "pool-a"}, []string{"server-a"}); err == nil {
		t.Error("destructive without allowDestructive allowed")
	}
	policy.AllowDestructive = true
	if err := s.authorize(remove, map[string]any{"namespace": "pool-a"}, []string{"server-a"}); err != nil {
		t.Errorf("destructive with grant: %v", err)
	}
	onboard := s.tools["ocloud_server_onboard"]
	if err := s.authorize(onboard, nil, nil); err != nil {
		t.Errorf("destructive with an unconstrained grant: %v", err)
	}
}

func TestAuthorizeRequiresAllowWrite(t *testing.T) {
	s, _ := testServer(t, func(opts *Options) {
		opts.Policy = &Policy{Version: "v1", Allow: []Grant{{Command: "provision create"}}}
	})
	write := s.tools["ocloud_provision_create"]
	if err := s.authorize(write, map[string]any{"file": "x"}, nil); err == nil {
		t.Error("write allowed without --allow-write")
	}
	s.allowWrite = true
	s.policy = nil
	if err := s.authorize(write, map[string]any{"file": "x"}, nil); err == nil {
		t.Error("write allowed without policy")
	}
}

func TestToolSchemaAndAnnotations(t *testing.T) {
	s, _ := testServer(t, nil)
	result := call(t, s, "tools/list", nil)
	tools := result["tools"].([]any)
	var names []string
	for _, raw := range tools {
		tool := raw.(map[string]any)
		names = append(names, tool["name"].(string))
		annotations := tool["annotations"].(map[string]any)
		if tool["name"] == "ocloud_version" {
			if annotations["readOnlyHint"] != true || annotations["destructiveHint"] != false {
				t.Errorf("version annotations = %v", annotations)
			}
		}
		schema := tool["inputSchema"].(map[string]any)
		props := schema["properties"].(map[string]any)
		flags := props["flags"].(map[string]any)
		flagProps := flags["properties"].(map[string]any)
		if _, ok := flagProps["confirm"]; ok {
			t.Errorf("%s exposes --confirm", tool["name"])
		}
	}
	joined := strings.Join(names, ",")
	for _, want := range []string{"ocloud_version", "ocloud_provision_status"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %s in %s", want, joined)
		}
	}
	for _, unwanted := range []string{"ocloud_provision_create", "ocloud_server_remove", "ocloud_server_onboard"} {
		if strings.Contains(joined, unwanted) {
			t.Errorf("write tool %s exposed by default", unwanted)
		}
	}
}

func TestToolsListWithPolicy(t *testing.T) {
	s, _ := testServer(t, func(opts *Options) {
		opts.AllowWrite = true
		opts.Policy = &Policy{Version: "v1", Allow: []Grant{{Command: "provision create"}}}
	})
	result := call(t, s, "tools/list", nil)
	tools := result["tools"].([]any)
	found := false
	for _, raw := range tools {
		if raw.(map[string]any)["name"] == "ocloud_provision_create" {
			found = true
		}
	}
	if !found {
		t.Error("granted write tool not listed")
	}
}

func TestToolCallAndAuditRedaction(t *testing.T) {
	s, audit := testServer(t, nil)
	result := call(t, s, "tools/call", map[string]any{
		"name": "ocloud_version",
		"arguments": map[string]any{
			"flags": map[string]any{"token": "super-secret"},
		},
	})
	if result["isError"] != false {
		t.Errorf("result = %v", result)
	}
	if strings.Contains(audit.String(), "super-secret") || !strings.Contains(audit.String(), "[REDACTED]") {
		t.Errorf("audit = %s", audit.String())
	}
	if !strings.Contains(audit.String(), `"decision":"allow"`) {
		t.Errorf("audit = %s", audit.String())
	}
}

func TestToolCallDeniedAndUnknown(t *testing.T) {
	s, audit := testServer(t, func(opts *Options) {
		opts.AllowWrite = true
		opts.Policy = &Policy{Version: "v1", AllowDestructive: true, Allow: []Grant{{Command: "server remove", Namespaces: []string{"pool-*"}, Destructive: true}}}
	})
	result := call(t, s, "tools/call", map[string]any{
		"name":      "ocloud_server_remove",
		"arguments": map[string]any{"flags": map[string]any{"namespace": "other"}},
	})
	if result["isError"] != true {
		t.Errorf("result = %v", result)
	}
	if !strings.Contains(audit.String(), `"decision":"deny"`) {
		t.Errorf("audit = %s", audit.String())
	}
	req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"nope","arguments":{}}}`
	var out bytes.Buffer
	if err := s.Serve(context.Background(), strings.NewReader(req+"\n"), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "unknown tool") {
		t.Errorf("response = %s", out.String())
	}
}

func TestServeProtocolErrors(t *testing.T) {
	s, _ := testServer(t, nil)
	var out bytes.Buffer
	input := "not json\n" +
		`{"jsonrpc":"2.0","id":1,"method":"bogus"}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2025-01-01"}}` + "\n" +
		`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n"
	if err := s.Serve(context.Background(), strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("responses = %d: %s", len(lines), out.String())
	}
	if !strings.Contains(lines[0], "-32700") || !strings.Contains(lines[1], "-32601") || !strings.Contains(lines[2], "2025-01-01") {
		t.Errorf("responses = %s", out.String())
	}
}

func TestNormalizeFlagsAndCLIArgs(t *testing.T) {
	tool := Tool{
		Name: "t", Command: []string{"server", "onboard"}, Mutation: "destructive",
		HasConfirm: true, HasReboot: true,
		Flags: []Flag{
			{Name: "namespace", Type: "string", Required: true},
			{Name: "count", Type: "int"},
			{Name: "tag", Type: "stringSlice"},
			{Name: "dry-run", Type: "bool"},
		},
	}
	flags, err := normalizeFlags(tool, map[string]any{
		"namespace": "ns", "count": float64(2), "tag": []any{"a", "b"}, "dry-run": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	args := cliArgs(tool, flags, []string{"server-a"})
	joined := strings.Join(args, " ")
	for _, want := range []string{"--namespace ns", "--count 2", "--tag a", "--tag b", "--dry-run", "server-a", "--confirm", "--allow-reboot"} {
		if !strings.Contains(joined, want) {
			t.Errorf("args %q missing %q", joined, want)
		}
	}
	if _, err := normalizeFlags(tool, map[string]any{"namespace": "ns", "bogus": "x"}); err == nil {
		t.Error("unknown flag accepted")
	}
	if _, err := normalizeFlags(tool, map[string]any{"namespace": "ns", "count": 1.5}); err == nil {
		t.Error("fractional integer accepted")
	}
	if _, err := normalizeFlags(tool, map[string]any{}); err == nil {
		t.Error("missing required flag accepted")
	}
}

func TestRedactArguments(t *testing.T) {
	got := RedactArguments(map[string]any{
		"token":       "abc",
		"namespace":   "ns",
		"nested":      map[string]any{"password": "p", "safe": "v"},
		"list":        []string{"a", "b"},
		"apiKeyValue": "k",
	})
	if got["token"] != "[REDACTED]" || got["apiKeyValue"] != "[REDACTED]" {
		t.Errorf("redacted = %v", got)
	}
	nested := got["nested"].(map[string]any)
	if nested["password"] != "[REDACTED]" || nested["safe"] != "v" {
		t.Errorf("nested = %v", nested)
	}
	if got["namespace"] != "ns" {
		t.Errorf("namespace = %v", got["namespace"])
	}
}

func TestToolCallExecutorError(t *testing.T) {
	s, _ := testServer(t, func(opts *Options) {
		opts.Executor = func(context.Context, Tool, []string) (string, string, error) {
			return "", "boom", errors.New("failed")
		}
	})
	result := call(t, s, "tools/call", map[string]any{"name": "ocloud_version", "arguments": map[string]any{}})
	if result["isError"] != true {
		t.Errorf("result = %v", result)
	}
	content := result["content"].([]any)
	if len(content) == 0 {
		t.Fatalf("content = %v", content)
	}
	first := content[0].(map[string]any)
	if !strings.Contains(first["text"].(string), "boom") {
		t.Errorf("content = %v", content)
	}
}

func TestServeNoExecutor(t *testing.T) {
	s, _ := testServer(t, func(opts *Options) { opts.Executor = nil })
	result := call(t, s, "tools/call", map[string]any{"name": "ocloud_version", "arguments": map[string]any{}})
	if result["isError"] != true {
		t.Errorf("result = %v", result)
	}
}
func TestFlagSchemaTypes(t *testing.T) {
	cases := []struct {
		flag Flag
		want string
	}{
		{Flag{Name: "b", Type: "bool"}, "boolean"},
		{Flag{Name: "i", Type: "int"}, "integer"},
		{Flag{Name: "u", Type: "uint32"}, "integer"},
		{Flag{Name: "f", Type: "float64"}, "number"},
		{Flag{Name: "l", Type: "stringArray", Default: "a,b"}, "array"},
		{Flag{Name: "s", Type: "string"}, "string"},
	}
	for _, tc := range cases {
		schema := flagSchema(tc.flag)
		if schema["type"] != tc.want {
			t.Errorf("%s type = %v, want %s", tc.flag.Name, schema["type"], tc.want)
		}
		if tc.flag.Default != "" && schema["default"] != tc.flag.Default {
			t.Errorf("%s default = %v", tc.flag.Name, schema["default"])
		}
	}
}

func TestNewServerDefaults(t *testing.T) {
	s := NewServer(Options{})
	if s.name != "ocloud" || s.audit == nil || s.errorCode == nil || s.exitCode == nil || s.now == nil {
		t.Errorf("defaults not set: %+v", s)
	}
	if s.errorCode(nil) != "" || s.exitCode(nil) != 1 {
		t.Errorf("callbacks = %q %d", s.errorCode(nil), s.exitCode(nil))
	}
}

func TestServeReadError(t *testing.T) {
	s, _ := testServer(t, nil)
	if err := s.Serve(context.Background(), &failingReader{}, io.Discard); err == nil {
		t.Error("reader error not returned")
	}
}

type failingReader struct{}

func (f *failingReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func TestToolCallInvalidParams(t *testing.T) {
	s, _ := testServer(t, nil)
	var out bytes.Buffer
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":"bad"}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"ocloud_version","arguments":{"bogus":1}}}` + "\n"
	if err := s.Serve(context.Background(), strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "-32602") {
		t.Errorf("responses = %s", out.String())
	}
}

func TestNormalizeFlagTypes(t *testing.T) {
	tool := Tool{Name: "t", Flags: []Flag{
		{Name: "b", Type: "bool"},
		{Name: "i", Type: "int"},
		{Name: "f", Type: "float64"},
		{Name: "s", Type: "string"},
		{Name: "a", Type: "stringArray"},
	}}
	flags, err := normalizeFlags(tool, map[string]any{
		"b": true, "i": float64(3), "f": 1.5, "s": "x", "a": "one",
	})
	if err != nil {
		t.Fatal(err)
	}
	args := cliArgs(tool, flags, nil)
	joined := strings.Join(args, " ")
	for _, want := range []string{"--b", "--i 3", "--f 1.5", "--s x", "--a one"} {
		if !strings.Contains(joined, want) {
			t.Errorf("args %q missing %q", joined, want)
		}
	}
	bad := []map[string]any{
		{"b": "true"},
		{"i": "3"},
		{"f": "1.5"},
		{"s": 1},
		{"a": []any{1}},
		{"s": nil},
	}
	for _, raw := range bad {
		if _, err := normalizeFlags(tool, raw); err == nil {
			t.Errorf("accepted %v", raw)
		}
	}
}

func TestToolResultEmpty(t *testing.T) {
	result := toolResult("", "", false)
	content := result["content"].([]map[string]any)
	if len(content) != 1 || content[0]["text"] != "ok" {
		t.Errorf("content = %v", content)
	}
}

func TestListedSensitiveRead(t *testing.T) {
	s, _ := testServer(t, nil)
	tool := Tool{Name: "secret", Mutation: "read", Sensitive: true}
	if s.listed(tool) {
		t.Error("sensitive read tool listed")
	}
}
func TestServeWriterAndScannerErrors(t *testing.T) {
	s, _ := testServer(t, nil)
	line := `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"
	if err := s.Serve(context.Background(), strings.NewReader(line), errWriter{}); err == nil {
		t.Error("writer error not returned")
	}
	huge := strings.Repeat("x", 5*1024*1024)
	if err := s.Serve(context.Background(), strings.NewReader(huge), io.Discard); err == nil {
		t.Error("scanner limit error not returned")
	}
}

type errWriter struct{}

func (errWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestLoadPolicyMissing(t *testing.T) {
	if _, err := LoadPolicy(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("missing policy accepted")
	}
}
func TestServeEmptyLine(t *testing.T) {
	s, _ := testServer(t, nil)
	var out bytes.Buffer
	if err := s.Serve(context.Background(), strings.NewReader("\n\n"), &out); err != nil {
		t.Fatal(err)
	}
	if out.Len() != 0 {
		t.Errorf("output = %q", out.String())
	}
}

func TestToolCallWithoutArguments(t *testing.T) {
	s, _ := testServer(t, nil)
	result := call(t, s, "tools/call", map[string]any{"name": "ocloud_version"})
	if result["isError"] != false {
		t.Errorf("result = %v", result)
	}
}

func TestInitializeBadParams(t *testing.T) {
	s, _ := testServer(t, nil)
	var out bytes.Buffer
	req := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":"bad"}` + "\n"
	if err := s.Serve(context.Background(), strings.NewReader(req), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "2024-11-05") {
		t.Errorf("response = %s", out.String())
	}
}

func TestCLIArgsOmitsFalseBool(t *testing.T) {
	tool := Tool{Name: "t", Command: []string{"x"}, Flags: []Flag{{Name: "flag", Type: "bool"}}}
	args := cliArgs(tool, map[string]any{"flag": false}, nil)
	if strings.Contains(strings.Join(args, " "), "--flag") {
		t.Errorf("args = %v", args)
	}
}

func TestToolCallWriteNotListed(t *testing.T) {
	s, _ := testServer(t, nil)
	var out bytes.Buffer
	req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ocloud_provision_create","arguments":{}}}` + "\n"
	if err := s.Serve(context.Background(), strings.NewReader(req), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "unknown tool") {
		t.Errorf("response = %s", out.String())
	}
}
