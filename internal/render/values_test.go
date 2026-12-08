package render

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const minimalValues = `name: example
version: v4-22-1
release: 4.22.1
imageSet: img4.22.1-x86-64-appsub
baseDomain: example.com
machineNetwork: 192.0.2.0/24
serverType: example-type
bootInterface: ens3f0
pullSecretFile: ps.json
`

// withHome points homeDir at a temp directory for one test.
func withHome(t *testing.T, home string, err error) {
	t.Helper()
	prev := homeDir
	homeDir = func() (string, error) { return home, err }
	t.Cleanup(func() { homeDir = prev })
}

func writeValues(t *testing.T, body string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ps.json"), []byte("{\"auths\":{}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "values.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, path
}

func TestLoadValuesDefaults(t *testing.T) {
	home := t.TempDir()
	withHome(t, home, nil)
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, key := range map[string]string{"id_rsa.pub": "ssh-rsa AAAArsa\n", "id_ecdsa.pub": "ecdsa AAAAec\n", "id_ed25519.pub": "ssh-ed25519 AAAAed\n"} {
		if err := os.WriteFile(filepath.Join(home, ".ssh", name), []byte(key), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, path := writeValues(t, minimalValues)

	v, err := LoadValues(path)
	if err != nil {
		t.Fatal(err)
	}
	if v.Topology != "sno" || v.Namespace != "example" || v.ClusterVersion != "v4-22-1" || v.InstallTimeout != "150m" {
		t.Errorf("defaults = %+v", v)
	}
	if v.SSHPublicKey != "ssh-ed25519 AAAAed" {
		t.Errorf("SSHPublicKey = %q, want the ed25519 key", v.SSHPublicKey)
	}
	if v.PullSecret != "{\"auths\":{}}\n" {
		t.Errorf("PullSecret must be kept byte for byte, got %q", v.PullSecret)
	}
}

func TestLoadValuesExplicitKeyAndStd(t *testing.T) {
	withHome(t, t.TempDir(), nil)
	dir, path := writeValues(t, minimalValues+"topology: std\nsshPublicKeyFile: key.pub\n")
	if err := os.WriteFile(filepath.Join(dir, "key.pub"), []byte("ssh-ed25519 AAAAfile\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	v, err := LoadValues(path)
	if err != nil {
		t.Fatal(err)
	}
	if v.SSHPublicKey != "ssh-ed25519 AAAAfile" || v.Workers != 2 {
		t.Errorf("values = %+v", v)
	}
}

func TestLoadValuesNoSSHKey(t *testing.T) {
	withHome(t, t.TempDir(), nil)
	_, path := writeValues(t, minimalValues)
	v, err := LoadValues(path)
	if err != nil || v.SSHPublicKey != "" {
		t.Errorf("v = %+v, err = %v", v, err)
	}
}

func TestLoadValuesErrors(t *testing.T) {
	withHome(t, t.TempDir(), nil)
	cases := map[string]string{
		"missing pull secret file": strings.Replace(minimalValues, "ps.json", "absent.json", 1),
		"no pull secret":           strings.Replace(minimalValues, "pullSecretFile: ps.json\n", "", 1),
		"missing ssh key":          minimalValues + "sshPublicKeyFile: absent.pub\n",
		"invalid yaml":             "name: [",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			_, path := writeValues(t, body)
			if _, err := LoadValues(path); err == nil {
				t.Error("expected an error")
			}
		})
	}
}

func TestResolve(t *testing.T) {
	withHome(t, "/home/example", nil)
	if got := resolve("/values", "~/k.pub"); got != "/home/example/k.pub" {
		t.Errorf("tilde = %q", got)
	}
	if got := resolve("/values", "/abs/k.pub"); got != "/abs/k.pub" {
		t.Errorf("absolute = %q", got)
	}
	if got := resolve("/values", "k.pub"); got != "/values/k.pub" {
		t.Errorf("relative = %q", got)
	}
	withHome(t, "", os.ErrNotExist)
	if got := resolve("/values", "~/k.pub"); got != "/values/~/k.pub" {
		t.Errorf("tilde without home = %q", got)
	}
	if got := DefaultSSHKey(); got != "" {
		t.Errorf("defaultSSHKey without home = %q", got)
	}
}

func TestValidate(t *testing.T) {
	mutate := map[string]func(*Values){
		"no name":           func(v *Values) { v.Name = "" },
		"bad version":       func(v *Values) { v.Version = "V4.22" },
		"no release":        func(v *Values) { v.Release = "" },
		"no pull secret":    func(v *Values) { v.PullSecret = "" },
		"bad cidr":          func(v *Values) { v.MachineNetwork = "192.0.2.0" },
		"bad topology":      func(v *Values) { v.Topology = "edge" },
		"negative workers":  func(v *Values) { v.Workers = -1 },
		"relative rootDisk": func(v *Values) { v.RootDisk = "sda" },
	}
	for name, m := range mutate {
		t.Run(name, func(t *testing.T) {
			v := sampleValues(SNO)
			m(v)
			if err := v.Validate(); err == nil {
				t.Error("expected an error")
			}
		})
	}
	if err := sampleValues(Std).Validate(); err != nil {
		t.Errorf("valid values: %v", err)
	}
}
