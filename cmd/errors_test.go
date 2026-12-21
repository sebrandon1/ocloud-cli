package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/mcp"
)

func TestErrorCodeTable(t *testing.T) {
	if len(ErrorCodes) < 15 {
		t.Fatalf("only %d error codes", len(ErrorCodes))
	}
	seen := map[ErrorCode]bool{}
	for _, info := range ErrorCodes {
		if seen[info.Code] {
			t.Errorf("duplicate code %s", info.Code)
		}
		seen[info.Code] = true
		if ExitForCode(info.Code) != info.ExitCode {
			t.Errorf("%s exit = %d, want %d", info.Code, ExitForCode(info.Code), info.ExitCode)
		}
	}
	if ExitForCode("OCM_UNKNOWN") != ExitUsage {
		t.Error("unknown code should map to usage")
	}
}

func TestClassifyError(t *testing.T) {
	notFound := apierrors.NewNotFound(schema.GroupResource{Group: "clcm.openshift.io", Resource: "clustertemplates"}, "missing")
	cases := []struct {
		err       error
		code      ErrorCode
		exit      int
		retryable bool
	}{
		{errChecksFailed, CodeCheckFailed, ExitCheckFailed, false},
		{errUnsupportedOutput, CodeUnsupportedOutput, ExitUsage, false},
		{errPolicyDenied, CodePolicyDenied, ExitNotHub, false},
		{mcp.ErrPolicyDenied, CodePolicyDenied, ExitNotHub, false},
		{context.DeadlineExceeded, CodeTimeout, ExitRemote, true},
		{notFound, CodeNotFound, ExitNotFound, false},
		{apierrors.NewUnauthorized("no"), CodeAuth, ExitNotHub, false},
		{apierrors.NewForbidden(schema.GroupResource{}, "x", errors.New("no")), CodeForbidden, ExitNotHub, false},
		{apierrors.NewConflict(schema.GroupResource{}, "x", errors.New("conflict")), CodeConflict, ExitConflict, false},
		{apierrors.NewServiceUnavailable("later"), CodeUnavailable, ExitRemote, true},
		{fmt.Errorf("cluster does not serve clcm.openshift.io, so O-Cloud Manager is not installed there"), CodeNotAHUB, ExitNotHub, false},
		{fmt.Errorf("no configuration has been provided for kubeconfig"), CodeKubeconfig, ExitNotHub, false},
		{fmt.Errorf("unknown flag: --bogus"), CodeUsage, ExitUsage, false},
		{fmt.Errorf("thing not found"), CodeNotFound, ExitNotFound, false},
		{fmt.Errorf("something else"), CodeInternal, ExitUsage, false},
	}
	for _, tc := range cases {
		env := EnvelopeFor(tc.err)
		if env.Code != tc.code || env.ExitCode != tc.exit || env.Retryable != tc.retryable {
			t.Errorf("%v: envelope = %+v", tc.err, env)
		}
	}
}

func TestWriteErrorJSON(t *testing.T) {
	var out strings.Builder
	if err := WriteError(&out, errChecksFailed, "json"); err != nil {
		t.Fatal(err)
	}
	var env ErrorEnvelope
	if err := json.Unmarshal([]byte(out.String()), &env); err != nil {
		t.Fatalf("%q: %v", out.String(), err)
	}
	if env.Schema != "ocloud/v1" || env.Kind != "Error" || env.Code != CodeCheckFailed || env.ExitCode != ExitCheckFailed {
		t.Errorf("envelope = %+v", env)
	}
	out.Reset()
	if err := WriteError(&out, fmt.Errorf("boom"), "text"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Error: boom") {
		t.Errorf("text = %q", out.String())
	}
}

func TestRunJSONErrorEnvelope(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	stdout, stderr, err := runStreams(t, "server", "show", "missing", "-o", "json")
	if err == nil {
		t.Fatal("expected an error")
	}
	if stdout != "" {
		t.Errorf("stdout = %q", stdout)
	}
	var env ErrorEnvelope
	if jsonErr := json.Unmarshal([]byte(strings.TrimSpace(stderr)), &env); jsonErr != nil {
		t.Fatalf("stderr is not a JSON envelope: %v\n%s", jsonErr, stderr)
	}
	if env.Code != CodeNotFound || env.Schema != "ocloud/v1" {
		t.Errorf("envelope = %+v", env)
	}
	if ExitCode(err) != ExitNotFound {
		t.Errorf("exit = %d", ExitCode(err))
	}
}

func TestOutputGuardRejectsIgnoredFormat(t *testing.T) {
	root := NewRootCommand("test")
	root.AddCommand(&cobra.Command{
		Use: "ignore-o",
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprint(cmd.OutOrStdout(), "plain text")
			return err
		},
	})
	var out, errOut strings.Builder
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs([]string{"ignore-o", "-o", "json"})
	err := root.Execute()
	if err == nil {
		t.Fatal("expected an unsupported-output error")
	}
	if out.String() != "" {
		t.Errorf("text leaked to stdout: %q", out.String())
	}
	if !strings.Contains(errOut.String(), "OCM_UNSUPPORTED_OUTPUT") || !strings.Contains(errOut.String(), "does not support") {
		t.Errorf("stderr = %q", errOut.String())
	}
}

func TestOutputGuardPassesStructuredOutput(t *testing.T) {
	root := NewRootCommand("test")
	root.AddCommand(&cobra.Command{
		Use: "structured",
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := printStructured(cmd, map[string]any{"ok": true})
			return err
		},
	})
	var out, errOut strings.Builder
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs([]string{"structured", "-o", "json"})
	if err := root.Execute(); err != nil {
		t.Fatalf("execute: %v\n%s", err, errOut.String())
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(out.String()), &doc); err != nil {
		t.Fatalf("stdout = %q: %v", out.String(), err)
	}
	if doc["ok"] != true {
		t.Errorf("doc = %v", doc)
	}
}

func TestReportErrorOnce(t *testing.T) {
	root := NewRootCommand("test")
	var errOut strings.Builder
	root.SetErr(&errOut)
	opts := &options{output: "json"}
	first := reportError(root, opts, errChecksFailed)
	second := reportError(root, opts, first)
	if !errors.Is(first, second) || !errors.Is(second, first) {
		t.Error("reported error was wrapped twice")
	}
	if strings.Count(errOut.String(), "OCM_CHECK_FAILED") != 1 {
		t.Errorf("stderr = %q", errOut.String())
	}
}
func TestExitCodeNil(t *testing.T) {
	if ExitCode(nil) != ExitOK || ErrorCodeOf(nil) != "" {
		t.Errorf("nil: exit=%d code=%q", ExitCode(nil), ErrorCodeOf(nil))
	}
}

func TestWriteErrorYAML(t *testing.T) {
	var out strings.Builder
	if err := WriteError(&out, fmt.Errorf("boom"), "yaml"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "schema: ocloud/v1") || !strings.Contains(out.String(), "code: OCM_INTERNAL") {
		t.Errorf("yaml = %q", out.String())
	}
}

func TestOutputGuardRejectsInvalidJSON(t *testing.T) {
	root := NewRootCommand("test")
	root.AddCommand(&cobra.Command{
		Use: "bad-json",
		RunE: func(cmd *cobra.Command, _ []string) error {
			_ = outputFormat(cmd) // claim structured output
			_, err := fmt.Fprint(cmd.OutOrStdout(), "not json")
			return err
		},
	})
	var out, errOut strings.Builder
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs([]string{"bad-json", "-o", "json"})
	if err := root.Execute(); err == nil {
		t.Fatal("expected invalid JSON error")
	}
	if out.String() != "" {
		t.Errorf("invalid JSON leaked: %q", out.String())
	}
	if !strings.Contains(errOut.String(), "OCM_UNSUPPORTED_OUTPUT") {
		t.Errorf("stderr = %q", errOut.String())
	}
}

func TestInstallOutputGuardUnwraps(t *testing.T) {
	var dst bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&outputGuard{dst: &dst, format: "json"})
	installOutputGuard(cmd, "json")
	guard, ok := cmd.OutOrStdout().(*outputGuard)
	if !ok || guard.dst != &dst {
		t.Errorf("guard = %#v", cmd.OutOrStdout())
	}
}

func TestSchemaInvalidFormat(t *testing.T) {
	if _, err := run(t, "schema", "--format", "bogus"); err == nil {
		t.Error("invalid schema format accepted")
	}
}

func TestFlagJSONSchemaTypes(t *testing.T) {
	cases := []struct {
		flag FlagInfo
		want string
	}{
		{FlagInfo{Name: "b", Type: "bool", Usage: "bool"}, "boolean"},
		{FlagInfo{Name: "i", Type: "int", Usage: "int"}, "integer"},
		{FlagInfo{Name: "u", Type: "uint64", Usage: "uint"}, "integer"},
		{FlagInfo{Name: "f", Type: "float64", Usage: "float"}, "number"},
		{FlagInfo{Name: "l", Type: "stringSlice", Usage: "list", Default: "a,b"}, "array"},
		{FlagInfo{Name: "s", Type: "string", Usage: "string"}, "string"},
	}
	for _, tc := range cases {
		schema := flagJSONSchema(tc.flag)
		if schema["type"] != tc.want {
			t.Errorf("%s type = %v, want %s", tc.flag.Name, schema["type"], tc.want)
		}
		if tc.flag.Default != "" && schema["default"] != tc.flag.Default {
			t.Errorf("%s default = %v", tc.flag.Name, schema["default"])
		}
	}
}
func TestClassifyMoreErrors(t *testing.T) {
	cases := []struct {
		err  error
		code ErrorCode
	}{
		{io.EOF, CodeRemote},
		{io.ErrUnexpectedEOF, CodeRemote},
		{&net.DNSError{Err: "no such host", Name: "example.com"}, CodeRemote},
		{&net.DNSError{Err: "timeout", Name: "example.com", IsTimeout: true}, CodeTimeout},
		{apierrors.NewBadRequest("bad"), CodeInvalidInput},
		{apierrors.NewInvalid(schema.GroupKind{Group: "g", Kind: "k"}, "n", nil), CodeInvalidInput},
		{apierrors.NewNotFound(schema.GroupResource{Group: "clcm.openshift.io", Resource: "clustertemplates"}, ""), CodeNotAHUB},
		{fmt.Errorf("thing already exists"), CodeConflict},
		{fmt.Errorf("ProvisioningRequest x already exists with a different spec"), CodeConflict},
		{fmt.Errorf("ClusterTemplate x is already validated"), CodeConflict},
	}
	for _, tc := range cases {
		if got := ErrorCodeOf(tc.err); got != string(tc.code) {
			t.Errorf("%v: code = %s, want %s", tc.err, got, tc.code)
		}
	}
}

func TestMCPServePolicyAndAuditErrors(t *testing.T) {
	if _, err := run(t, "mcp", "serve", "--policy", filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("missing policy accepted")
	}
	dir := t.TempDir()
	policy := filepath.Join(dir, "policy.yaml")
	if err := os.WriteFile(policy, []byte("version: v1\nallow: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "mcp", "serve", "--policy", policy, "--audit-file", filepath.Join(dir, "missing", "audit")); err == nil {
		t.Error("unwritable audit file accepted")
	}
}

func TestRunMCPToolGlobalFlags(t *testing.T) {
	stdout, stderr, err := runMCPTool(context.Background(), &options{
		kubeconfig: "/tmp/kubeconfig", kubeContext: "ctx", caFile: "/tmp/ca",
	}, "test", []string{"version"})
	if err != nil {
		t.Fatalf("run: %v\n%s", err, stderr)
	}
	if !strings.Contains(stdout, `"version"`) {
		t.Errorf("stdout = %q", stdout)
	}
}
func TestClassifyAPIErrors(t *testing.T) {
	cases := []struct {
		err  error
		code ErrorCode
	}{
		{apierrors.NewTimeoutError("slow", 1), CodeRemote},
		{apierrors.NewServerTimeout(schema.GroupResource{}, "get", 1), CodeRemote},
		{apierrors.NewTooManyRequests("busy", 1), CodeRemote},
		{apierrors.NewNotFound(schema.GroupResource{Group: "g", Resource: "r"}, "named"), CodeNotFound},
		{fmt.Errorf("context was not found in kubeconfig"), CodeKubeconfig},
	}
	for _, tc := range cases {
		if got := ErrorCodeOf(tc.err); got != string(tc.code) {
			t.Errorf("%v: code = %s, want %s", tc.err, got, tc.code)
		}
	}
}

func TestWriteErrorNoDuplicateRemediation(t *testing.T) {
	var out strings.Builder
	err := &CLIError{Code: CodeUsage, Message: "use the hub", Remediation: "use the hub"}
	if err := WriteError(&out, err, "text"); err != nil {
		t.Fatal(err)
	}
	if strings.Count(out.String(), "use the hub") != 1 {
		t.Errorf("output = %q", out.String())
	}
}
func TestExecuteVersion(t *testing.T) {
	oldArgs := os.Args
	oldStdout := os.Stdout
	defer func() { os.Args = oldArgs; os.Stdout = oldStdout }()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	os.Args = []string{"ocloud", "version"}
	done := make(chan string)
	go func() {
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, r)
		done <- buf.String()
	}()
	execErr := Execute("test")
	_ = w.Close()
	os.Stdout = oldStdout
	out := <-done
	if execErr != nil {
		t.Fatalf("Execute: %v", execErr)
	}
	if !strings.Contains(out, "ocloud version test") {
		t.Errorf("stdout = %q", out)
	}
}

func TestExecuteUsageError(t *testing.T) {
	oldArgs := os.Args
	defer func() { os.Args = oldArgs }()
	os.Args = []string{"ocloud", "definitely-not-a-command"}
	if err := Execute("test"); err == nil || ErrorCodeOf(err) != string(CodeUsage) {
		t.Errorf("err = %v (%s)", err, ErrorCodeOf(err))
	}
}

func TestReportErrorAsNil(t *testing.T) {
	if err := reportErrorAs(NewRootCommand("test"), &options{}, nil); err != nil {
		t.Errorf("nil error = %v", err)
	}
}
