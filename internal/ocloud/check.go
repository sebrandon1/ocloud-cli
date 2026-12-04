package ocloud

// CheckStatus is the outcome of one pre-flight or verification check.
type CheckStatus string

// Check outcomes. Only FAIL makes a command exit non-zero.
const (
	CheckOK   CheckStatus = "OK"
	CheckWarn CheckStatus = "WARN"
	CheckFail CheckStatus = "FAIL"
)

// Check is one line of a check report.
type Check struct {
	Name   string      `json:"name" yaml:"name"`
	Status CheckStatus `json:"status" yaml:"status"`
	Detail string      `json:"detail,omitempty" yaml:"detail,omitempty"`
}

// AnyFailed reports whether any check failed.
func AnyFailed(checks []Check) bool {
	for _, c := range checks {
		if c.Status == CheckFail {
			return true
		}
	}
	return false
}

func ok(name, detail string) Check   { return Check{Name: name, Status: CheckOK, Detail: detail} }
func warn(name, detail string) Check { return Check{Name: name, Status: CheckWarn, Detail: detail} }
func fail(name, detail string) Check { return Check{Name: name, Status: CheckFail, Detail: detail} }
