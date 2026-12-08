package render

import (
	"testing"

	"github.com/sebrandon1/go-toolbox/yamlx"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

// seedValues is a complete values file. Without a valid seed most inputs stop
// at Validate and never reach the templates.
const seedValues = `name: example-sno
version: v4-22-1
namespace: example-sno-v4-22
topology: sno
release: 4.22.1
imageSet: img4.22.1-x86-64-appsub
baseDomain: example.com
machineNetwork: 192.0.2.0/24
ntpSources: [time.example.com]
serverType: example-type
bootInterface: ens3f0
`

// FuzzRenderValues feeds arbitrary values into the renderer. The failures
// worth finding are a panic in Validate or in template execution, and render
// output that does not marshal back as YAML.
func FuzzRenderValues(f *testing.F) {
	f.Add([]byte(seedValues))
	profile, err := version.RequireProfile(version.Default)
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		v := &Values{}
		if err := yamlx.Unmarshal(data, v); err != nil {
			return
		}
		v.applyDefaults()
		// LoadValues reads the pull secret from a file; supply it so a valid
		// values file reaches Render.
		if v.PullSecret == "" {
			v.PullSecret = "{}"
		}
		objs, err := Render(v, profile)
		if err != nil {
			return
		}
		if _, err := yamlx.Marshal(objs); err != nil {
			t.Fatalf("rendered objects do not marshal: %v", err)
		}
	})
}
