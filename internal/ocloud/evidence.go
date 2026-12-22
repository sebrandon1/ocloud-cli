package ocloud

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/sebrandon1/go-toolbox/yamlx"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/o2"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

// EvidenceSchema is the versioned CI evidence manifest shape.
const EvidenceSchema = "ocloud.evidence/v1"

// EvidenceOptions configures a CI evidence directory.
type EvidenceOptions struct {
	Dir           string
	Report        *ScenarioReport
	Values        *ProvisionValues
	Profile       version.Profile
	Clients       *kube.Clients
	O2            *o2.Client
	O2Version     string
	IncludeBundle bool
	CLIVersion    string
	Now           time.Time
}

// EvidenceManifest indexes the artifacts written for CI.
type EvidenceManifest struct {
	Schema     string            `json:"schema" yaml:"schema"`
	Created    time.Time         `json:"created" yaml:"created"`
	Cluster    string            `json:"cluster" yaml:"cluster"`
	UUID       string            `json:"uuid,omitempty" yaml:"uuid,omitempty"`
	Files      map[string]string `json:"files" yaml:"files"`
	MustGather string            `json:"mustGather,omitempty" yaml:"mustGather,omitempty"`
	Complete   bool              `json:"complete" yaml:"complete"`
}

// EvidenceCollectionError marks a failure to collect the optional support
// bundle, as opposed to a failure to write the evidence files themselves.
type EvidenceCollectionError struct{ Err error }

func (e *EvidenceCollectionError) Error() string {
	if e == nil || e.Err == nil {
		return "evidence collection failed"
	}
	return "evidence collection failed: " + e.Err.Error()
}

func (e *EvidenceCollectionError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// WriteEvidence writes a deterministic evidence directory: the scenario
// report, redacted input, a step timeline, and on failure a must-gather
// bundle. It returns an error if the directory cannot be written.
func WriteEvidence(ctx context.Context, opts EvidenceOptions) (*EvidenceManifest, error) {
	if opts.Dir == "" {
		return nil, fmt.Errorf("evidence directory is required")
	}
	if info, err := os.Stat(opts.Dir); err == nil {
		if !info.IsDir() {
			return nil, fmt.Errorf("evidence path %s is not a directory", opts.Dir)
		}
		entries, err := os.ReadDir(opts.Dir)
		if err != nil {
			return nil, err
		}
		if len(entries) > 0 {
			return nil, fmt.Errorf("evidence directory %s is not empty", opts.Dir)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if err := os.MkdirAll(opts.Dir, 0o700); err != nil {
		return nil, err
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	manifest := &EvidenceManifest{
		Schema:   EvidenceSchema,
		Created:  now.UTC(),
		Files:    map[string]string{},
		Complete: true,
	}
	if opts.Report != nil {
		manifest.Cluster = opts.Report.Cluster
		manifest.UUID = opts.Report.UUID
		report := *opts.Report
		report.Steps = append([]ScenarioStep(nil), opts.Report.Steps...)
		for i := range report.Steps {
			report.Steps[i].Detail = RedactText(report.Steps[i].Detail)
		}
		if err := writeEvidenceJSON(opts.Dir, "scenario.json", &report, manifest.Files); err != nil {
			return nil, err
		}
		if err := writeEvidenceJSON(opts.Dir, "timeline.json", report.Steps, manifest.Files); err != nil {
			return nil, err
		}
	}
	if opts.Values != nil {
		raw, err := yamlx.Marshal(opts.Values)
		if err != nil {
			return nil, err
		}
		redacted, _, err := redactValues(raw, "values.yaml")
		if err != nil {
			return nil, err
		}
		var values map[string]any
		if err := yamlx.Unmarshal(redacted, &values); err != nil {
			return nil, err
		}
		if params, ok := values["templateParameters"].(map[string]any); ok {
			values["templateParameters"] = redactPlanValue("templateParameters", params)
		}
		redacted, err = yamlx.Marshal(values)
		if err != nil {
			return nil, err
		}
		if err := writeMustGatherFile(opts.Dir, "values.yaml", append(redacted, '\n'), manifest.Files); err != nil {
			return nil, err
		}
	}
	if opts.IncludeBundle {
		bundle, err := CollectMustGather(ctx, opts.Clients, MustGatherOptions{
			Dest:       opts.Dir,
			Cluster:    manifest.Cluster,
			NoLogs:     true,
			Now:        now,
			CLIVersion: opts.CLIVersion,
			Profile:    opts.Profile,
			O2:         opts.O2,
			O2Version:  opts.O2Version,
		})
		if err != nil {
			return nil, &EvidenceCollectionError{Err: err}
		}
		manifest.MustGather = filepath.Base(bundle.Dir)
		manifest.Complete = bundle.Manifest.Complete
		if err := hashEvidenceTree(opts.Dir, manifest.MustGather, manifest.Files); err != nil {
			return nil, err
		}
		if err := hashEvidenceFile(opts.Dir, manifest.MustGather+".tar.gz", manifest.Files); err != nil {
			return nil, err
		}
	}
	manifestData, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeMustGatherFile(opts.Dir, "manifest.json", append(manifestData, '\n'), map[string]string{}); err != nil {
		return nil, err
	}
	return manifest, nil
}

func writeEvidenceJSON(root, rel string, value any, hashes map[string]string) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return writeMustGatherFile(root, rel, append(data, '\n'), hashes)
}

func hashEvidenceFile(root, rel string, hashes map[string]string) error {
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	hashes[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
	return nil
}

func hashEvidenceTree(root, dir string, hashes map[string]string) error {
	return filepath.Walk(filepath.Join(root, dir), func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("refusing to hash non-regular file %s", path)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		return hashEvidenceFile(root, filepath.ToSlash(rel), hashes)
	})
}
