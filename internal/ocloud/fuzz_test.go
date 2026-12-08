package ocloud

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// FuzzValidateHardwareProfile feeds arbitrary manifests to the validator. It
// reads deeply nested maps and parses firmware URLs, so the failure worth
// finding is a panic on a shape it did not anticipate.
func FuzzValidateHardwareProfile(f *testing.F) {
	f.Add([]byte(`{"apiVersion":"clcm.openshift.io/v1alpha1","kind":"HardwareProfile",` +
		`"spec":{"bios":{"a":"b"},"biosFirmware":{"url":"https://example.com/fw.bin"}}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		u := &unstructured.Unstructured{}
		if err := u.UnmarshalJSON(data); err != nil {
			return
		}
		if checks := ValidateHardwareProfile(u); len(checks) == 0 {
			t.Fatal("a profile must always produce at least one check")
		}
	})
}
