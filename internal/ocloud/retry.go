package ocloud

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	utilnet "k8s.io/apimachinery/pkg/util/net"
)

// retryFor is how long a wait keeps going while every read fails; a variable
// so tests need not wait.
var retryFor = 5 * time.Minute

// transient reports whether a read may succeed if tried again: the API server
// is busy or restarting, or the network dropped.
func transient(err error) bool {
	var op *net.OpError
	return apierrors.IsServerTimeout(err) || apierrors.IsTimeout(err) || apierrors.IsTooManyRequests(err) ||
		apierrors.IsServiceUnavailable(err) || apierrors.IsInternalError(err) ||
		errors.As(err, &op) || utilnet.IsTimeout(err) || utilnet.IsProbableEOF(err) || utilnet.IsConnectionReset(err)
}

// failures tracks the reads that have failed in a row during a long wait.
type failures struct {
	since time.Time
	last  string
}

// ok records a successful read.
func (f *failures) ok() { *f = failures{} }

// tolerate reports a failed read and says whether to keep waiting. Errors that
// retrying cannot fix, a cancelled wait and an outage longer than retryFor end
// it.
func (f *failures) tolerate(ctx context.Context, err error, report func(string)) bool {
	if ctx.Err() != nil || !transient(err) {
		return false
	}
	if f.since.IsZero() {
		f.since = time.Now()
	}
	if time.Since(f.since) >= retryFor {
		return false
	}
	if line := fmt.Sprintf("retrying: %v", err); line != f.last && report != nil {
		report(line)
		f.last = line
	}
	return true
}
