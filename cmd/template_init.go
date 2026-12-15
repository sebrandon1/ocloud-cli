package cmd

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
	"github.com/sebrandon1/ocloud-cli/internal/render"
)

// stdinIsTerminal is swapped in tests.
var stdinIsTerminal = func(r io.Reader) bool {
	f, ok := r.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

// initKey is one values key `template init` fills.
type initKey struct {
	key, flag, help string
	required        bool
	list            bool // comma-separated, written as a sequence
}

// initKeys are in the order they are asked: later defaults come from earlier
// answers.
var initKeys = []initKey{
	{key: "topology", flag: "topology", help: "sno, compact or std"},
	{key: "name", flag: "name", help: "ClusterTemplate name", required: true},
	{key: "namespace", flag: "namespace", help: "template namespace"},
	{key: "baseDomain", flag: "base-domain", help: "cluster base domain", required: true},
	{key: "machineNetwork", flag: "machine-network", help: "node network CIDR", required: true},
	{key: "imageSet", flag: "image-set", help: "ClusterImageSet", required: true},
	{key: "release", flag: "release", help: "OpenShift release of the image set", required: true},
	{key: "version", flag: "template-version", help: "template version", required: true},
	{key: "serverType", flag: "server-type", help: "BareMetalHost server-type label", required: true},
	{key: "bootInterface", flag: "boot-interface", help: "boot interface name", required: true},
	{key: "rootDisk", flag: "root-disk", help: "root disk /dev path (optional)"},
	{key: "workers", flag: "workers", help: "worker count (std only)"},
	{key: "ntpSources", flag: "ntp-sources", help: "NTP servers (optional)", list: true},
	{key: "extraIPs", flag: "extra-ips", help: "extra addresses the node must answer (optional)", list: true},
	{key: "pullSecretFile", flag: "pull-secret-file", help: "dockerconfigjson file", required: true},
	{key: "sshPublicKeyFile", flag: "ssh-public-key-file", help: "SSH public key file"},
	{key: "ocmVersion", flag: "ocm-version", help: "O-Cloud Manager release, if not " + version.Default},
}

// hubFacts is what `template init` can read instead of asking.
type hubFacts struct {
	ocmVersion  string
	imageSets   []ocloud.ImageSet
	serverTypes []string
}

func newTemplateInitCommand(opts *options) *cobra.Command {
	var (
		file           string
		nonInteractive bool
		offline        bool
		flags          = map[string]*string{}
	)
	cmd := &cobra.Command{
		Use:   "init -f FILE",
		Short: "Write a values file for `template scaffold`",
		Long: `Build a values file. What the hub knows is read from it (the O-Cloud
Manager release, image sets and server types), your SSH public key is found
in ~/.ssh, and the rest is asked for.

Questions are asked only on a terminal. With --non-interactive, or when stdin
is not a terminal, the file is built from the flags, and a missing value is an
error. Running it again offers the file's values as defaults.

It writes the file and stops: nothing is rendered or applied.`,
		Example: `  ocloud template init -f values.yaml`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			current, exists, err := currentValues(file)
			if err != nil {
				return err
			}
			var facts hubFacts
			if !offline {
				facts = readHubFacts(cmd, opts)
			}
			given := map[string]string{}
			for _, k := range initKeys {
				if cmd.Flags().Changed(k.flag) {
					given[k.key] = *flags[k.key]
				}
			}
			w := wizard{
				out:     cmd.ErrOrStderr(),
				current: current,
				given:   given,
				facts:   facts,
				answers: map[string]string{},
			}
			if !nonInteractive && stdinIsTerminal(cmd.InOrStdin()) {
				w.in = bufio.NewReader(cmd.InOrStdin())
			}
			fields, err := w.run(exists)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
				return err
			}
			wrote, err := render.SetValues(file, fields)
			if err != nil {
				return err
			}
			if !wrote {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s is unchanged\n", file)
				return nil
			}
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "wrote %s; next: ocloud template check -f %s\n", file, file)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVarP(&file, "file", "f", "", "values file to write")
	f.BoolVar(&nonInteractive, "non-interactive", false, "ask nothing; build the file from the flags")
	f.BoolVar(&offline, "offline", false, "do not read the hub")
	for _, k := range initKeys {
		flags[k.key] = f.String(k.flag, "", k.help)
	}
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

// currentValues returns what the file already says, as text, and whether it
// exists.
func currentValues(file string) (map[string]string, bool, error) {
	v, err := render.ReadValues(file)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("reading values %s: %w", file, err)
	}
	m := map[string]string{
		"topology": v.Topology, "name": v.Name, "namespace": v.Namespace, "baseDomain": v.BaseDomain,
		"machineNetwork": v.MachineNetwork, "imageSet": v.ImageSet, "release": v.Release, "version": v.Version,
		"serverType": v.ServerType, "bootInterface": v.BootInterface, "rootDisk": v.RootDisk,
		"ntpSources": strings.Join(v.NTPSources, ","), "extraIPs": strings.Join(v.ExtraIPs, ","),
		"pullSecretFile": v.PullSecretFile, "sshPublicKeyFile": v.SSHPublicKeyFile, "ocmVersion": v.OCMVersion,
	}
	if v.Workers != 0 {
		m["workers"] = strconv.Itoa(v.Workers)
	}
	return m, true, nil
}

// readHubFacts reads what it can; whatever fails is asked for instead.
func readHubFacts(cmd *cobra.Command, opts *options) hubFacts {
	note := func(err error) { _, _ = fmt.Fprintf(cmd.ErrOrStderr(), "note: not read from the hub: %v\n", err) }
	var facts hubFacts
	clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
	if err != nil {
		note(err)
		return facts
	}
	comp, _ := ocloud.DetectOCM(cmd.Context(), clients.Dyn)
	facts.ocmVersion = comp.Version
	if facts.imageSets, err = ocloud.ImageSets(cmd.Context(), clients, ocloud.ImageSetOptions{}); err != nil {
		note(err)
	}
	servers, err := ocloud.ListServers(cmd.Context(), clients.Dyn, "")
	if err != nil {
		note(err)
	}
	for _, s := range servers {
		if s.Type != "" && !slices.Contains(facts.serverTypes, s.Type) {
			facts.serverTypes = append(facts.serverTypes, s.Type)
		}
	}
	slices.Sort(facts.serverTypes)
	return facts
}

// wizard fills the keys from the flags, the file, the hub and, when in is
// set, the user.
type wizard struct {
	in      *bufio.Reader
	out     io.Writer
	current map[string]string
	given   map[string]string
	facts   hubFacts
	answers map[string]string
}

// implied is the value `template scaffold` assumes when the file is silent.
func (w *wizard) implied(key string) string {
	switch key {
	case "topology":
		return string(render.SNO)
	case "namespace":
		return w.answers["name"]
	case "sshPublicKeyFile":
		return homeRelative(render.DefaultSSHKey())
	}
	return ""
}

// suggest is the default for a key the file does not have.
func (w *wizard) suggest(key string) string {
	switch key {
	case "imageSet":
		if len(w.facts.imageSets) == 1 {
			return w.facts.imageSets[0].Name
		}
	case "release":
		for _, s := range w.facts.imageSets {
			// A two-part version does not say which release.
			if s.Name == w.answers["imageSet"] && strings.Count(s.Version, ".") == 2 {
				return s.Version
			}
		}
	case "version":
		if r := w.answers["release"]; r != "" {
			return "v" + strings.ReplaceAll(r, ".", "-")
		}
	case "serverType":
		if len(w.facts.serverTypes) == 1 {
			return w.facts.serverTypes[0]
		}
	case "ocmVersion":
		if p, ok := version.ProfileFor(w.facts.ocmVersion); ok && p.Release != version.Default {
			return p.Release
		}
	}
	return w.implied(key)
}

func (w *wizard) choices(key string) []string {
	var out []string
	switch key {
	case "imageSet":
		for _, s := range w.facts.imageSets {
			out = append(out, s.Name)
		}
	case "serverType":
		out = w.facts.serverTypes
	}
	return out
}

func (w *wizard) ask(k initKey, def string) (string, error) {
	if choices := w.choices(k.key); len(choices) > 0 {
		_, _ = fmt.Fprintf(w.out, "on the hub: %s\n", strings.Join(choices, ", "))
	}
	for {
		_, _ = fmt.Fprintf(w.out, "%s, %s [%s]: ", k.key, k.help, def)
		line, err := w.in.ReadString('\n')
		if answer := strings.TrimSpace(line); answer != "" {
			return answer, nil
		}
		if err != nil {
			return "", fmt.Errorf("reading %s: %w", k.key, err)
		}
		if def != "" || !k.required {
			return def, nil
		}
	}
}

// run returns the fields to write. For an existing file, a key it leaves out
// stays out when the value is the one assumed anyway.
func (w *wizard) run(exists bool) ([]render.Field, error) {
	var (
		fields  []render.Field
		missing []string
	)
	for _, k := range initKeys {
		if k.key == "workers" && w.answers["topology"] != string(render.Std) {
			if _, given := w.given[k.key]; given {
				return nil, fmt.Errorf("--workers is only for the std topology, not %s", w.answers["topology"])
			}
			continue
		}
		value, given := w.given[k.key]
		if !given {
			value = w.current[k.key]
			if value == "" {
				value = w.suggest(k.key)
			}
			// The O-Cloud Manager release is read from the hub, not asked.
			if w.in != nil && k.key != "ocmVersion" {
				var err error
				if value, err = w.ask(k, value); err != nil {
					return nil, err
				}
			}
		}
		w.answers[k.key] = value
		if value == "" {
			if k.required {
				missing = append(missing, "--"+k.flag)
			}
			continue
		}
		if exists && !given && w.current[k.key] == "" && value == w.implied(k.key) {
			continue
		}
		field := render.Field{Key: k.key, Value: value}
		switch {
		case k.list:
			var items []string
			for _, item := range strings.Split(value, ",") {
				if item = strings.TrimSpace(item); item != "" {
					items = append(items, item)
				}
			}
			field.Value = items
		case k.key == "workers":
			n, err := strconv.Atoi(value)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("workers %q is not a count", value)
			}
			field.Value = n
		case k.key == "topology":
			if _, err := render.ParseTopology(value); err != nil {
				return nil, err
			}
		}
		fields = append(fields, field)
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing values; pass %s", strings.Join(missing, ", "))
	}
	return fields, nil
}

// homeRelative writes a path under the home directory as ~/…, so the values
// file names no one's account.
func homeRelative(path string) string {
	home, err := os.UserHomeDir()
	if err != nil || path == "" {
		return path
	}
	if rest, ok := strings.CutPrefix(path, home+string(filepath.Separator)); ok {
		return "~/" + filepath.ToSlash(rest)
	}
	return path
}
