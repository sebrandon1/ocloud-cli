// Package version selects label keys, template shape and API behaviour by
// O-Cloud Manager release.
//
// The operator's labels, ClusterInstance layout and O2 token rules change
// between releases; a Profile carries the values a given release uses so new
// releases only need a new entry. Values were read from oran-o2ims
// release-4.22 (v4.22.x), release-5.0 (v5.0.x) and main (v5.1.x).
package version

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// NodesLayout is where ClusterInstance nodes live in the defaults ConfigMap
// and in a ProvisioningRequest's clusterInstanceParameters.
type NodesLayout string

const (
	// NodesTopLevel is `nodes: [...]` (release-4.22).
	NodesTopLevel NodesLayout = "nodes"
	// NodesInGroups is `nodeGroups: [{name, nodes: [...]}]`, merged by
	// name; a top-level nodes list is rejected (5.x).
	NodesInGroups NodesLayout = "nodeGroups"
)

// TokenAudience is how an O2 IMS bearer token must be minted.
type TokenAudience string

const (
	// AudienceDefault means the services reject tokens minted with --audience
	// and expect the API server's default audience (v4.22.x).
	AudienceDefault TokenAudience = "default"
	// AudiencePerService means the token lists every O2 service as an audience.
	AudiencePerService TokenAudience = "per-service"
)

// O2Services are the audiences an AudiencePerService token carries.
var O2Services = []string{"alarms-server", "resource-server", "cluster-server", "artifacts-server", "provisioning-server"}

// ServiceAudiences returns the audiences a token for this profile carries:
// none when the release rejects audienced tokens, otherwise every O2 service
// plus the release's extras.
func (p Profile) ServiceAudiences() []string {
	if p.TokenAudience != AudiencePerService {
		return nil
	}
	return append(slices.Clone(O2Services), p.ExtraTokenAudiences...)
}

// Profile holds the release-specific identifiers ocloud depends on.
type Profile struct {
	Release            string
	Verified           bool // tested against a live hub of this release
	ResourcePoolLabel  string
	BootInterfaceLabel string
	InventoryGroup     string

	// Template and provisioning shape.
	Nodes                 NodesLayout
	TemplateDir           string // embedded template set under templates/
	PolicyNamespacePrefix string // the <cluster>-pg ConfigMap goes to <prefix><template-ns>
	ClusterVersionLabel   string // required in extraLabels.ManagedCluster
	TemplateIDLabel       string // set on the ManagedCluster by the operator

	// O2 IMS API.
	TokenAudience TokenAudience
	// ExtraTokenAudiences are audiences a per-service token carries beyond
	// O2Services, for servers this release adds. An entry for a server the hub
	// does not run is harmless: TokenReview only matches its own audience.
	ExtraTokenAudiences []string

	// FirmwareCatalog reports whether the clcm.openshift.io FirmwareCatalog
	// CRD exists in this release.
	FirmwareCatalog bool

	// ManagedServiceAccount reports whether the hub needs that MCE add-on.
	ManagedServiceAccount bool
	// ClusterVersionUpgrade reports whether the release carries out
	// clusterVersion upgrades; release-4.22 accepts them and does nothing.
	ClusterVersionUpgrade bool

	// AlarmsAPIVersion is the monitoring API the alarms server serves.
	AlarmsAPIVersion string
}

// Values that have not changed between releases. Code that is not yet
// release-aware uses them directly.
const (
	LabelResourcePool  = "resources.clcm.openshift.io/resourcePoolName"
	LabelBootInterface = "interfacelabel.clcm.openshift.io/boot-interface"
	// LabelTemplateID marks the ManagedClusters O-Cloud Manager provisioned.
	LabelTemplateID = "clustertemplates.clcm.openshift.io/templateId"
	inventoryGroup  = "ocloud.openshift.io"
	policyNSPrefix  = "ztp-"
	clusterVersion  = "cluster-version"
)

// Profiles is keyed by major.minor release.
var Profiles = map[string]Profile{
	"4.22": {
		Release:               "4.22",
		Verified:              true,
		ResourcePoolLabel:     LabelResourcePool,
		BootInterfaceLabel:    LabelBootInterface,
		InventoryGroup:        inventoryGroup,
		Nodes:                 NodesTopLevel,
		TemplateDir:           "4.22",
		PolicyNamespacePrefix: policyNSPrefix,
		ClusterVersionLabel:   clusterVersion,
		TemplateIDLabel:       LabelTemplateID,
		TokenAudience:         AudienceDefault,
		FirmwareCatalog:       false,
		AlarmsAPIVersion:      "v1",
	},
	// release-5.0 also accepts the deprecated top-level nodes list, so only
	// what ocloud renders differs from what the hub takes.
	"5.0": {
		Release:               "5.0",
		Verified:              true,
		ResourcePoolLabel:     LabelResourcePool,
		BootInterfaceLabel:    LabelBootInterface,
		InventoryGroup:        inventoryGroup,
		Nodes:                 NodesInGroups,
		TemplateDir:           "5.1",
		PolicyNamespacePrefix: policyNSPrefix,
		ClusterVersionLabel:   clusterVersion,
		TemplateIDLabel:       LabelTemplateID,
		TokenAudience:         AudiencePerService,
		FirmwareCatalog:       true,
		ManagedServiceAccount: true,
		ClusterVersionUpgrade: true,
		AlarmsAPIVersion:      "v1",
	},
	"5.1": {
		Release:               "5.1",
		ResourcePoolLabel:     LabelResourcePool,
		BootInterfaceLabel:    LabelBootInterface,
		InventoryGroup:        inventoryGroup,
		Nodes:                 NodesInGroups,
		TemplateDir:           "5.1",
		PolicyNamespacePrefix: policyNSPrefix,
		ClusterVersionLabel:   clusterVersion,
		TemplateIDLabel:       LabelTemplateID,
		TokenAudience:         AudiencePerService,
		FirmwareCatalog:       true,
		ManagedServiceAccount: true,
		ClusterVersionUpgrade: true,
		AlarmsAPIVersion:      "v2",
		// The performance server is Tech Preview behind its own audience.
		ExtraTokenAudiences: []string{"performance-server"},
	},
}

// Default is the profile used when no hub version is known, such as when
// rendering offline without --release.
const Default = "4.22"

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
// A bare "4.22" is accepted too.
func ProfileFor(v string) (Profile, bool) {
	if p, ok := Profiles[strings.TrimPrefix(v, "v")]; ok {
		return p, true
	}
	p, ok := Profiles[ParseMinor(v)]
	return p, ok
}

// RequireProfile is ProfileFor with an error naming the supported releases.
func RequireProfile(v string) (Profile, error) {
	if p, ok := ProfileFor(v); ok {
		return p, nil
	}
	return Profile{}, fmt.Errorf("no ocloud profile for O-Cloud Manager %q; supported releases: %s",
		v, strings.Join(Releases(), ", "))
}

// Releases lists the supported major.minor releases in order.
func Releases() []string {
	out := make([]string, 0, len(Profiles))
	for r := range Profiles {
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}
