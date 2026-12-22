package cmd

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/mcp"
)

func newMCPCommand(opts *options, cliVersion string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Serve the CLI to agents over the Model Context Protocol",
		Example: `  ocloud mcp serve
  ocloud mcp serve --allow-write --policy policy.json`,
	}
	cmd.AddCommand(newMCPServeCommand(opts, cliVersion))
	return cmd
}

func newMCPServeCommand(opts *options, cliVersion string) *cobra.Command {
	var (
		allowWrite bool
		policyPath string
		auditPath  string
	)
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Serve MCP tools on stdin/stdout, read-only unless policy allows writes",
		Long: `Serve the command tree as Model Context Protocol tools over stdio.

Read-only tools are available by default. Writes require --allow-write and a
policy file with an exact command grant. Destructive commands additionally
require allowDestructive: true in the policy and destructive: true on the
grant. The model never sees a --confirm flag; after a destructive grant the
server supplies it. Connection flags, credentials, local file paths and
output routing are server-side, not model-controlled.

Audit records are JSON lines on stderr, or in --audit-file. They contain the
tool, redacted arguments, policy decision, duration and result code.`,
		Example: `  ocloud mcp serve
  ocloud mcp serve --allow-write --policy policy.json
  ocloud mcp serve --allow-write --policy policy.json --audit-file mcp-audit.jsonl`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var policy *mcp.Policy
			if policyPath != "" {
				loaded, err := mcp.LoadPolicy(policyPath)
				if err != nil {
					return err
				}
				policy = loaded
			}
			if allowWrite && policy == nil {
				return fmt.Errorf("--allow-write requires --policy")
			}
			audit := cmd.ErrOrStderr()
			if auditPath != "" {
				f, err := os.OpenFile(auditPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
				if err != nil {
					return err
				}
				defer func() { _ = f.Close() }()
				audit = f
			}
			server := mcp.NewServer(mcp.Options{
				Tools:      mcpTools(cmd.Root()),
				AllowWrite: allowWrite,
				Policy:     policy,
				Audit:      audit,
				ServerName: "ocloud",
				Version:    cliVersion,
				ErrorCode:  ErrorCodeOf,
				ExitCode:   ExitCode,
				Executor: func(ctx context.Context, _ mcp.Tool, args []string) (string, string, error) {
					return runMCPTool(ctx, opts, cliVersion, args)
				},
			})
			return server.Serve(cmd.Context(), cmd.InOrStdin(), cmd.OutOrStdout())
		},
	}
	cmd.Flags().BoolVar(&allowWrite, "allow-write", false, "allow tools that change the cluster or local files")
	cmd.Flags().StringVar(&policyPath, "policy", "", "default-deny policy file for write tools")
	cmd.Flags().StringVar(&auditPath, "audit-file", "", "append redacted JSON audit records to this file (default: stderr)")
	return cmd
}

func runMCPTool(ctx context.Context, opts *options, cliVersion string, args []string) (string, string, error) {
	argv := []string{}
	if opts.kubeconfig != "" {
		argv = append(argv, "--kubeconfig", opts.kubeconfig)
	}
	if opts.kubeContext != "" {
		argv = append(argv, "--context", opts.kubeContext)
	}
	if opts.caFile != "" {
		argv = append(argv, "--ca-file", opts.caFile)
	}
	argv = append(argv, "--output", "json")
	argv = append(argv, args...)
	root := NewRootCommand(cliVersion)
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetIn(strings.NewReader(""))
	root.SetArgs(argv)
	err := root.ExecuteContext(ctx)
	return stdout.String(), stderr.String(), err
}

func mcpTools(root *cobra.Command) []mcp.Tool {
	var tools []mcp.Tool
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		if tool, ok := mcpToolFor(cmd); ok {
			tools = append(tools, tool)
		}
		for _, sub := range cmd.Commands() {
			walk(sub)
		}
	}
	walk(root)
	return tools
}

func mcpToolFor(cmd *cobra.Command) (mcp.Tool, bool) {
	path := commandPath(cmd)
	if cmd.HasSubCommands() || mcpHiddenCommands[path] || cmd.Hidden {
		return mcp.Tool{}, false
	}
	info := commandInfo(cmd)
	if info.TextOnly || info.Sensitive {
		return mcp.Tool{}, false
	}
	tool := mcp.Tool{
		Name:        mcpToolName(path),
		Command:     strings.Fields(path),
		Description: info.Short,
		Mutation:    string(info.Mutation),
		Args:        info.Args,
		Sensitive:   info.Sensitive,
		OpenWorld:   path != "version" && path != "schema" && path != "completion",
		Idempotent:  idempotentCommand(path, info.Mutation),
	}
	for _, flag := range info.Flags {
		if flag.Name == "confirm" {
			tool.HasConfirm = true
		}
		if flag.Name == "allow-reboot" {
			tool.HasReboot = true
		}
		if mcpExcludedFlags[flag.Name] {
			if flag.Required {
				// A required file or credential flag would make the tool
				// unusable without handing the model local file access.
				return mcp.Tool{}, false
			}
			continue
		}
		tool.Flags = append(tool.Flags, mcp.Flag{
			Name:     flag.Name,
			Type:     flag.Type,
			Usage:    flag.Usage,
			Default:  flag.Default,
			Required: flag.Required,
		})
	}
	return tool, true
}

func mcpToolName(path string) string {
	var b strings.Builder
	b.WriteString("ocloud_")
	lastUnderscore := false
	for _, r := range strings.ToLower(path) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			lastUnderscore = false
		default:
			if !lastUnderscore {
				b.WriteByte('_')
				lastUnderscore = true
			}
		}
	}
	return strings.Trim(b.String(), "_")
}

func idempotentCommand(path string, mutation Mutation) bool {
	if mutation == MutationRead {
		return true
	}
	if mutation == MutationDestructive {
		for _, verb := range []string{"restore", "delete", "remove", "power-off", "teardown", "cleanup"} {
			if strings.Contains(path, verb) {
				return true
			}
		}
		return false
	}
	for _, verb := range []string{"apply", "update", "upgrade", "bump", "set", "restore", "delete", "remove", "power-off", "teardown", "cleanup"} {
		if strings.Contains(path, verb) {
			return true
		}
	}
	return false
}
