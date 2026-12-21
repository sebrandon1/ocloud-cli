package cmd

import "errors"

// errPlanChanges is returned after a successful plan when --exit-code asks
// for a non-zero status to signal a non-empty diff.
var errPlanChanges = errors.New("plan has changes")

type exitCoder interface {
	ExitCode() int
}

type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }
func (e *exitError) ExitCode() int { return e.code }

// ExitCode maps an error to the process status. Commands that need a
// documented non-1 failure return an exitCoder; everything else keeps the
// historical status 1.
func ExitCode(err error) int {
	if err == nil {
		return 0
	}
	var ec exitCoder
	if errors.As(err, &ec) {
		return ec.ExitCode()
	}
	return 1
}
