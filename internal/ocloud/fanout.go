package ocloud

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

// Target statuses used by fan-out results.
const (
	ResultPass  = "PASS"
	ResultFail  = "FAIL"
	ResultError = "ERROR"
)

// TargetResult is one hub's outcome. Checks carries doctor/acm-health detail;
// Data carries command-specific structured output.
type TargetResult struct {
	Hub      string        `json:"hub" yaml:"hub"`
	Status   string        `json:"status" yaml:"status"`
	Detail   string        `json:"detail,omitempty" yaml:"detail,omitempty"`
	Error    string        `json:"error,omitempty" yaml:"error,omitempty"`
	Duration time.Duration `json:"duration" yaml:"duration"`
	Checks   []Check       `json:"checks,omitempty" yaml:"checks,omitempty"`
	Data     any           `json:"data,omitempty" yaml:"data,omitempty"`
	// Err is the typed error behind Error, used for retry decisions. It is
	// intentionally omitted from structured output.
	Err error `json:"-" yaml:"-"`
}

// FanoutSummary counts target outcomes.
type FanoutSummary struct {
	Total  int `json:"total" yaml:"total"`
	Passed int `json:"passed" yaml:"passed"`
	Failed int `json:"failed" yaml:"failed"`
	Errors int `json:"errors" yaml:"errors"`
}

// FanoutResult is keyed by hub name for machine-readable output.
type FanoutResult struct {
	Results map[string]TargetResult `json:"results" yaml:"results"`
	Summary FanoutSummary           `json:"summary" yaml:"summary"`
}

// ExitCode maps the aggregate to the CLI contract: 0 all passed, 2 check
// failures, 1 operational errors.
func (r FanoutResult) ExitCode() int {
	switch {
	case r.Summary.Errors > 0:
		return 1
	case r.Summary.Failed > 0:
		return 2
	default:
		return 0
	}
}

// FanoutOptions bounds concurrency and retries. Retries apply only to
// transient client/read failures, never to a completed check that failed.
type FanoutOptions struct {
	MaxParallel int
	Timeout     time.Duration
	Retries     int
}

// ClientFactory builds an independent client for one hub.
type ClientFactory func(ctx context.Context, hub Hub) (*kube.Clients, error)

// TargetFunc runs one read-only operation against a hub.
type TargetFunc func(ctx context.Context, hub Hub, clients *kube.Clients) TargetResult

// Fanout runs fn against every hub with bounded concurrency and per-target
// timeouts. Results are returned in a map keyed by hub name.
func Fanout(ctx context.Context, hubs []Hub, opts FanoutOptions, factory ClientFactory, fn TargetFunc) FanoutResult {
	if opts.MaxParallel <= 0 {
		opts.MaxParallel = 4
	}
	if opts.Retries < 0 {
		opts.Retries = 0
	}
	results := make([]TargetResult, len(hubs))
	sem := make(chan struct{}, opts.MaxParallel)
	var wg sync.WaitGroup
	for i := range hubs {
		wg.Add(1)
		go func(i int, hub Hub) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[i] = TargetResult{Hub: hub.Name, Status: ResultError, Error: ctx.Err().Error()}
				return
			}

			start := time.Now()
			targetCtx := ctx
			cancel := func() {}
			if opts.Timeout > 0 {
				targetCtx, cancel = context.WithTimeout(ctx, opts.Timeout)
			}
			defer cancel()

			var clients *kube.Clients
			err := retryTransient(targetCtx, opts.Retries, func() error {
				var err error
				clients, err = factory(targetCtx, hub)
				return err
			})
			result := TargetResult{Hub: hub.Name}
			if err != nil {
				result.Status = ResultError
				result.Error = err.Error()
			} else {
				err = retryTransient(targetCtx, opts.Retries, func() error {
					result = fn(targetCtx, hub, clients)
					if result.Err != nil {
						return result.Err
					}
					if result.Status == ResultError && result.Error != "" {
						return errors.New(result.Error)
					}
					return nil
				})
				if result.Hub == "" {
					result.Hub = hub.Name
				}
				if err != nil {
					result.Status = ResultError
					if result.Error == "" {
						result.Error = err.Error()
					}
				}
			}
			result.Duration = time.Since(start)
			results[i] = result
		}(i, hubs[i])
	}
	wg.Wait()
	return summarizeFanout(results)
}

func retryTransient(ctx context.Context, retries int, fn func() error) error {
	var err error
	for attempt := 0; attempt <= retries; attempt++ {
		if err = fn(); err == nil {
			return nil
		}
		if !transient(err) || attempt == retries {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 100 * time.Millisecond):
		}
	}
	return err
}

func summarizeFanout(results []TargetResult) FanoutResult {
	report := FanoutResult{
		Results: make(map[string]TargetResult, len(results)),
		Summary: FanoutSummary{Total: len(results)},
	}
	for _, result := range results {
		report.Results[result.Hub] = result
		switch result.Status {
		case ResultPass:
			report.Summary.Passed++
		case ResultFail:
			report.Summary.Failed++
		default:
			report.Summary.Errors++
		}
	}
	return report
}

// CheckCounts returns the FAIL and WARN counts for a check list.
func CheckCounts(checks []Check) (fails, warns int) {
	for _, check := range checks {
		switch check.Status {
		case CheckFail:
			fails++
		case CheckWarn:
			warns++
		}
	}
	return fails, warns
}

// SortedHubNames returns the result keys in deterministic order.
func (r FanoutResult) SortedHubNames() []string {
	names := make([]string, 0, len(r.Results))
	for name := range r.Results {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
