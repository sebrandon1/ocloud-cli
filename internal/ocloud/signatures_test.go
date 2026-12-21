package ocloud

import (
	"strings"
	"testing"
	"time"
)

func TestLoadSignatures(t *testing.T) {
	signatures, err := LoadSignatures()
	if err != nil {
		t.Fatal(err)
	}
	if len(signatures) < 12 {
		t.Fatalf("loaded %d signatures, want at least 12", len(signatures))
	}
	seen := map[string]bool{}
	for _, sig := range signatures {
		if seen[sig.ID] {
			t.Errorf("duplicate %s", sig.ID)
		}
		seen[sig.ID] = true
		if sig.Cause == "" || sig.Fix == "" {
			t.Errorf("%s: missing cause or fix", sig.ID)
		}
		for _, clause := range append(append([]EvidenceClause{}, sig.Match.All...), sig.Match.Any...) {
			for field := range clause.Regex {
				if clause.compiled[field] == nil {
					t.Errorf("%s: regex %s was not compiled", sig.ID, field)
				}
			}
		}
	}
}

func TestParseSignaturesRejectsBadInput(t *testing.T) {
	cases := map[string]string{
		"not yaml":       "version: [",
		"version":        "version: 2\nsignatures: []\n",
		"duplicate id":   "version: 1\nsignatures:\n  - id: A\n    severity: critical\n    confidence: high\n    match:\n      all:\n        - source: request\n    cause: c\n    fix: f\n  - id: A\n    severity: critical\n    confidence: high\n    match:\n      all:\n        - source: request\n    cause: c\n    fix: f\n",
		"bad severity":   "version: 1\nsignatures:\n  - id: A\n    severity: fatal\n    confidence: high\n    match:\n      all:\n        - source: request\n    cause: c\n    fix: f\n",
		"bad confidence": "version: 1\nsignatures:\n  - id: A\n    severity: critical\n    confidence: sure\n    match:\n      all:\n        - source: request\n    cause: c\n    fix: f\n",
		"missing cause":  "version: 1\nsignatures:\n  - id: A\n    severity: critical\n    confidence: high\n    match:\n      all:\n        - source: request\n    fix: f\n",
		"no clauses":     "version: 1\nsignatures:\n  - id: A\n    severity: critical\n    confidence: high\n    cause: c\n    fix: f\n",
		"bad source":     "version: 1\nsignatures:\n  - id: A\n    severity: critical\n    confidence: high\n    match:\n      all:\n        - source: nowhere\n    cause: c\n    fix: f\n",
		"bad regex":      "version: 1\nsignatures:\n  - id: A\n    severity: critical\n    confidence: high\n    match:\n      all:\n        - source: event\n          regex:\n            message: \"[\"\n    cause: c\n    fix: f\n",
	}
	for name, input := range cases {
		if _, err := parseSignatures([]byte(input)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

type signatureFixture struct {
	positive []Evidence
	nearMiss []Evidence
}

func evidenceAt(now time.Time, source string, age time.Duration, fields map[string]string) Evidence {
	return Evidence{
		Source:     source,
		Object:     source + "/example",
		Fields:     fields,
		ObservedAt: timePtr(now.Add(-age)),
		Raw:        source + " evidence",
	}
}

func TestSignatureFixtures(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	fixtures := map[string]signatureFixture{
		"PROVISIONING_REQUEST_FAILED": {
			positive: []Evidence{evidenceAt(now, "request", 0, map[string]string{"phase": "failed", "details": "boom", "uuid": prUUID})},
			nearMiss: []Evidence{evidenceAt(now, "request", 0, map[string]string{"phase": "fulfilled", "details": "ok", "uuid": prUUID})},
		},
		"CLUSTER_INSTANCE_RENDER_FAILED": {
			positive: []Evidence{evidenceAt(now, "requestCondition", 0, map[string]string{"type": "ClusterInstanceRendered", "status": "False", "message": "bad params"})},
			nearMiss: []Evidence{evidenceAt(now, "requestCondition", 0, map[string]string{"type": "ClusterInstanceRendered", "status": "True"})},
		},
		"BMH_PROVISIONING_STALLED": {
			positive: []Evidence{evidenceAt(now, "bmh", 31*time.Minute, map[string]string{"state": "provisioning"})},
			nearMiss: []Evidence{evidenceAt(now, "bmh", 10*time.Minute, map[string]string{"state": "provisioning"})},
		},
		"BMH_INSPECTION_FAILED": {
			positive: []Evidence{evidenceAt(now, "bmh", 31*time.Minute, map[string]string{"state": "inspecting"})},
			nearMiss: []Evidence{evidenceAt(now, "bmh", 10*time.Minute, map[string]string{"state": "inspecting"})},
		},
		"IMAGE_PULL_FAILED": {
			positive: []Evidence{evidenceAt(now, "event", 0, map[string]string{"message": "Failed to pull image: ImagePullBackOff"})},
			nearMiss: []Evidence{evidenceAt(now, "event", 0, map[string]string{"message": "Successfully pulled image"})},
		},
		"MANAGED_CLUSTER_IMPORT_FAILED": {
			positive: []Evidence{evidenceAt(now, "managedCluster", 0, map[string]string{"importFailed": "true", "importMessage": "dial timeout"})},
			nearMiss: []Evidence{evidenceAt(now, "managedCluster", 0, map[string]string{"importFailed": "false", "importMessage": ""})},
		},
		"MANAGED_CLUSTER_UNAVAILABLE": {
			positive: []Evidence{evidenceAt(now, "managedCluster", 0, map[string]string{"available": "False"})},
			nearMiss: []Evidence{evidenceAt(now, "managedCluster", 0, map[string]string{"available": "True"})},
		},
		"ACM_POLICY_NONCOMPLIANT": {
			positive: []Evidence{evidenceAt(now, "policy", 0, map[string]string{"compliant": "NonCompliant"})},
			nearMiss: []Evidence{evidenceAt(now, "policy", 0, map[string]string{"compliant": "Compliant"})},
		},
		"O2_CRITICAL_ALARM": {
			positive: []Evidence{evidenceAt(now, "alarm", 0, map[string]string{"severity": "CRITICAL", "text": "degraded"})},
			nearMiss: []Evidence{evidenceAt(now, "alarm", 0, map[string]string{"severity": "WARNING", "text": "degraded"})},
		},
		"NODE_ALLOCATION_PENDING": {
			positive: []Evidence{evidenceAt(now, "nodeAllocationCondition", 16*time.Minute, map[string]string{"type": "Provisioned", "status": "False"})},
			nearMiss: []Evidence{evidenceAt(now, "nodeAllocationCondition", 5*time.Minute, map[string]string{"type": "Provisioned", "status": "False"})},
		},
		"AGENT_NOT_READY": {
			positive: []Evidence{evidenceAt(now, "agent", 0, map[string]string{"state": "insufficient"})},
			nearMiss: []Evidence{evidenceAt(now, "agent", 0, map[string]string{"state": "installed", "stage": "Done"})},
		},
		"HARDWARE_CONFIGURATION_FAILED": {
			positive: []Evidence{evidenceAt(now, "requestCondition", 16*time.Minute, map[string]string{"type": "HardwareConfigured", "status": "False"})},
			nearMiss: []Evidence{evidenceAt(now, "requestCondition", 16*time.Minute, map[string]string{"type": "HardwareConfigured", "status": "True"})},
		},
	}
	signatures, err := LoadSignatures()
	if err != nil {
		t.Fatal(err)
	}
	if len(fixtures) != len(signatures) {
		t.Errorf("fixtures cover %d signatures, loaded %d", len(fixtures), len(signatures))
	}
	for _, sig := range signatures {
		fixture, ok := fixtures[sig.ID]
		if !ok {
			t.Errorf("%s has no fixture", sig.ID)
			continue
		}
		findings := matchSignatures(fixture.positive, []Signature{sig}, now)
		if len(findings) != 1 || findings[0].ID != sig.ID {
			t.Errorf("%s: positive fixture did not match: %+v", sig.ID, findings)
			continue
		}
		if len(findings[0].Evidence) == 0 {
			t.Errorf("%s: finding has no evidence", sig.ID)
		}
		if near := matchSignatures(fixture.nearMiss, []Signature{sig}, now); len(near) != 0 {
			t.Errorf("%s: near-miss fixture matched: %+v", sig.ID, near)
		}
	}
}

func TestSignatureRankingAndTemplates(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	signatures, err := LoadSignatures()
	if err != nil {
		t.Fatal(err)
	}
	evidence := []Evidence{
		evidenceAt(now, "managedCluster", 0, map[string]string{"available": "False", "name": "example"}),
		evidenceAt(now, "alarm", 0, map[string]string{"severity": "CRITICAL", "text": "degraded"}),
		evidenceAt(now, "request", 0, map[string]string{"phase": "failed", "details": "boom", "uuid": prUUID}),
	}
	findings := matchSignatures(evidence, signatures, now)
	if len(findings) != 3 {
		t.Fatalf("findings = %d: %+v", len(findings), findings)
	}
	if findings[0].ID != "PROVISIONING_REQUEST_FAILED" || !findings[0].Terminal {
		t.Errorf("first = %s", findings[0].ID)
	}
	if findings[1].ID != "O2_CRITICAL_ALARM" || findings[2].ID != "MANAGED_CLUSTER_UNAVAILABLE" {
		t.Errorf("order = %s, %s", findings[1].ID, findings[2].ID)
	}
	if !strings.Contains(findings[0].Cause, "boom") {
		t.Errorf("cause did not render evidence: %q", findings[0].Cause)
	}
	if !strings.Contains(findings[0].Verify, prUUID) {
		t.Errorf("verify did not render uuid: %q", findings[0].Verify)
	}
}

func TestSortFindingsTieBreak(t *testing.T) {
	findings := []Finding{
		{ID: "B", Severity: "warning", Confidence: "high"},
		{ID: "A", Severity: "warning", Confidence: "high"},
	}
	sortFindings(findings)
	if findings[0].ID != "A" || findings[1].ID != "B" {
		t.Errorf("order = %s, %s", findings[0].ID, findings[1].ID)
	}
}

func TestMatchClauseRequiresTimestampForAge(t *testing.T) {
	clause := EvidenceClause{Source: "bmh", Where: map[string]string{"state": "provisioning"}, OlderThan: 30 * time.Minute}
	ev := Evidence{Source: "bmh", Fields: map[string]string{"state": "provisioning"}}
	if got := matchClause(clause, []Evidence{ev}, time.Now()); len(got) != 0 {
		t.Errorf("age matched without a timestamp: %+v", got)
	}
}
