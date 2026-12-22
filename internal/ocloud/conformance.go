package ocloud

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/sebrandon1/ocloud-cli/internal/o2"
)

// ConformanceSchema is the versioned O2 conformance report shape.
const ConformanceSchema = "ocloud.conformance/v1"

// Conformance levels.
const (
	ConformanceCore = "core"
	ConformanceFull = "full"
)

// Conformance outcomes.
const (
	ConformancePass = "PASS"
	ConformanceFail = "FAIL"
	ConformanceSkip = "SKIP"
)

// Conformance mutation classes.
const (
	ConformanceMutationRead  = "read"
	ConformanceMutationWrite = "write"
)

// ConformanceExitFailed is the CLI exit status for a failed check.
const ConformanceExitFailed = 2

// ConformanceOptions controls a run.
type ConformanceOptions struct {
	Level       string
	Mutate      bool
	CallbackURL string
	Profile     string
}

// ConformanceCheck is one specification-referenced check.
type ConformanceCheck struct {
	ID         string
	Title      string
	SpecRef    string
	Capability string
	Mutation   string
	Run        func(ctx context.Context, client *o2.Client, opts ConformanceOptions) ConformanceCheckResult
}

// ConformanceCheckResult is one check's outcome.
type ConformanceCheckResult struct {
	ID         string        `json:"id" yaml:"id"`
	Title      string        `json:"title" yaml:"title"`
	SpecRef    string        `json:"specRef" yaml:"specRef"`
	Capability string        `json:"capability" yaml:"capability"`
	Mutation   string        `json:"mutation" yaml:"mutation"`
	Result     string        `json:"result" yaml:"result"`
	Detail     string        `json:"detail,omitempty" yaml:"detail,omitempty"`
	Evidence   string        `json:"evidence,omitempty" yaml:"evidence,omitempty"`
	Duration   time.Duration `json:"duration" yaml:"duration"`
}

// ConformanceSummary counts outcomes.
type ConformanceSummary struct {
	Passed  int `json:"passed" yaml:"passed"`
	Failed  int `json:"failed" yaml:"failed"`
	Skipped int `json:"skipped" yaml:"skipped"`
}

// ConformanceReport is the versioned conformance result.
type ConformanceReport struct {
	Schema    string                   `json:"schema" yaml:"schema"`
	Level     string                   `json:"level" yaml:"level"`
	Profile   string                   `json:"profile,omitempty" yaml:"profile,omitempty"`
	StartedAt string                   `json:"startedAt" yaml:"startedAt"`
	Elapsed   string                   `json:"elapsed" yaml:"elapsed"`
	Checks    []ConformanceCheckResult `json:"checks" yaml:"checks"`
	Summary   ConformanceSummary       `json:"summary" yaml:"summary"`
}

// Failed reports whether any check failed.
func (r *ConformanceReport) Failed() bool { return r.Summary.Failed > 0 }

// ExitCode returns the CLI exit status: 0 when no check failed, 2 otherwise.
func (r *ConformanceReport) ExitCode() int {
	if r.Failed() {
		return ConformanceExitFailed
	}
	return 0
}

// RunConformance executes the requested level. Full includes core.
func RunConformance(ctx context.Context, client *o2.Client, opts ConformanceOptions) *ConformanceReport {
	level := opts.Level
	if level == "" {
		level = ConformanceCore
	}
	start := time.Now()
	report := &ConformanceReport{
		Schema:    ConformanceSchema,
		Level:     level,
		Profile:   opts.Profile,
		StartedAt: start.UTC().Format(time.RFC3339),
	}
	checks := coreConformanceChecks()
	if level == ConformanceFull {
		checks = append(checks, fullConformanceChecks()...)
	}
	for _, check := range checks {
		result := ConformanceCheckResult{
			ID:         check.ID,
			Title:      check.Title,
			SpecRef:    check.SpecRef,
			Capability: check.Capability,
			Mutation:   check.Mutation,
		}
		if check.Mutation == ConformanceMutationWrite && !opts.Mutate {
			result.Result = ConformanceSkip
			result.Detail = "requires --allow-mutate"
			report.Checks = append(report.Checks, result)
			continue
		}
		checkStart := time.Now()
		run := check.Run(ctx, client, opts)
		run.ID = check.ID
		run.Title = check.Title
		run.SpecRef = check.SpecRef
		run.Capability = check.Capability
		run.Mutation = check.Mutation
		run.Duration = time.Since(checkStart)
		report.Checks = append(report.Checks, run)
	}
	for _, check := range report.Checks {
		switch check.Result {
		case ConformancePass:
			report.Summary.Passed++
		case ConformanceFail:
			report.Summary.Failed++
		case ConformanceSkip:
			report.Summary.Skipped++
		}
	}
	report.Elapsed = time.Since(start).Round(time.Millisecond).String()
	return report
}

func coreConformanceChecks() []ConformanceCheck {
	return []ConformanceCheck{
		{
			ID: "api_versions", Title: "O2 service roots answer", SpecRef: "O-RAN O2 IMS API roots",
			Capability: "inventory, cluster, artifacts, provisioning, monitoring", Mutation: ConformanceMutationRead,
			Run: func(ctx context.Context, client *o2.Client, _ ConformanceOptions) ConformanceCheckResult {
				roots := []string{
					o2.InventoryRoot,
					o2.ClusterRoot,
					o2.ArtifactsRoot,
					o2.ProvisioningRoot,
					o2.MonitoringRoot,
				}
				var skipped []string
				for _, root := range roots {
					probe := client.ProbeAPIVersions(ctx, root)
					switch {
					case probe.Status == 404 || probe.Status >= 500 || probe.Status == 0:
						return ConformanceCheckResult{Result: ConformanceFail, Detail: fmt.Sprintf("%s: %s", root, probe.Error)}
					case probe.Status == 401 || probe.Status == 403:
						skipped = append(skipped, root)
					}
				}
				if len(skipped) > 0 {
					return ConformanceCheckResult{Result: ConformanceSkip, Detail: "authentication required for " + strings.Join(skipped, ", ")}
				}
				return ConformanceCheckResult{Result: ConformancePass, Detail: "all service roots answered"}
			},
		},
		{
			ID: "inventory_list_get", Title: "Inventory list and get", SpecRef: "O2 IMS inventory resourcePools/resources",
			Capability: "inventory", Mutation: ConformanceMutationRead,
			Run: func(ctx context.Context, client *o2.Client, _ ConformanceOptions) ConformanceCheckResult {
				pools, err := client.ResourcePools(ctx)
				if err != nil {
					return ConformanceCheckResult{Result: ConformanceFail, Detail: err.Error()}
				}
				if len(pools) == 0 {
					return ConformanceCheckResult{Result: ConformancePass, Detail: "resourcePools list is empty"}
				}
				if _, err := client.Resources(ctx, pools[0].ResourcePoolID); err != nil {
					return ConformanceCheckResult{Result: ConformanceFail, Detail: err.Error()}
				}
				return ConformanceCheckResult{Result: ConformancePass, Detail: "listed pools and read " + pools[0].ResourcePoolID}
			},
		},
		{
			ID: "filtering_field_selection", Title: "Filtering and field selection", SpecRef: "O2 IMS query parameters",
			Capability: "inventory", Mutation: ConformanceMutationRead,
			Run: func(ctx context.Context, client *o2.Client, _ ConformanceOptions) ConformanceCheckResult {
				filter := o2.InventoryPrefix + "/locations?" + url.Values{"$filter": {"name eq 'example'"}}.Encode()
				fields := o2.InventoryPrefix + "/locations?" + url.Values{"fields": {"name"}}.Encode()
				for _, path := range []string{filter, fields} {
					response, err := client.GetRaw(ctx, path)
					if err != nil {
						return ConformanceCheckResult{Result: ConformanceFail, Detail: err.Error()}
					}
					if response.Status != 200 {
						return ConformanceCheckResult{Result: ConformanceFail, Detail: fmt.Sprintf("%s returned %d", path, response.Status)}
					}
				}
				return ConformanceCheckResult{Result: ConformancePass, Detail: "filter and fields accepted"}
			},
		},
		{
			ID: "alarm_versions", Title: "Alarm v1/v2 tolerance", SpecRef: "O2 IMS monitoring alarms",
			Capability: "monitoring", Mutation: ConformanceMutationRead,
			Run: func(ctx context.Context, client *o2.Client, _ ConformanceOptions) ConformanceCheckResult {
				v1, err1 := client.Alarms(ctx, "v1")
				v2, err2 := client.Alarms(ctx, "v2")
				if err1 != nil && err2 != nil {
					return ConformanceCheckResult{Result: ConformanceFail, Detail: fmt.Sprintf("v1: %v; v2: %v", err1, err2)}
				}
				return ConformanceCheckResult{Result: ConformancePass, Detail: fmt.Sprintf("v1=%d alarms, v2=%d alarms", len(v1), len(v2))}
			},
		},
		{
			ID: "method_not_allowed", Title: "405 handling", SpecRef: "O2 IMS method handling",
			Capability: "inventory", Mutation: ConformanceMutationRead,
			Run: func(ctx context.Context, client *o2.Client, _ ConformanceOptions) ConformanceCheckResult {
				response, err := client.DoRaw(ctx, "POST", o2.InventoryPrefix+"/locations", []byte("{}"), "application/json")
				if err != nil {
					return ConformanceCheckResult{Result: ConformanceFail, Detail: err.Error()}
				}
				switch response.Status {
				case 405:
					return ConformanceCheckResult{Result: ConformancePass, Detail: "unsupported method rejected with 405"}
				case 401, 403:
					return ConformanceCheckResult{Result: ConformanceSkip, Detail: "authentication required"}
				default:
					return ConformanceCheckResult{Result: ConformanceFail, Detail: fmt.Sprintf("unexpected status %d", response.Status)}
				}
			},
		},
		{
			ID: "problem_details", Title: "RFC 7807 problem details", SpecRef: "RFC 7807 / application/problem+json",
			Capability: "inventory", Mutation: ConformanceMutationRead,
			Run: func(ctx context.Context, client *o2.Client, _ ConformanceOptions) ConformanceCheckResult {
				response, err := client.GetRaw(ctx, o2.InventoryPrefix+"/locations/does-not-exist")
				if err != nil {
					return ConformanceCheckResult{Result: ConformanceFail, Detail: err.Error()}
				}
				if response.Status == 401 || response.Status == 403 {
					return ConformanceCheckResult{Result: ConformanceSkip, Detail: "authentication required"}
				}
				if response.Status != 404 {
					return ConformanceCheckResult{Result: ConformanceFail, Detail: fmt.Sprintf("unexpected status %d", response.Status)}
				}
				contentType := response.Header.Get("Content-Type")
				var body map[string]any
				if !strings.Contains(contentType, "application/problem+json") || json.Unmarshal(response.Body, &body) != nil {
					return ConformanceCheckResult{Result: ConformanceFail, Detail: "404 is not an RFC 7807 problem document"}
				}
				_, hasTitle := body["title"]
				_, hasStatus := body["status"]
				if !hasTitle && !hasStatus {
					return ConformanceCheckResult{Result: ConformanceFail, Detail: "problem document has no title or status"}
				}
				return ConformanceCheckResult{Result: ConformancePass, Detail: "404 carries problem details"}
			},
		},
	}
}

func fullConformanceChecks() []ConformanceCheck {
	return []ConformanceCheck{
		{
			ID: "subscription_lifecycle", Title: "Subscription create/get/delete", SpecRef: "O2 IMS subscriptions",
			Capability: "inventory", Mutation: ConformanceMutationWrite,
			Run: func(ctx context.Context, client *o2.Client, opts ConformanceOptions) ConformanceCheckResult {
				if opts.CallbackURL == "" {
					return ConformanceCheckResult{Result: ConformanceSkip, Detail: "callback URL not supplied"}
				}
				created, err := client.CreateSubscription(ctx, o2.Subscription{
					ConsumerEndpoint: opts.CallbackURL,
					Callback:         opts.CallbackURL,
					EventTypes:       []string{"ProvisioningRequest"},
				})
				if err != nil {
					return ConformanceCheckResult{Result: ConformanceFail, Detail: err.Error()}
				}
				id := created.SubscriptionID
				if id == "" {
					return ConformanceCheckResult{Result: ConformanceFail, Detail: "create returned no subscriptionId"}
				}
				deleted := false
				defer func() {
					if !deleted {
						_ = client.DeleteSubscription(context.Background(), id)
					}
				}()
				subs, err := client.Subscriptions(ctx)
				if err != nil {
					return ConformanceCheckResult{Result: ConformanceFail, Detail: err.Error()}
				}
				found := false
				for _, sub := range subs {
					if sub.SubscriptionID == id {
						found = true
						break
					}
				}
				if !found {
					return ConformanceCheckResult{Result: ConformanceFail, Detail: "created subscription not listed"}
				}
				if err := client.DeleteSubscription(ctx, id); err != nil {
					return ConformanceCheckResult{Result: ConformanceFail, Detail: err.Error()}
				}
				deleted = true
				return ConformanceCheckResult{Result: ConformancePass, Detail: "created, read and deleted " + id}
			},
		},
		{
			ID: "subscription_callback_validation", Title: "Subscription callback validation", SpecRef: "O2 IMS subscription callback",
			Capability: "inventory", Mutation: ConformanceMutationWrite,
			Run: func(ctx context.Context, client *o2.Client, opts ConformanceOptions) ConformanceCheckResult {
				if opts.CallbackURL == "" {
					return ConformanceCheckResult{Result: ConformanceSkip, Detail: "callback URL not supplied"}
				}
				created, err := client.CreateSubscription(ctx, o2.Subscription{
					ConsumerEndpoint: "://invalid",
					Callback:         "://invalid",
				})
				if err == nil {
					if created.SubscriptionID != "" {
						_ = client.DeleteSubscription(context.Background(), created.SubscriptionID)
					}
					return ConformanceCheckResult{Result: ConformanceFail, Detail: "invalid callback was accepted"}
				}
				return ConformanceCheckResult{Result: ConformancePass, Detail: "invalid callback rejected"}
			},
		},
	}
}
