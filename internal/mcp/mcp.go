// Package mcp implements a small, default-deny Model Context Protocol
// server. It exposes command metadata as tools and never lets a model pass a
// confirmation flag or choose a kubeconfig.
package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sebrandon1/go-toolbox/yamlx"

	"github.com/sebrandon1/ocloud-cli/internal/schema"
)

// ErrPolicyDenied is returned when a tool call has no matching grant.
var ErrPolicyDenied = errors.New("MCP policy denied the operation")

// Flag is one tool argument.
type Flag struct {
	Name     string `json:"name" yaml:"name"`
	Type     string `json:"type" yaml:"type"`
	Usage    string `json:"usage" yaml:"usage"`
	Default  string `json:"default,omitempty" yaml:"default,omitempty"`
	Required bool   `json:"required,omitempty" yaml:"required,omitempty"`
}

// Tool is one MCP tool generated from command metadata.
type Tool struct {
	Name        string
	Command     []string
	Description string
	Mutation    string
	Flags       []Flag
	Args        string
	Sensitive   bool
	Idempotent  bool
	OpenWorld   bool
	HasConfirm  bool
	HasReboot   bool
}

// Policy is a default-deny allowlist. A write needs an exact command grant;
// a destructive write also needs allowDestructive and a destructive grant.
type Policy struct {
	Version          string  `json:"version" yaml:"version"`
	Allow            []Grant `json:"allow" yaml:"allow"`
	AllowDestructive bool    `json:"allowDestructive" yaml:"allowDestructive"`
}

// Grant authorizes one command, optionally constrained to namespaces and
// targets. Patterns use path.Match syntax; a grant with no constraints allows
// any target for that command.
type Grant struct {
	Command     string   `json:"command" yaml:"command"`
	Namespaces  []string `json:"namespaces,omitempty" yaml:"namespaces,omitempty"`
	Targets     []string `json:"targets,omitempty" yaml:"targets,omitempty"`
	Destructive bool     `json:"destructive,omitempty" yaml:"destructive,omitempty"`
}

// LoadPolicy reads and validates a policy file.
func LoadPolicy(file string) (*Policy, error) {
	var policy Policy
	if err := yamlx.LoadFile(file, &policy); err != nil {
		return nil, err
	}
	if policy.Version != "v1" {
		return nil, fmt.Errorf("policy version must be v1")
	}
	for i := range policy.Allow {
		grant := &policy.Allow[i]
		grant.Command = NormalizeCommand(grant.Command)
		if grant.Command == "" {
			return nil, fmt.Errorf("policy grant %d has no command", i)
		}
		if strings.Contains(grant.Command, "*") {
			return nil, fmt.Errorf("policy grant %q must name one exact command", grant.Command)
		}
		for _, pattern := range append(append([]string{}, grant.Namespaces...), grant.Targets...) {
			if _, err := path.Match(pattern, ""); err != nil {
				return nil, fmt.Errorf("policy grant %q has invalid pattern %q: %w", grant.Command, pattern, err)
			}
		}
	}
	return &policy, nil
}

// NormalizeCommand turns "provision.create" into "provision create".
func NormalizeCommand(command string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(command, ".", " ")), " ")
}

// AuditRecord is one redacted MCP call record.
type AuditRecord struct {
	Time       string         `json:"time" yaml:"time"`
	Tool       string         `json:"tool" yaml:"tool"`
	Command    string         `json:"command" yaml:"command"`
	Arguments  map[string]any `json:"arguments,omitempty" yaml:"arguments,omitempty"`
	Args       []string       `json:"args,omitempty" yaml:"args,omitempty"`
	Decision   string         `json:"decision" yaml:"decision"`
	DurationMS int64          `json:"durationMs" yaml:"durationMs"`
	ExitCode   int            `json:"exitCode" yaml:"exitCode"`
	ErrorCode  string         `json:"errorCode,omitempty" yaml:"errorCode,omitempty"`
}

// Executor runs a tool. The arguments are CLI arguments, never a shell line.
type Executor func(ctx context.Context, tool Tool, args []string) (stdout, stderr string, err error)

// Options configures a Server.
type Options struct {
	Tools      []Tool
	AllowWrite bool
	Policy     *Policy
	Executor   Executor
	Audit      io.Writer
	ServerName string
	Version    string
	ErrorCode  func(error) string
	ExitCode   func(error) int
	Now        func() time.Time
}

// Server is an MCP stdio server.
type Server struct {
	tools      map[string]Tool
	allowWrite bool
	policy     *Policy
	exec       Executor
	audit      io.Writer
	name       string
	version    string
	errorCode  func(error) string
	exitCode   func(error) int
	now        func() time.Time
}

// NewServer builds a server. Tools are indexed by name.
func NewServer(opts Options) *Server {
	s := &Server{
		tools:      map[string]Tool{},
		allowWrite: opts.AllowWrite,
		policy:     opts.Policy,
		exec:       opts.Executor,
		audit:      opts.Audit,
		name:       opts.ServerName,
		version:    opts.Version,
		errorCode:  opts.ErrorCode,
		exitCode:   opts.ExitCode,
		now:        opts.Now,
	}
	if s.audit == nil {
		s.audit = io.Discard
	}
	if s.name == "" {
		s.name = "ocloud"
	}
	if s.errorCode == nil {
		s.errorCode = func(error) string { return "" }
	}
	if s.exitCode == nil {
		s.exitCode = func(error) int { return 1 }
	}
	if s.now == nil {
		s.now = time.Now
	}
	for _, tool := range opts.Tools {
		s.tools[tool.Name] = tool
	}
	return s
}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Serve reads newline-delimited JSON-RPC messages until EOF.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(out)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req request
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = enc.Encode(response{JSONRPC: "2.0", ID: json.RawMessage("null"),
				Error: &rpcError{Code: -32700, Message: "parse error"}})
			continue
		}
		if len(req.ID) == 0 {
			// Notifications, including notifications/initialized, get no reply.
			continue
		}
		result, rpcErr := s.handle(ctx, req)
		resp := response{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rpcErr}
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func (s *Server) handle(ctx context.Context, req request) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		protocol := "2024-11-05"
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(req.Params) > 0 && json.Unmarshal(req.Params, &params) == nil && params.ProtocolVersion != "" {
			protocol = params.ProtocolVersion
		}
		return map[string]any{
			"protocolVersion": protocol,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": s.name, "version": s.version},
			"instructions":    "Read-only tools are available by default. Writes need --allow-write and an exact policy grant; destructive writes need a separate grant.",
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": s.toolDescriptors()}, nil
	case "tools/call":
		return s.call(ctx, req.Params)
	}
	return nil, &rpcError{Code: -32601, Message: "method not found"}
}

func (s *Server) toolDescriptors() []map[string]any {
	tools := s.allowedTools()
	out := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		out = append(out, map[string]any{
			"name":        tool.Name,
			"description": tool.Description,
			"inputSchema": toolSchema(tool),
			"annotations": map[string]any{
				"title":           tool.Description,
				"readOnlyHint":    tool.Mutation == "read",
				"destructiveHint": tool.Mutation == "destructive",
				"idempotentHint":  tool.Idempotent,
				"openWorldHint":   tool.OpenWorld,
			},
		})
	}
	return out
}

func toolSchema(tool Tool) map[string]any {
	properties := map[string]any{}
	var required []string
	for _, flag := range tool.Flags {
		properties[flag.Name] = flagSchema(flag)
		if flag.Required {
			required = append(required, flag.Name)
		}
	}
	flags := map[string]any{
		"type":                 "object",
		"properties":           properties,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		flags["required"] = required
	}
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"args": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "positional arguments " + tool.Args,
			},
			"flags": flags,
		},
		"additionalProperties": false,
	}
}

func flagSchema(flag Flag) map[string]any {
	schema := schema.TypeSchema(flag.Type)
	schema["description"] = flag.Usage
	if flag.Default != "" {
		schema["default"] = flag.Default
	}
	return schema
}

func (s *Server) allowedTools() []Tool {
	names := make([]string, 0, len(s.tools))
	for name := range s.tools {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]Tool, 0, len(names))
	for _, name := range names {
		tool := s.tools[name]
		if s.listed(tool) {
			out = append(out, tool)
		}
	}
	return out
}

func (s *Server) listed(tool Tool) bool {
	if tool.Sensitive {
		return false
	}
	if tool.Mutation == "read" {
		return true
	}
	if !s.allowWrite || s.policy == nil {
		return false
	}
	grant := s.grant(tool)
	if grant == nil {
		return false
	}
	if tool.Mutation == "destructive" && (!s.policy.AllowDestructive || !grant.Destructive) {
		return false
	}
	return true
}

func (s *Server) grant(tool Tool) *Grant {
	if s.policy == nil {
		return nil
	}
	command := NormalizeCommand(strings.Join(tool.Command, " "))
	for i := range s.policy.Allow {
		if s.policy.Allow[i].Command == command {
			return &s.policy.Allow[i]
		}
	}
	return nil
}

func (s *Server) call(ctx context.Context, raw json.RawMessage) (any, *rpcError) {
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, &rpcError{Code: -32602, Message: "invalid tools/call params"}
	}
	tool, ok := s.tools[params.Name]
	if !ok || !s.listed(tool) {
		return nil, &rpcError{Code: -32602, Message: "unknown tool " + params.Name}
	}
	var call struct {
		Flags map[string]any `json:"flags"`
		Args  []string       `json:"args"`
	}
	if len(params.Arguments) > 0 {
		dec := json.NewDecoder(strings.NewReader(string(params.Arguments)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&call); err != nil {
			return nil, &rpcError{Code: -32602, Message: "invalid tool arguments: " + err.Error()}
		}
	}
	flags, err := normalizeFlags(tool, call.Flags)
	if err != nil {
		return nil, &rpcError{Code: -32602, Message: err.Error()}
	}
	start := s.now()
	decision := "allow"
	if err := s.authorize(tool, flags, call.Args); err != nil {
		decision = "deny"
		s.auditCall(tool, flags, call.Args, decision, start, err)
		return toolResult("", err.Error(), true), nil
	}
	args := cliArgs(tool, flags, call.Args)
	if s.exec == nil {
		err := fmt.Errorf("no executor configured")
		s.auditCall(tool, flags, call.Args, decision, start, err)
		return toolResult("", err.Error(), true), nil
	}
	stdout, stderr, err := s.exec(ctx, tool, args)
	s.auditCall(tool, flags, call.Args, decision, start, err)
	if err != nil {
		text := stderr
		if text == "" {
			text = err.Error()
		}
		return toolResult(stdout, text, true), nil
	}
	return toolResult(stdout, stderr, false), nil
}

func toolResult(stdout, stderr string, isError bool) map[string]any {
	content := []map[string]any{}
	if stdout != "" {
		content = append(content, map[string]any{"type": "text", "text": stdout})
	}
	if stderr != "" {
		content = append(content, map[string]any{"type": "text", "text": stderr})
	}
	if len(content) == 0 {
		content = append(content, map[string]any{"type": "text", "text": "ok"})
	}
	return map[string]any{"content": content, "isError": isError}
}

func (s *Server) authorize(tool Tool, flags map[string]any, args []string) error {
	if tool.Mutation == "read" {
		if tool.Sensitive {
			return fmt.Errorf("%w: %s is sensitive", ErrPolicyDenied, tool.Name)
		}
		return nil
	}
	if !s.allowWrite {
		return fmt.Errorf("%w: start the server with --allow-write", ErrPolicyDenied)
	}
	grant := s.grant(tool)
	if grant == nil {
		return fmt.Errorf("%w: no grant for %s", ErrPolicyDenied, strings.Join(tool.Command, " "))
	}
	if tool.Mutation == "destructive" && (s.policy == nil || !s.policy.AllowDestructive || !grant.Destructive) {
		return fmt.Errorf("%w: %s is destructive", ErrPolicyDenied, strings.Join(tool.Command, " "))
	}
	if len(grant.Namespaces) > 0 {
		namespace := flagString(flags, "namespace")
		if namespace == "" || !matches(grant.Namespaces, namespace) {
			return fmt.Errorf("%w: namespace %q is not allowed", ErrPolicyDenied, namespace)
		}
	}
	if len(grant.Targets) > 0 {
		target := flagString(flags, "name")
		if target == "" {
			target = flagString(flags, "cluster")
		}
		if target == "" {
			target = flagString(flags, "pool")
		}
		if target == "" && len(args) > 0 {
			target = args[0]
		}
		if target == "" || !matches(grant.Targets, target) {
			return fmt.Errorf("%w: target %q is not allowed", ErrPolicyDenied, target)
		}
	}
	return nil
}

func matches(patterns []string, value string) bool {
	for _, pattern := range patterns {
		if ok, _ := path.Match(pattern, value); ok {
			return true
		}
	}
	return false
}

func flagString(flags map[string]any, name string) string {
	value, _ := flags[name].(string)
	return value
}

func normalizeFlags(tool Tool, raw map[string]any) (map[string]any, error) {
	allowed := map[string]Flag{}
	for _, flag := range tool.Flags {
		allowed[flag.Name] = flag
	}
	out := map[string]any{}
	for name, value := range raw {
		flag, ok := allowed[name]
		if !ok {
			return nil, fmt.Errorf("flag --%s is not available on %s", name, tool.Name)
		}
		if value == nil {
			return nil, fmt.Errorf("flag --%s has no value", name)
		}
		switch flag.Type {
		case "bool":
			v, ok := value.(bool)
			if !ok {
				return nil, fmt.Errorf("flag --%s must be a boolean", name)
			}
			out[name] = v
		case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64":
			v, ok := value.(float64)
			if !ok || v != float64(int64(v)) {
				return nil, fmt.Errorf("flag --%s must be an integer", name)
			}
			out[name] = int64(v)
		case "float32", "float64":
			v, ok := value.(float64)
			if !ok {
				return nil, fmt.Errorf("flag --%s must be a number", name)
			}
			out[name] = v
		case "stringSlice", "stringArray":
			switch v := value.(type) {
			case string:
				out[name] = []string{v}
			case []any:
				items := make([]string, 0, len(v))
				for _, item := range v {
					s, ok := item.(string)
					if !ok {
						return nil, fmt.Errorf("flag --%s must be a string array", name)
					}
					items = append(items, s)
				}
				out[name] = items
			default:
				return nil, fmt.Errorf("flag --%s must be a string array", name)
			}
		default:
			v, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("flag --%s must be a string", name)
			}
			out[name] = v
		}
	}
	for _, flag := range tool.Flags {
		if flag.Required {
			if _, ok := out[flag.Name]; !ok {
				return nil, fmt.Errorf("flag --%s is required", flag.Name)
			}
		}
	}
	return out, nil
}

func cliArgs(tool Tool, flags map[string]any, positional []string) []string {
	args := append([]string{}, tool.Command...)
	names := make([]string, 0, len(flags))
	for name := range flags {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		value := flags[name]
		switch v := value.(type) {
		case bool:
			if v {
				args = append(args, "--"+name)
			}
		case int64:
			args = append(args, "--"+name, strconv.FormatInt(v, 10))
		case float64:
			args = append(args, "--"+name, strconv.FormatFloat(v, 'g', -1, 64))
		case string:
			args = append(args, "--"+name, v)
		case []string:
			for _, item := range v {
				args = append(args, "--"+name, item)
			}
		}
	}
	args = append(args, positional...)
	if tool.Mutation == "destructive" {
		if tool.HasConfirm {
			args = append(args, "--confirm")
		}
		if tool.HasReboot {
			args = append(args, "--allow-reboot")
		}
	}
	return args
}

func (s *Server) auditCall(tool Tool, flags map[string]any, args []string, decision string, start time.Time, err error) {
	record := AuditRecord{
		Time:       s.now().UTC().Format(time.RFC3339),
		Tool:       tool.Name,
		Command:    strings.Join(tool.Command, " "),
		Arguments:  RedactArguments(flags),
		Args:       args,
		Decision:   decision,
		DurationMS: s.now().Sub(start).Milliseconds(),
		ExitCode:   s.exitCode(err),
		ErrorCode:  s.errorCode(err),
	}
	data, marshalErr := json.Marshal(record)
	if marshalErr != nil {
		return
	}
	_, _ = fmt.Fprintln(s.audit, string(data))
}

var sensitiveKeyParts = []string{"token", "password", "secret", "kubeconfig", "credential", "auth", "key"}

// RedactArguments copies arguments with credential-like values removed.
func RedactArguments(flags map[string]any) map[string]any {
	out := make(map[string]any, len(flags))
	for key, value := range flags {
		lower := strings.ToLower(key)
		sensitive := false
		for _, part := range sensitiveKeyParts {
			if strings.Contains(lower, part) {
				sensitive = true
				break
			}
		}
		if sensitive {
			out[key] = "[REDACTED]"
			continue
		}
		switch v := value.(type) {
		case map[string]any:
			out[key] = RedactArguments(v)
		case []string:
			out[key] = append([]string(nil), v...)
		default:
			out[key] = value
		}
	}
	return out
}
