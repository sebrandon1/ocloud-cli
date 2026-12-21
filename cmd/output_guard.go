package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/spf13/cobra"
)

// structuredKey marks that a command used the requested structured format.
type structuredKey struct{}

func commandContext(cmd *cobra.Command) context.Context {
	if ctx := cmd.Context(); ctx != nil {
		return ctx
	}
	return context.Background()
}

func markStructured(cmd *cobra.Command) {
	cmd.SetContext(context.WithValue(commandContext(cmd), structuredKey{}, true))
}

func structuredUsed(cmd *cobra.Command) bool {
	used, _ := commandContext(cmd).Value(structuredKey{}).(bool)
	return used
}

func resetStructured(cmd *cobra.Command) {
	cmd.SetContext(context.WithValue(commandContext(cmd), structuredKey{}, false))
}

// outputGuard buffers a command's stdout while -o is active. It is flushed
// only when the command used the structured printer, so a command that
// ignores -o cannot leak text into a JSON pipeline.
type outputGuard struct {
	dst    io.Writer
	format string
	buf    bytes.Buffer
}

func (g *outputGuard) Write(p []byte) (int, error) { return g.buf.Write(p) }

func installOutputGuard(cmd *cobra.Command, format string) {
	if format == "" {
		return
	}
	dst := cmd.OutOrStdout()
	if existing, ok := dst.(*outputGuard); ok {
		dst = existing.dst
	}
	cmd.SetOut(&outputGuard{dst: dst, format: format})
}

// flushStructured writes buffered output when a command produced a valid
// structured report but then returned an error, such as a failed check.
func flushStructured(cmd *cobra.Command) {
	guard, ok := cmd.OutOrStdout().(*outputGuard)
	if !ok || !structuredUsed(cmd) {
		return
	}
	_, _ = guard.dst.Write(guard.buf.Bytes())
	guard.buf.Reset()
}

func finishOutput(cmd *cobra.Command, opts *options) error {
	if opts.output == "" {
		return nil
	}
	guard, ok := cmd.OutOrStdout().(*outputGuard)
	if !ok {
		return nil
	}
	if !structuredUsed(cmd) {
		return reportError(cmd, opts, fmt.Errorf("%w: `%s` does not support -o %s",
			errUnsupportedOutput, cmd.CommandPath(), opts.output))
	}
	data := bytes.TrimSpace(guard.buf.Bytes())
	if guard.format == "json" && len(data) > 0 && !json.Valid(data) {
		return reportError(cmd, opts, fmt.Errorf("%w: `%s` did not produce valid JSON",
			errUnsupportedOutput, cmd.CommandPath()))
	}
	_, err := guard.dst.Write(guard.buf.Bytes())
	return err
}
