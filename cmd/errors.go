package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"

	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/sebrandon1/ocloud-cli/internal/mcp"
)

// ErrorCode is a stable, machine-readable failure identifier.
type ErrorCode string

// Stable error codes. New codes may be added; existing ones must not change
// meaning, because agents branch on them.
const (
	CodeUsage             ErrorCode = "OCM_USAGE"
	CodeCheckFailed       ErrorCode = "OCM_CHECK_FAILED"
	CodeNotAHUB           ErrorCode = "OCM_NOT_A_HUB"
	CodeAuth              ErrorCode = "OCM_AUTH"
	CodeForbidden         ErrorCode = "OCM_FORBIDDEN"
	CodeKubeconfig        ErrorCode = "OCM_KUBECONFIG"
	CodeNotFound          ErrorCode = "OCM_NOT_FOUND"
	CodeConflict          ErrorCode = "OCM_CONFLICT"
	CodeRemote            ErrorCode = "OCM_REMOTE"
	CodeTimeout           ErrorCode = "OCM_TIMEOUT"
	CodeUnsupportedOutput ErrorCode = "OCM_UNSUPPORTED_OUTPUT"
	CodeInvalidInput      ErrorCode = "OCM_INVALID_INPUT"
	CodePolicyDenied      ErrorCode = "OCM_POLICY_DENIED"
	CodeInternal          ErrorCode = "OCM_INTERNAL"
	CodeUnavailable       ErrorCode = "OCM_UNAVAILABLE"
	CodePlanChanges       ErrorCode = "OCM_PLAN_CHANGES"
	CodeArtifact          ErrorCode = "OCM_ARTIFACT"
)

// Exit codes are part of the CLI contract.
const (
	ExitOK          = 0
	ExitUsage       = 1
	ExitCheckFailed = 2
	ExitNotHub      = 3
	ExitNotFound    = 4
	ExitConflict    = 5
	ExitRemote      = 6
)

// ExitCodeInfo documents one exit status.
type ExitCodeInfo struct {
	Code        int    `json:"code" yaml:"code"`
	Name        string `json:"name" yaml:"name"`
	Description string `json:"description" yaml:"description"`
}

// ErrorCodeInfo documents one error code and its exit status.
type ErrorCodeInfo struct {
	Code        ErrorCode `json:"code" yaml:"code"`
	ExitCode    int       `json:"exitCode" yaml:"exitCode"`
	Description string    `json:"description" yaml:"description"`
}

// ExitCodes is the stable exit-code table.
var ExitCodes = []ExitCodeInfo{
	{ExitOK, "OK", "the command succeeded"},
	{ExitUsage, "USAGE", "invalid arguments, unsupported output, or an internal error"},
	{ExitCheckFailed, "CHECK_FAILED", "the command ran and one or more checks failed"},
	{ExitNotHub, "NOT_A_HUB", "the cluster is not an O-Cloud Manager hub, or credentials/policy denied access"},
	{ExitNotFound, "NOT_FOUND", "the requested object does not exist"},
	{ExitConflict, "CONFLICT", "the object already exists or changed underneath the operation"},
	{ExitRemote, "REMOTE", "a remote API, registry, or BMC could not be reached"},
}

// ErrorCodes is the stable error-code table.
var ErrorCodes = []ErrorCodeInfo{
	{CodeUsage, ExitUsage, "the command line is invalid"},
	{CodeCheckFailed, ExitCheckFailed, "one or more checks failed"},
	{CodeNotAHUB, ExitNotHub, "the cluster does not serve the O-Cloud Manager APIs"},
	{CodeAuth, ExitNotHub, "the cluster rejected the credentials"},
	{CodeForbidden, ExitNotHub, "the credentials are not allowed to perform the operation"},
	{CodeKubeconfig, ExitNotHub, "the kubeconfig or context is missing or invalid"},
	{CodeNotFound, ExitNotFound, "the requested object was not found"},
	{CodeConflict, ExitConflict, "the object already exists or was modified"},
	{CodeRemote, ExitRemote, "a remote service could not be reached"},
	{CodeTimeout, ExitRemote, "a remote operation timed out"},
	{CodeUnsupportedOutput, ExitUsage, "the command cannot produce the requested output format"},
	{CodeInvalidInput, ExitUsage, "an input file or value is invalid"},
	{CodePolicyDenied, ExitNotHub, "MCP policy denied the operation"},
	{CodeInternal, ExitUsage, "an unexpected error"},
	{CodeUnavailable, ExitRemote, "a remote service is temporarily unavailable"},
	{CodePlanChanges, ExitCheckFailed, "a plan has changes and --exit-code was requested"},
	{CodeArtifact, ExitUsage, "a JUnit/evidence artifact could not be written"},
}

var (
	errUnsupportedOutput = errors.New("unsupported output format")
	errPolicyDenied      = errors.New("policy denied the operation")
)

// CLIError is an error with a stable code, remediation and retryability.
type CLIError struct {
	Code        ErrorCode
	Message     string
	Remediation string
	Retryable   bool
	Err         error
	reported    bool
}

func (e *CLIError) Error() string { return e.Message }
func (e *CLIError) Unwrap() error { return e.Err }

// ExitForCode maps an error code to its process exit status.
func ExitForCode(code ErrorCode) int {
	for _, info := range ErrorCodes {
		if info.Code == code {
			return info.ExitCode
		}
	}
	return ExitUsage
}

// ExitCode returns the process exit status for err.
func ExitCode(err error) int {
	if err == nil {
		return ExitOK
	}
	return ExitForCode(classifyError(err).Code)
}

// ErrorCodeOf returns the stable code for err.
func ErrorCodeOf(err error) string {
	if err == nil {
		return ""
	}
	return string(classifyError(err).Code)
}

func classifyError(err error) *CLIError {
	if err == nil {
		return nil
	}
	var cli *CLIError
	if errors.As(err, &cli) {
		return cli
	}
	c := &CLIError{Code: CodeInternal, Message: err.Error(), Err: err}
	var ec exitCoder
	switch {
	case errors.Is(err, errPlanChanges):
		c.Code, c.Remediation = CodePlanChanges, "review the plan and apply it, or re-run without --exit-code"
	case errors.Is(err, errScenarioFailed), errors.Is(err, errConformanceFailed):
		c.Code, c.Remediation = CodeCheckFailed, "inspect the failed checks and re-run after correcting them"
	case errors.Is(err, errArtifact):
		c.Code, c.Remediation = CodeArtifact, "check the artifact path and permissions, then re-run"
	case errors.Is(err, errChecksFailed), errors.Is(err, errTerminalBlocker), errors.Is(err, errFleetChecksFailed):
		c.Code, c.Remediation = CodeCheckFailed, "inspect the failed checks and re-run after correcting them"
	case errors.As(err, &ec) && ec.ExitCode() == ExitCheckFailed:
		c.Code, c.Remediation = CodeCheckFailed, "inspect the failed checks and re-run after correcting them"
	case errors.Is(err, errUnsupportedOutput):
		c.Code, c.Remediation = CodeUnsupportedOutput, "use a command that supports the requested -o format, or omit -o"
	case errors.Is(err, errPolicyDenied), errors.Is(err, mcp.ErrPolicyDenied):
		c.Code, c.Remediation = CodePolicyDenied, "add an exact command grant to the MCP policy, or use a read-only tool"
	case errors.Is(err, context.DeadlineExceeded):
		c.Code, c.Retryable, c.Remediation = CodeTimeout, true, "retry, or increase the command's --timeout"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		c.Code, c.Retryable, c.Remediation = CodeRemote, true, "check the hub, registry, or BMC connection and retry"
	case apierrors.IsUnauthorized(err):
		c.Code, c.Remediation = CodeAuth, "log in again (oc login) or refresh the token"
	case apierrors.IsForbidden(err):
		c.Code, c.Remediation = CodeForbidden, "use credentials with permission for this operation"
	case isMissingAPI(err):
		c.Code, c.Remediation = CodeNotAHUB, "point --kubeconfig or --context at the O-Cloud Manager hub"
	case apierrors.IsNotFound(err):
		c.Code, c.Remediation = CodeNotFound, "check the object name, namespace, and hub context"
	case apierrors.IsConflict(err), apierrors.IsAlreadyExists(err):
		c.Code, c.Remediation = CodeConflict, "re-read the object and reconcile the change instead of overwriting it"
	case apierrors.IsTimeout(err), apierrors.IsServerTimeout(err), apierrors.IsTooManyRequests(err):
		c.Code, c.Retryable, c.Remediation = CodeRemote, true, "retry after a short delay"
	case apierrors.IsServiceUnavailable(err):
		c.Code, c.Retryable, c.Remediation = CodeUnavailable, true, "wait for the service to become available and retry"
	case apierrors.IsBadRequest(err), apierrors.IsInvalid(err):
		c.Code, c.Remediation = CodeInvalidInput, "correct the input and retry"
	}
	if c.Code != CodeInternal {
		return c
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		c.Code, c.Retryable = CodeRemote, true
		if netErr.Timeout() {
			c.Code = CodeTimeout
		}
		c.Remediation = "check the network path to the hub, registry, or BMC and retry"
		return c
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "does not serve") && strings.Contains(msg, "O-Cloud Manager"):
		c.Code, c.Remediation = CodeNotAHUB, "point --kubeconfig or --context at the O-Cloud Manager hub"
	case strings.Contains(msg, "kubeconfig"), strings.Contains(msg, "no configuration has been provided"),
		strings.Contains(msg, "context was not found"):
		c.Code, c.Remediation = CodeKubeconfig, "pass --kubeconfig or --context for the hub"
	case strings.Contains(msg, "required flag"), strings.Contains(msg, "unknown flag"),
		strings.Contains(msg, "unknown command"), strings.Contains(msg, "accepts at most"),
		strings.Contains(msg, "accepts at least"), strings.Contains(msg, "arg(s)"):
		c.Code, c.Remediation = CodeUsage, "run the command with --help and correct its arguments"
	case strings.Contains(msg, "already exists"), strings.Contains(msg, "different spec"),
		strings.Contains(msg, "already validated"):
		c.Code, c.Remediation = CodeConflict, "re-read the object and reconcile the change"
	case strings.Contains(msg, "not found"), strings.Contains(msg, "no such"),
		strings.HasPrefix(msg, "no ") && strings.Contains(msg, " on the hub"):
		c.Code, c.Remediation = CodeNotFound, "check the object name, namespace, and hub context"
	}
	return c
}

// ErrorEnvelope is the JSON/YAML shape of a failed command.
type ErrorEnvelope struct {
	Schema      string    `json:"schema" yaml:"schema"`
	Kind        string    `json:"kind" yaml:"kind"`
	Code        ErrorCode `json:"code" yaml:"code"`
	Message     string    `json:"message" yaml:"message"`
	Remediation string    `json:"remediation,omitempty" yaml:"remediation,omitempty"`
	Retryable   bool      `json:"retryable" yaml:"retryable"`
	ExitCode    int       `json:"exitCode" yaml:"exitCode"`
}

// EnvelopeFor builds the versioned error envelope for err.
func EnvelopeFor(err error) ErrorEnvelope {
	cli := classifyError(err)
	return ErrorEnvelope{
		Schema:      "ocloud/v1",
		Kind:        "Error",
		Code:        cli.Code,
		Message:     cli.Message,
		Remediation: cli.Remediation,
		Retryable:   cli.Retryable,
		ExitCode:    ExitForCode(cli.Code),
	}
}

// WriteError writes err in the requested output format.
func WriteError(w io.Writer, err error, format string) error {
	env := EnvelopeFor(err)
	switch format {
	case "json":
		data, marshalErr := json.Marshal(env)
		if marshalErr != nil {
			return marshalErr
		}
		_, writeErr := fmt.Fprintln(w, string(data))
		return writeErr
	case "yaml":
		data, marshalErr := yamlx.Marshal(env)
		if marshalErr != nil {
			return marshalErr
		}
		_, writeErr := fmt.Fprintln(w, string(data))
		return writeErr
	}
	if _, err := fmt.Fprintf(w, "Error: %s\n", env.Message); err != nil {
		return err
	}
	if env.Remediation != "" && !strings.Contains(env.Message, env.Remediation) {
		_, err := fmt.Fprintln(w, env.Remediation)
		return err
	}
	return nil
}

// reportError writes the structured error once and returns a coded error.
func reportError(cmd *cobra.Command, opts *options, err error) error {
	if err == nil {
		return nil
	}
	// Exit-code signals (a non-empty plan, a terminal diagnosis, a failed
	// fleet check) are successful command runs, not errors to print.
	var ec exitCoder
	if errors.As(err, &ec) {
		return err
	}
	var cli *CLIError
	if errors.As(err, &cli) && cli.reported {
		return err
	}
	cli = classifyError(err)
	cli.reported = true
	_ = WriteError(cmd.ErrOrStderr(), cli, opts.output)
	return cli
}

// reportErrorAs is reportError for usage paths, which always exit 1.
func reportErrorAs(cmd *cobra.Command, opts *options, err error) error {
	if err == nil {
		return nil
	}
	var ec exitCoder
	if errors.As(err, &ec) {
		return err
	}
	return reportError(cmd, opts, &CLIError{Code: CodeUsage, Message: err.Error(), Err: err})
}
