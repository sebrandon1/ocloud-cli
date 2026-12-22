package ocloud

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScenarioJUnit(t *testing.T) {
	report := &ScenarioReport{
		Cluster: "example",
		Elapsed: "1m2.5s",
		Steps: []ScenarioStep{
			{Name: "create", Result: StepPass, Elapsed: "1.5s", Detail: "created"},
			{Name: "verify cluster", Result: StepFail, Elapsed: "2s", Detail: "password=hunter2"},
			{Name: "teardown", Result: StepSkip, Detail: "an earlier step failed"},
		},
	}
	data, err := ScenarioJUnit(report)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, want := range []string{`<testsuite`, `tests="3"`, `failures="1"`, `skipped="1"`, `time="62.500"`, `<failure`, `<skipped`, `password=&lt;redacted&gt;`} {
		if !strings.Contains(text, want) {
			t.Errorf("JUnit missing %q:\n%s", want, text)
		}
	}
	var suite JUnitTestSuite
	if err := xml.Unmarshal(data, &suite); err != nil {
		t.Fatalf("parse JUnit: %v", err)
	}
	if suite.Tests != 3 || suite.Failures != 1 || suite.Skipped != 1 {
		t.Errorf("suite = %+v", suite)
	}

	path := filepath.Join(t.TempDir(), "junit", "report.xml")
	if err := WriteJUnit(path, report); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o", info.Mode().Perm())
	}
	if err := WriteJUnit(t.TempDir(), report); err == nil {
		t.Error("directory as JUnit path accepted")
	}
	if got := junitSeconds("not-a-duration"); got != "0.000" {
		t.Errorf("invalid duration = %q", got)
	}
	if got := junitSeconds(""); got != "0.000" {
		t.Errorf("empty duration = %q", got)
	}
}
