package cmd

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/sebrandon1/ocloud-cli/internal/schema"
)

// Mutation classifies what a command does to the cluster or the local host.
type Mutation string

// Mutation classes, ordered from safest to most dangerous.
const (
	MutationRead        Mutation = "read"
	MutationWrite       Mutation = "write"
	MutationDestructive Mutation = "destructive"
)

// FlagInfo describes one command-line flag.
type FlagInfo struct {
	Name      string `json:"name" yaml:"name"`
	Shorthand string `json:"shorthand,omitempty" yaml:"shorthand,omitempty"`
	Type      string `json:"type" yaml:"type"`
	Default   string `json:"default,omitempty" yaml:"default,omitempty"`
	Usage     string `json:"usage" yaml:"usage"`
	Required  bool   `json:"required,omitempty" yaml:"required,omitempty"`
	Global    bool   `json:"global,omitempty" yaml:"global,omitempty"`
}

// CommandInfo is the versioned, machine-readable description of a command.
type CommandInfo struct {
	Path        string      `json:"path" yaml:"path"`
	Use         string      `json:"use" yaml:"use"`
	Args        string      `json:"args,omitempty" yaml:"args,omitempty"`
	Short       string      `json:"short" yaml:"short"`
	Group       bool        `json:"group,omitempty" yaml:"group,omitempty"`
	Mutation    Mutation    `json:"mutation" yaml:"mutation"`
	Sensitive   bool        `json:"sensitive,omitempty" yaml:"sensitive,omitempty"`
	TextOnly    bool        `json:"textOnly,omitempty" yaml:"textOnly,omitempty"`
	OutputModes []string    `json:"outputModes" yaml:"outputModes"`
	Examples    []string    `json:"examples,omitempty" yaml:"examples,omitempty"`
	Flags       []FlagInfo  `json:"flags,omitempty" yaml:"flags,omitempty"`
	Subcommands []string    `json:"subcommands,omitempty" yaml:"subcommands,omitempty"`
	ExitCodes   []int       `json:"exitCodes" yaml:"exitCodes"`
	ErrorCodes  []ErrorCode `json:"errorCodes" yaml:"errorCodes"`
}

// SchemaEnvelope is the ocloud/v1 document `ocloud schema` prints.
type SchemaEnvelope struct {
	Schema     string          `json:"schema" yaml:"schema"`
	Kind       string          `json:"kind" yaml:"kind"`
	Command    *CommandInfo    `json:"command,omitempty" yaml:"command,omitempty"`
	Commands   []CommandInfo   `json:"commands,omitempty" yaml:"commands,omitempty"`
	ExitCodes  []ExitCodeInfo  `json:"exitCodes" yaml:"exitCodes"`
	ErrorCodes []ErrorCodeInfo `json:"errorCodes" yaml:"errorCodes"`
}

// Commands whose successful execution does not change the cluster or write
// local files. Everything not listed here is treated as a write, so a new
// command is never exposed as read-only by accident.
var readOnlyCommands = map[string]bool{
	"version": true, "schema": true, "completion": true, "mcp": true, "mcp serve": true,
	"hub": true, "hub info": true, "hub doctor": true, "hub acm-health": true,
	"hub images": true, "hub logs": true, "hub ca": true, "hub ca fetch": true,
	"hub inventory": true, "hub inventory show": true, "hub inventory wait-ready": true,
	"infra": true, "infra list": true, "infra export": true,
	"server": true, "server list": true, "server show": true,
	"server inspect-wait": true, "server bmc": true, "server bmc ping": true,
	"template": true, "template list": true, "template show": true,
	"template schema": true, "template check": true, "template validate": true,
	"provision": true, "provision list": true, "provision status": true, "provision logs": true,
	"provision plan": true, "provision timeline": true, "diagnose": true,
	"provision checkpoint list": true, "provision checkpoint show": true,
	"drift": true, "drift hubs": true,
	"rollout status": true,
	"fleet":          true, "fleet list": true, "fleet show": true, "fleet status": true,
	"fleet doctor": true, "fleet acm-health": true,
	"nar": true, "nar list": true, "nar show": true,
	"node": true, "node list": true, "node show": true,
	"hwprofile": true, "hwprofile list": true, "hwprofile show": true,
	"firmware": true, "firmware catalog": true, "firmware catalog list": true, "firmware catalog show": true,
	"o2": true, "o2 alarms": true, "o2 artifacts": true, "o2 clusters": true,
	"o2 clusters types": true, "o2 locations": true, "o2 pools": true,
	"o2 provisioning": true, "o2 provisioning list": true, "o2 provisioning get": true,
	"o2 resource-types": true, "o2 resources": true, "o2 sites": true,
	"o2 subscriptions": true, "o2 alarm-config": true, "o2 alarm-config show": true,
	"spoke": true, "spoke list": true, "spoke kubeconfig": true,
	"qe": true, "qe precheck": true, "qe token": true,
	"verify": true, "verify cluster": true, "verify metrics": true,
	"lab": true, "lab dns-check": true,
	"test": true,
}

// Commands that delete, power off, reboot, or otherwise make a change that
// needs its own policy grant.
var destructiveCommands = map[string]bool{
	"infra delete": true, "provision delete": true, "hwprofile delete": true,
	"server remove": true, "server onboard": true, "server bmc power": true,
	"o2 subscriptions delete": true, "ztp power-off": true, "ztp teardown": true, "ztp restore": true,
	"teardown plan": true, "gitops import": true, "import": true,
	"provision rollback": true, "provision drift": true,
	"rollout upgrade": true, "rollout resume": true,
	"test run": true, "o2 conformance": true,
	"test cleanup": true, "qe teardown": true, "lab extra-ips": true,
}

// Commands whose output or input can carry credentials, tokens, kubeconfigs,
// or secret material. They are not exposed as read-only MCP tools.
var sensitiveCommands = map[string]bool{
	"hub ca fetch": true, "spoke kubeconfig": true, "o2 login": true,
	"qe token": true, "qe env": true, "ztp backup": true, "provision logs": true,
}

// Commands that must never be exposed as MCP tools.
var mcpHiddenCommands = map[string]bool{
	"mcp": true, "mcp serve": true, "completion": true,
	// These commands need a local file or kubeconfig path that an MCP client
	// must not choose.
	"server onboard": true, "fleet add": true, "must-gather": true,
	"gitops import": true, "import": true,
}

// Flags that must not be model-controlled: connection settings, output
// routing, local file I/O, credentials, confirmation bypasses, and policy.
var mcpExcludedFlags = map[string]bool{
	"kubeconfig": true, "context": true, "ca-file": true, "output": true, "verbose": true,
	"confirm": true, "allow-reboot": true, "force": true,
	"file": true, "filename": true, "values": true, "pr-values": true, "hosts-file": true,
	"dest":             true,
	"credentials-file": true, "credentials-dir": true, "key": true,
	"ssh-public-key-file": true, "pull-secret-file": true,
	"out": true, "bundle": true, "save": true, "compare": true,
	"dir": true, "checkpoint-dir": true,
	"targets-file": true, "rollout-dir": true,
	"evidence": true, "junit": true, "state-dir": true, "resume": true, "run-id": true,
	"allow-mutate": true,
	"audit-file":   true, "policy": true, "allow-write": true,
	"token": true, "o2-token": true, "password": true, "username": true,
	"client-secret": true,
}

func mutationFor(path string, cmd *cobra.Command) Mutation {
	if destructiveCommands[path] {
		return MutationDestructive
	}
	if readOnlyCommands[path] || cmd.HasSubCommands() {
		return MutationRead
	}
	return MutationWrite
}

func commandPath(cmd *cobra.Command) string {
	path := strings.TrimSpace(strings.TrimPrefix(cmd.CommandPath(), "ocloud"))
	if path == "" {
		return "ocloud"
	}
	return path
}

func flagInfos(cmd *cobra.Command) []FlagInfo {
	var out []FlagInfo
	seen := map[string]bool{}
	add := func(f *pflag.Flag, global bool) {
		if f.Name == "help" || seen[f.Name] {
			return
		}
		seen[f.Name] = true
		_, required := f.Annotations[cobra.BashCompOneRequiredFlag]
		out = append(out, FlagInfo{
			Name:      f.Name,
			Shorthand: f.Shorthand,
			Type:      f.Value.Type(),
			Default:   portableDefault(f.DefValue),
			Usage:     f.Usage,
			Required:  required,
			Global:    global,
		})
	}
	cmd.LocalFlags().VisitAll(func(f *pflag.Flag) { add(f, false) })
	cmd.Root().PersistentFlags().VisitAll(func(f *pflag.Flag) { add(f, true) })
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// portableDefault keeps generated schemas free of a user's home directory,
// so schema.json is identical on a laptop and in CI.
func portableDefault(value string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return value
	}
	return strings.ReplaceAll(value, home, "~")
}

func splitExamples(example string) []string {
	var out []string
	for line := range strings.Lines(example) {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

func outputModes(cmd *cobra.Command) []string {
	if cmd.Annotations[textOnlyAnnotation] == "true" {
		return []string{"text"}
	}
	if commandPath(cmd) == "schema" {
		return []string{"json", "yaml"}
	}
	return []string{"text", "json", "yaml"}
}

func commandInfo(cmd *cobra.Command) CommandInfo {
	path := commandPath(cmd)
	info := CommandInfo{
		Path:        path,
		Use:         cmd.Use,
		Args:        strings.TrimSpace(strings.TrimPrefix(cmd.Use, cmd.Name())),
		Short:       cmd.Short,
		Group:       cmd.HasSubCommands(),
		Mutation:    mutationFor(path, cmd),
		Sensitive:   sensitiveCommands[path],
		TextOnly:    cmd.Annotations[textOnlyAnnotation] == "true",
		OutputModes: outputModes(cmd),
		Examples:    splitExamples(cmd.Example),
		Flags:       flagInfos(cmd),
		ExitCodes:   append([]int(nil), standardExitCodes...),
		ErrorCodes:  append([]ErrorCode(nil), standardErrorCodes...),
	}
	for _, sub := range cmd.Commands() {
		if sub.Hidden || sub.Name() == "help" {
			continue
		}
		info.Subcommands = append(info.Subcommands, commandPath(sub))
	}
	sort.Strings(info.Subcommands)
	return info
}

var (
	standardExitCodes  = []int{ExitOK, ExitUsage, ExitCheckFailed, ExitNotHub, ExitNotFound, ExitConflict, ExitRemote}
	standardErrorCodes = errorCodeList()
)

func errorCodeList() []ErrorCode {
	out := make([]ErrorCode, 0, len(ErrorCodes))
	for _, info := range ErrorCodes {
		out = append(out, info.Code)
	}
	return out
}

func allCommandInfos(root *cobra.Command) []CommandInfo {
	var out []CommandInfo
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		if !cmd.Hidden && cmd.Name() != "help" {
			out = append(out, commandInfo(cmd))
		}
		for _, sub := range cmd.Commands() {
			walk(sub)
		}
	}
	walk(root)
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func findCommand(root *cobra.Command, path string) *cobra.Command {
	path = strings.TrimSpace(strings.ReplaceAll(path, ".", " "))
	if path == "" || path == "ocloud" {
		return root
	}
	cmd, rest, err := root.Find(strings.Fields(path))
	if err != nil || len(rest) > 0 || cmd == nil {
		return nil
	}
	return cmd
}

func newSchemaCommand() *cobra.Command {
	var format string
	cmd := &cobra.Command{
		Use:   "schema [command]",
		Short: "Print the versioned command schema agents and MCP clients use",
		Long: `Print the command tree, its flags, output modes, mutation classes and
error/exit contracts as an ocloud/v1 document. A command may be named with
spaces or dots, such as "provision create" or "provision.create".

--format jsonschema emits JSON Schema for command invocations, with the
ocloud metadata under x-ocloud. The default format is the command metadata
document. -o yaml converts either form to YAML.`,
		Example: `  ocloud schema
  ocloud schema provision.create
  ocloud schema provision.create --format jsonschema
  ocloud schema --format jsonschema`,
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if format != "json" && format != "jsonschema" {
				return fmt.Errorf("--format must be json or jsonschema")
			}
			path := strings.Join(args, " ")
			target := findCommand(cmd.Root(), path)
			if target == nil {
				return &CLIError{Code: CodeNotFound, Message: fmt.Sprintf("unknown command %q", path), Err: fmt.Errorf("unknown command %q", path)}
			}
			var doc any
			if format == "jsonschema" {
				doc = jsonSchemaDocument(cmd.Root(), target)
			} else {
				env := SchemaEnvelope{
					Schema:     "ocloud/v1",
					Kind:       "CommandSchema",
					ExitCodes:  ExitCodes,
					ErrorCodes: ErrorCodes,
				}
				if path == "" {
					env.Commands = allCommandInfos(cmd.Root())
				} else {
					info := commandInfo(target)
					env.Command = &info
				}
				doc = env
			}
			switch outputFormat(cmd) {
			case cliout.FormatYAML:
				return yamlx.Print(cmd.OutOrStdout(), doc)
			default:
				return cliout.PrintJSON(cmd.OutOrStdout(), doc)
			}
		},
	}
	cmd.Flags().StringVar(&format, "format", "json", "schema format: json or jsonschema")
	return cmd
}

func jsonSchemaDocument(root, target *cobra.Command) map[string]any {
	if target != root {
		return commandJSONSchema(target)
	}
	var schemas []any
	for _, info := range allCommandInfos(root) {
		if info.Path == "ocloud" {
			continue
		}
		schemas = append(schemas, commandJSONSchemaFor(info))
	}
	return map[string]any{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"$id":     "https://ocloud.openshift.io/schemas/ocloud-v1.json",
		"title":   "ocloud command schemas",
		"oneOf":   schemas,
	}
}

func commandJSONSchema(cmd *cobra.Command) map[string]any {
	return commandJSONSchemaFor(commandInfo(cmd))
}

func commandJSONSchemaFor(info CommandInfo) map[string]any {
	properties := map[string]any{}
	var required []string
	for _, flag := range info.Flags {
		properties[flag.Name] = flagJSONSchema(flag)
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
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"$id":     "https://ocloud.openshift.io/schemas/v1/" + strings.ReplaceAll(info.Path, " ", "-") + ".json",
		"title":   "ocloud " + info.Path,
		"type":    "object",
		"properties": map[string]any{
			"args": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "positional arguments" + ifEmpty(info.Args, ""),
			},
			"flags": flags,
		},
		"additionalProperties": false,
		"x-ocloud": map[string]any{
			"schema":      "ocloud/v1",
			"path":        info.Path,
			"mutation":    info.Mutation,
			"sensitive":   info.Sensitive,
			"textOnly":    info.TextOnly,
			"outputModes": info.OutputModes,
			"exitCodes":   info.ExitCodes,
			"errorCodes":  info.ErrorCodes,
		},
	}
}

func flagJSONSchema(flag FlagInfo) map[string]any {
	schema := schema.TypeSchema(flag.Type)
	schema["description"] = flag.Usage
	if flag.Default != "" {
		schema["default"] = flag.Default
	}
	return schema
}

func ifEmpty(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return " (" + value + ")"
}
