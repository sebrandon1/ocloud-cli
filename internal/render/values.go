package render

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

// Values is the input of `template scaffold`.
type Values struct {
	Name           string   `yaml:"name"`
	Version        string   `yaml:"version"`
	Namespace      string   `yaml:"namespace"`
	Topology       string   `yaml:"topology"`
	Release        string   `yaml:"release"`
	ImageSet       string   `yaml:"imageSet"`
	ClusterVersion string   `yaml:"clusterVersion"`
	BaseDomain     string   `yaml:"baseDomain"`
	MachineNetwork string   `yaml:"machineNetwork"`
	NTPSources     []string `yaml:"ntpSources"`
	ServerType     string   `yaml:"serverType"`
	BootInterface  string   `yaml:"bootInterface"`
	RootDisk       string   `yaml:"rootDisk"`
	Workers        int      `yaml:"workers"`
	InstallTimeout string   `yaml:"installTimeout"`

	SSHPublicKeyFile string `yaml:"sshPublicKeyFile"`
	PullSecretFile   string `yaml:"pullSecretFile"`

	// UpgradeDefaults becomes templateDefaults.upgradeDefaults, for a
	// template that upgrades a cluster to its release.
	UpgradeDefaults map[string]any `yaml:"upgradeDefaults"`
	// ExtraIPs are addresses the node must keep answering on at day 0, such
	// as the API and ingress VIPs a multi-node DNS record points at. They are
	// rendered as an extra-manifests ConfigMap the template references.
	ExtraIPs []string `yaml:"extraIPs"`
	// OCMVersion is the O-Cloud Manager release whose layout to render when
	// neither --ocm-version nor a hub says.
	OCMVersion string `yaml:"ocmVersion"`
	// NodeNetworkConfig is rendered as nodeNetwork.config on every node
	// default: the addresses, DNS and routes the node keeps from install on.
	// O-Cloud Manager 5.0 rejects a null config, so supply it there.
	NodeNetworkConfig map[string]any `yaml:"nodeNetworkConfig"`

	// Loaded from the files above; never written back out.
	SSHPublicKey string `yaml:"-"`
	PullSecret   string `yaml:"-"`
}

// homeDir is swapped in tests.
var homeDir = os.UserHomeDir

// LoadValues reads a values file and the files it points at. Relative
// paths resolve against the values file's directory.
func LoadValues(path string) (*Values, error) {
	v, err := ReadValues(path)
	if err != nil {
		return nil, fmt.Errorf("reading values %s: %w", path, err)
	}
	v.applyDefaults()
	dir := filepath.Dir(path)

	if v.PullSecretFile == "" {
		return nil, fmt.Errorf("%s: pullSecretFile is required", path)
	}
	b, err := os.ReadFile(resolve(dir, v.PullSecretFile))
	if err != nil {
		return nil, fmt.Errorf("reading pull secret: %w", err)
	}
	// Kept byte for byte so it compares equal to the hub's copy.
	v.PullSecret = string(b)

	keyFile := v.SSHPublicKeyFile
	if keyFile == "" {
		keyFile = DefaultSSHKey()
	}
	if keyFile != "" {
		b, err := os.ReadFile(resolve(dir, keyFile))
		if err != nil {
			return nil, fmt.Errorf("reading SSH public key: %w", err)
		}
		v.SSHPublicKey = strings.TrimSpace(string(b))
	}
	return v, nil
}

func (v *Values) applyDefaults() {
	if v.Topology == "" {
		v.Topology = string(SNO)
	}
	if v.Namespace == "" {
		v.Namespace = v.Name
	}
	if v.ClusterVersion == "" {
		v.ClusterVersion = v.Version
	}
	if v.InstallTimeout == "" {
		v.InstallTimeout = "150m"
	}
	if v.Workers == 0 && v.Topology == string(Std) {
		v.Workers = 2
	}
}

// resolve expands ~ and makes relative paths relative to dir.
func resolve(dir, p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if home, err := homeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(dir, p)
}

// DefaultSSHKey picks the user's own public key, preferring ed25519. It
// never falls back to a key copied from a cluster.
func DefaultSSHKey() string {
	home, err := homeDir()
	if err != nil {
		return ""
	}
	matches, _ := filepath.Glob(filepath.Join(home, ".ssh", "id_*.pub"))
	sort.Slice(matches, func(i, j int) bool {
		ei, ej := strings.Contains(matches[i], "ed25519"), strings.Contains(matches[j], "ed25519")
		if ei != ej {
			return ei
		}
		return matches[i] < matches[j]
	})
	if len(matches) == 0 {
		return ""
	}
	return matches[0]
}

// Validate checks the values before rendering.
func (v *Values) Validate() error {
	for _, f := range []struct{ name, value string }{
		{"name", v.Name}, {"version", v.Version}, {"namespace", v.Namespace},
	} {
		if f.value == "" {
			return fmt.Errorf("%s is required", f.name)
		}
		if errs := validation.IsDNS1123Label(f.value); len(errs) > 0 {
			return fmt.Errorf("%s %q is not valid: %s", f.name, f.value, errs[0])
		}
	}
	for _, f := range []struct{ name, value string }{
		{"release", v.Release}, {"imageSet", v.ImageSet}, {"baseDomain", v.BaseDomain},
		{"machineNetwork", v.MachineNetwork}, {"serverType", v.ServerType},
		{"bootInterface", v.BootInterface}, {"pullSecret", v.PullSecret},
	} {
		if f.value == "" {
			return fmt.Errorf("%s is required", f.name)
		}
	}
	if _, _, err := net.ParseCIDR(v.MachineNetwork); err != nil {
		return fmt.Errorf("machineNetwork %q is not a CIDR", v.MachineNetwork)
	}
	if _, err := ParseTopology(v.Topology); err != nil {
		return err
	}
	if v.Workers < 0 {
		return fmt.Errorf("workers must not be negative")
	}
	if v.RootDisk != "" && !strings.HasPrefix(v.RootDisk, "/dev/") {
		return fmt.Errorf("rootDisk %q must be a /dev path, ideally /dev/disk/by-path/…", v.RootDisk)
	}
	return nil
}
