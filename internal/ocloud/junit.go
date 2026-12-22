package ocloud

import (
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/sebrandon1/ocloud-cli/internal/fileutil"
)

// JUnitTestSuite is the CI-facing XML shape for one scenario run.
type JUnitTestSuite struct {
	XMLName   xml.Name        `xml:"testsuite"`
	Name      string          `xml:"name,attr"`
	Tests     int             `xml:"tests,attr"`
	Failures  int             `xml:"failures,attr"`
	Skipped   int             `xml:"skipped,attr"`
	Time      string          `xml:"time,attr"`
	TestCases []JUnitTestCase `xml:"testcase"`
}

// JUnitTestCase is one scenario step.
type JUnitTestCase struct {
	Name      string        `xml:"name,attr"`
	ClassName string        `xml:"classname,attr,omitempty"`
	Time      string        `xml:"time,attr,omitempty"`
	Skipped   *JUnitSkipped `xml:"skipped,omitempty"`
	Failure   *JUnitFailure `xml:"failure,omitempty"`
	SystemOut string        `xml:"system-out,omitempty"`
}

// JUnitSkipped marks a skipped step.
type JUnitSkipped struct {
	Message string `xml:"message,attr,omitempty"`
}

// JUnitFailure marks a failed step.
type JUnitFailure struct {
	Message string `xml:"message,attr,omitempty"`
	Type    string `xml:"type,attr,omitempty"`
	Body    string `xml:",chardata"`
}

// ScenarioJUnit renders a scenario report as JUnit XML.
func ScenarioJUnit(report *ScenarioReport) ([]byte, error) {
	suite := JUnitTestSuite{
		Name:  "ocloud.test",
		Time:  junitSeconds(report.Elapsed),
		Tests: len(report.Steps),
	}
	for _, step := range report.Steps {
		test := JUnitTestCase{
			Name:      step.Name,
			ClassName: report.Cluster,
			Time:      junitSeconds(step.Elapsed),
			SystemOut: RedactText(step.Detail),
		}
		switch step.Result {
		case StepFail:
			suite.Failures++
			test.Failure = &JUnitFailure{
				Message: RedactText(step.Detail),
				Type:    "ScenarioStepFailed",
				Body:    RedactText(step.Detail),
			}
		case StepSkip:
			suite.Skipped++
			test.Skipped = &JUnitSkipped{Message: RedactText(step.Detail)}
		}
		suite.TestCases = append(suite.TestCases, test)
	}
	body, err := xml.MarshalIndent(suite, "", "  ")
	if err != nil {
		return nil, err
	}
	return append([]byte(xml.Header), append(body, '\n')...), nil
}

func junitSeconds(value string) string {
	if value == "" {
		return "0.000"
	}
	d, err := time.ParseDuration(value)
	if err != nil {
		return "0.000"
	}
	return strconv.FormatFloat(d.Seconds(), 'f', 3, 64)
}

// WriteJUnit writes a scenario report as JUnit XML.
func WriteJUnit(path string, report *ScenarioReport) error {
	data, err := ScenarioJUnit(report)
	if err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	if err := fileutil.WritePrivate(path, data); err != nil {
		return fmt.Errorf("writing JUnit report: %w", err)
	}
	return nil
}
