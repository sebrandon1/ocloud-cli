package ocloud

import (
	"embed"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/sebrandon1/go-toolbox/yamlx"
)

// signatureFS holds the curated failure signatures. They are data, not
// generated at runtime, and every one is exercised by a fixture test.
//
//go:embed signatures.yaml
var signatureFS embed.FS

// Signature is one curated root-cause pattern.
type Signature struct {
	ID         string         `json:"id" yaml:"id"`
	Severity   string         `json:"severity" yaml:"severity"`
	Confidence string         `json:"confidence" yaml:"confidence"`
	Terminal   bool           `json:"terminal,omitempty" yaml:"terminal,omitempty"`
	Match      SignatureMatch `json:"match" yaml:"match"`
	Cause      string         `json:"cause" yaml:"cause"`
	Fix        string         `json:"fix" yaml:"fix"`
	KCS        string         `json:"kcs,omitempty" yaml:"kcs,omitempty"`
	Verify     string         `json:"verify,omitempty" yaml:"verify,omitempty"`
}

// SignatureMatch is an AND of all clauses plus an optional OR group.
type SignatureMatch struct {
	All []EvidenceClause `json:"all,omitempty" yaml:"all,omitempty"`
	Any []EvidenceClause `json:"any,omitempty" yaml:"any,omitempty"`
}

// EvidenceClause matches one piece of evidence. Where is exact matching;
// Regex is compiled at load time. OlderThan requires a timestamp.
type EvidenceClause struct {
	Source    string            `json:"source" yaml:"source"`
	Where     map[string]string `json:"where,omitempty" yaml:"where,omitempty"`
	Regex     map[string]string `json:"regex,omitempty" yaml:"regex,omitempty"`
	OlderThan time.Duration     `json:"olderThan,omitempty" yaml:"olderThan,omitempty"`
	compiled  map[string]*regexp.Regexp
}

type signatureFile struct {
	Version    int         `yaml:"version"`
	Signatures []Signature `yaml:"signatures"`
}

var validSignatureSources = map[string]bool{
	"request": true, "requestCondition": true, "node": true,
	"nodeAllocationCondition": true, "clusterInstanceCondition": true,
	"install": true, "installCondition": true, "agent": true,
	"managedCluster": true, "managedClusterCondition": true,
	"bmh": true, "bmhCondition": true, "policy": true,
	"event": true, "alarm": true, "log": true,
}

// LoadSignatures reads and validates the embedded signature set.
func LoadSignatures() ([]Signature, error) {
	data, err := signatureFS.ReadFile("signatures.yaml")
	if err != nil {
		return nil, err
	}
	return parseSignatures(data)
}

func parseSignatures(data []byte) ([]Signature, error) {
	var file signatureFile
	if err := yamlx.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("parsing signatures: %w", err)
	}
	if file.Version != 1 {
		return nil, fmt.Errorf("signatures: unsupported version %d", file.Version)
	}
	seen := map[string]bool{}
	for i := range file.Signatures {
		s := &file.Signatures[i]
		if s.ID == "" || seen[s.ID] {
			return nil, fmt.Errorf("signatures: duplicate or empty id %q", s.ID)
		}
		seen[s.ID] = true
		if !validSeverity(s.Severity) || !validConfidence(s.Confidence) {
			return nil, fmt.Errorf("signature %s: invalid severity %q or confidence %q", s.ID, s.Severity, s.Confidence)
		}
		if s.Cause == "" || s.Fix == "" {
			return nil, fmt.Errorf("signature %s: cause and fix are required", s.ID)
		}
		if len(s.Match.All) == 0 && len(s.Match.Any) == 0 {
			return nil, fmt.Errorf("signature %s: at least one match clause is required", s.ID)
		}
		for _, clauses := range [][]EvidenceClause{s.Match.All, s.Match.Any} {
			for i := range clauses {
				if err := compileClause(&clauses[i]); err != nil {
					return nil, fmt.Errorf("signature %s: %w", s.ID, err)
				}
			}
		}
	}
	return file.Signatures, nil
}

func validSeverity(s string) bool {
	return s == "critical" || s == "warning" || s == "info"
}

func validConfidence(c string) bool {
	return c == "high" || c == "medium" || c == "low"
}

func compileClause(c *EvidenceClause) error {
	if !validSignatureSources[c.Source] {
		return fmt.Errorf("unknown evidence source %q", c.Source)
	}
	c.compiled = map[string]*regexp.Regexp{}
	for field, expr := range c.Regex {
		re, err := regexp.Compile(expr)
		if err != nil {
			return fmt.Errorf("regex for %s: %w", field, err)
		}
		c.compiled[field] = re
	}
	return nil
}

func matchSignatures(evidence []Evidence, signatures []Signature, now time.Time) []Finding {
	var findings []Finding
	for _, sig := range signatures {
		matched := matchSignature(sig, evidence, now)
		if len(matched) == 0 {
			continue
		}
		first := matched[0]
		findings = append(findings, Finding{
			ID:         sig.ID,
			Severity:   sig.Severity,
			Confidence: sig.Confidence,
			Terminal:   sig.Terminal,
			Cause:      renderTemplate(sig.Cause, first),
			Evidence:   matched,
			NextStep:   renderTemplate(sig.Fix, first),
			KCS:        sig.KCS,
			Verify:     renderTemplate(sig.Verify, first),
		})
	}
	sortFindings(findings)
	return findings
}

func matchSignature(sig Signature, evidence []Evidence, now time.Time) []Evidence {
	var matched []Evidence
	for _, clause := range sig.Match.All {
		hits := matchClause(clause, evidence, now)
		if len(hits) == 0 {
			return nil
		}
		matched = append(matched, hits...)
	}
	if len(sig.Match.Any) > 0 {
		var anyEvidence []Evidence
		for _, clause := range sig.Match.Any {
			anyEvidence = append(anyEvidence, matchClause(clause, evidence, now)...)
		}
		if len(anyEvidence) == 0 {
			return nil
		}
		matched = append(matched, anyEvidence...)
	}
	return dedupeEvidence(matched)
}

func matchClause(clause EvidenceClause, evidence []Evidence, now time.Time) []Evidence {
	var out []Evidence
	for _, ev := range evidence {
		if ev.Source != clause.Source {
			continue
		}
		ok := true
		for field, want := range clause.Where {
			if ev.Fields[field] != want {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		for field, re := range clause.compiled {
			if !re.MatchString(ev.Fields[field]) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		if clause.OlderThan > 0 {
			if ev.ObservedAt == nil || ev.ObservedAt.IsZero() || now.Sub(*ev.ObservedAt) < clause.OlderThan {
				continue
			}
		}
		out = append(out, ev)
	}
	return out
}

func dedupeEvidence(in []Evidence) []Evidence {
	const maxEvidence = 12
	seen := map[string]bool{}
	out := make([]Evidence, 0, len(in))
	for _, ev := range in {
		key := ev.Source + "\x00" + ev.Object + "\x00" + ev.Raw
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, ev)
		if len(out) == maxEvidence {
			break
		}
	}
	return out
}

var placeholder = regexp.MustCompile(`\{\{(\w+)\}\}`)

func renderTemplate(text string, ev Evidence) string {
	if text == "" {
		return ""
	}
	return placeholder.ReplaceAllStringFunc(text, func(token string) string {
		key := token[2 : len(token)-2]
		if key == "object" {
			return ev.Object
		}
		return ev.Fields[key]
	})
}

func sortFindings(findings []Finding) {
	severity := map[string]int{"critical": 0, "warning": 1, "info": 2}
	confidence := map[string]int{"high": 0, "medium": 1, "low": 2}
	sort.SliceStable(findings, func(i, j int) bool {
		a, b := findings[i], findings[j]
		if a.Terminal != b.Terminal {
			return a.Terminal
		}
		if severity[a.Severity] != severity[b.Severity] {
			return severity[a.Severity] < severity[b.Severity]
		}
		if confidence[a.Confidence] != confidence[b.Confidence] {
			return confidence[a.Confidence] < confidence[b.Confidence]
		}
		return strings.Compare(a.ID, b.ID) < 0
	})
}

// HasTerminalBlocker reports whether any finding should make diagnose exit 2.
func (d *Diagnosis) HasTerminalBlocker() bool {
	if d == nil {
		return false
	}
	for _, f := range d.Findings {
		if f.Terminal {
			return true
		}
	}
	return false
}
