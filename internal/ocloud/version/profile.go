// Package version selects label keys and samples by O-Cloud Manager release.
//
// The operator's resource labels and sample manifests change between
// releases; a Profile carries the values a given release uses so new
// releases only need a new entry.
package version

import "regexp"

// Profile holds the release-specific identifiers ocloud depends on.
type Profile struct {
	Release            string
	ResourcePoolLabel  string
	BootInterfaceLabel string
	InventoryGroup     string
}

// Profiles is keyed by major.minor release.
var Profiles = map[string]Profile{
	"4.22": {
		Release:            "4.22",
		ResourcePoolLabel:  "resources.clcm.openshift.io/resourcePoolName",
		BootInterfaceLabel: "interfacelabel.clcm.openshift.io/boot-interface",
		InventoryGroup:     "ocloud.openshift.io",
	},
}

var minorRe = regexp.MustCompile(`(\d+)\.(\d+)\.`)

// ParseMinor turns "4.22.3", "v4.22.0" or "oran-o2ims.v4.22.0" into "4.22".
func ParseMinor(v string) string {
	m := minorRe.FindStringSubmatch(v)
	if m == nil {
		return ""
	}
	return m[1] + "." + m[2]
}

// ProfileFor returns the profile for a release string such as "4.22.3".
func ProfileFor(v string) (Profile, bool) {
	p, ok := Profiles[ParseMinor(v)]
	return p, ok
}
