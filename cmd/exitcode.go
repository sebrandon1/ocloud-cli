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
