package cmd

import (
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/fileutil"
	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
	"github.com/sebrandon1/ocloud-cli/internal/render"
)

func newTemplateCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "template",
		Short:   "Scaffold and manage ClusterTemplates",
		Example: `  ocloud template init -f values.yaml`,
	}
	cmd.AddCommand(
		newTemplateScaffoldCommand(opts),
		newTemplateCheckCommand(opts),
		newTemplateInitCommand(opts),
		newTemplateListCommand(opts),
		newTemplateGetCommand(opts, "show", "Print a ClusterTemplate",
			"  ocloud template show example-sno-v4-22/example-sno.v4-22-1"),
		newTemplateGetCommand(opts, "schema", "Print the templateParameterSchema a ProvisioningRequest must satisfy",
			"  ocloud template schema example-sno-v4-22/example-sno.v4-22-1",
			"spec", "templateParameterSchema"),
		newTemplateValidateCommand(opts),
		newTemplateBumpCommand(opts),
	)
	return cmd
}

func newTemplateScaffoldCommand(opts *options) *cobra.Command {
	var (
		file       string
		ocmVersion string
		outDir     string
		apply      bool
		dryRun     bool
		extraIPs   string
		fromDNS    bool
		nodeIP     string
		cluster    string
	)
	cmd := &cobra.Command{
		Use:   "scaffold",
		Short: "Render a ClusterTemplate and its supporting objects from a values file",
		Long: `Render the namespaces, pull secret, defaults ConfigMaps and ClusterTemplate
for an SNO, compact or standard cluster.

The node layout follows the O-Cloud Manager release: --ocm-version selects it
offline; with --apply or --dry-run it is read from the hub. Without either,
the 4.22 layout is used.

By default the objects are printed with Secret data redacted. --out writes
them to files (mode 600, including the pull secret) and --apply creates or
updates them on the hub.

--from-dns and --extra-ips render the addresses an SNO must keep answering on,
as an extra-manifests ConfigMap the template references. The operator copies
it into the cluster before install, so lab DNS written for a multi-node
install works from the first boot instead of being repaired afterwards.
--from-dns resolves the --cluster name (the values name by default), which is
the name in the DNS records, not necessarily the template's.

The values file is the record of the render. Addresses from those flags are
saved in it as extraIPs, and an O-Cloud Manager layout other than the default
as ocmVersion, so scaffold can be re-run from the file alone. Flags that
disagree with the file's extraIPs are an error. --dry-run saves nothing.`,
		Example: `  ocloud template scaffold -f values.yaml --dry-run
  ocloud template scaffold -f values.yaml --apply`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			values, err := render.LoadValues(file)
			if err != nil {
				return err
			}
			declaresIPs, err := render.Declares(file, "extraIPs")
			if err != nil {
				return err
			}
			saveIPs, err := (extraIPsFlags{extraIPs: extraIPs, fromDNS: fromDNS, nodeIP: nodeIP, cluster: cluster}).
				apply(values, declaresIPs, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			hub := apply || dryRun
			var clients *kube.Clients
			if hub {
				if clients, err = newClients(opts.kubeconfig, opts.kubeContext, opts.caFile); err != nil {
					return err
				}
				if ocmVersion == "" {
					comp, _ := ocloud.DetectOCM(cmd.Context(), clients.Dyn)
					ocmVersion = comp.Version
					warnLayout(cmd.ErrOrStderr(), values.OCMVersion, comp.Version)
				}
			}
			if ocmVersion == "" {
				ocmVersion = values.OCMVersion
			}
			if ocmVersion == "" {
				ocmVersion = version.Default
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "note: no --ocm-version given; using the %s layout\n", ocmVersion)
			}
			profile, err := version.RequireProfile(ocmVersion)
			if err != nil {
				return err
			}
			objs, err := render.Render(values, profile)
			if err != nil {
				return err
			}
			if len(values.ExtraIPs) > 0 {
				cm, err := ocloud.ExtraIPsConfigMap(render.ExtraIPsConfigMapName(values.Name), values.Namespace, values.ExtraIPs)
				if err != nil {
					return err
				}
				objs = append(objs, cm)
			}
			if !dryRun {
				saveRender(cmd.ErrOrStderr(), file, values, profile, saveIPs)
			}

			if outDir != "" {
				if err := writeObjects(outDir, objs, false); err != nil {
					return err
				}
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "wrote %d objects to %s\n", len(objs), outDir)
			}
			if hub {
				results, err := ocloud.ApplyTemplateObjects(cmd.Context(), clients, objs, dryRun)
				if perr := printInfraResults(cmd, results); perr != nil && err == nil {
					err = perr
				}
				return err
			}
			if outDir == "" {
				return printObjects(cmd, render.Redacted(objs))
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "path to the values file")
	cmd.Flags().StringVar(&ocmVersion, "ocm-version", "", "O-Cloud Manager release whose layout to render (e.g. 4.22, 5.1)")
	cmd.Flags().StringVar(&outDir, "out", "", "write the objects to this directory (mode 700, files 600)")
	cmd.Flags().BoolVar(&apply, "apply", false, "create or update the objects on the hub")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report what --apply would change without changing the hub")
	cmd.Flags().StringVar(&extraIPs, "extra-ips", "", "addresses to re-add on the node at day 0, comma-separated")
	cmd.Flags().BoolVar(&fromDNS, "from-dns", false, "resolve the cluster's names and render the addresses that are not the node's")
	cmd.Flags().StringVar(&nodeIP, "node-ip", "", "with --from-dns, the node's own address, which is not rendered")
	cmd.Flags().StringVar(&cluster, "cluster", "", "with --from-dns, the cluster whose names to resolve (default: the values name)")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

// extraIPsFlags are the scaffold flags that add addresses at day 0.
type extraIPsFlags struct {
	extraIPs string
	fromDNS  bool
	nodeIP   string
	cluster  string
}

// apply sets values.ExtraIPs from the flags. --from-dns resolves the cluster's
// names; a failed lookup is a warning, so a render still works offline. When
// the file declares extraIPs the flags must agree with it. It reports whether
// the addresses should be saved to the file.
func (f extraIPsFlags) apply(values *render.Values, declared bool, warn io.Writer) (bool, error) {
	var ips []string
	if f.extraIPs != "" {
		ips = strings.Split(f.extraIPs, ",")
	}
	// complete is false when some name did not resolve, so ips may lack some.
	complete := true
	switch {
	case !f.fromDNS:
		if f.extraIPs == "" {
			return false, nil
		}
	case values.Topology != string(render.SNO):
		_, _ = fmt.Fprintf(warn, "note: --from-dns is for single-node installs; %s has VIPs, so nothing is detected\n", values.Topology)
		if f.extraIPs == "" {
			return false, nil
		}
	case f.nodeIP == "":
		return false, fmt.Errorf("--from-dns needs --node-ip: every address the names resolve to except the node's is added")
	default:
		// The DNS records name the cluster, which is not always the template.
		cluster := f.cluster
		if cluster == "" {
			cluster = values.Name
		}
		found, warnings := ocloud.ExtraIPsFromDNS(cluster, values.BaseDomain, f.nodeIP)
		for _, w := range warnings {
			_, _ = fmt.Fprintf(warn, "warning: %s\n", w)
		}
		if len(found) == 0 && len(warnings) == 0 {
			_, _ = fmt.Fprintf(warn, "note: %s already resolves to the node; no extra addresses rendered\n", cluster)
		}
		complete = len(warnings) == 0
		ips = append(ips, found...)
	}

	given := canonicalIPs(ips)
	if declared {
		have := canonicalIPs(values.ExtraIPs)
		unknown := slices.ContainsFunc(given, func(ip string) bool { return !slices.Contains(have, ip) })
		if unknown || (complete && len(given) != len(have)) {
			return false, fmt.Errorf("the values file has extraIPs %v but the flags give %v; edit the file or drop the flags", have, given)
		}
		return false, nil
	}
	values.ExtraIPs = given
	if !complete && len(given) > 0 {
		_, _ = fmt.Fprintln(warn, "warning: extraIPs not saved to the values file: not every name resolved")
	}
	return complete && len(given) > 0, nil
}

// canonicalIPs sorts and de-duplicates addresses. Text that is not an address
// is kept, for the render to reject by name.
func canonicalIPs(ips []string) []string {
	var out []string
	for _, raw := range ips {
		ip := strings.TrimSpace(raw)
		if ip == "" {
			continue
		}
		if parsed := net.ParseIP(ip); parsed != nil {
			ip = parsed.String()
		}
		out = append(out, ip)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// warnLayout says so when the hub's release renders differently from the one
// the values file records.
func warnLayout(w io.Writer, recorded, hub string) {
	want, ok := version.ProfileFor(recorded)
	got, found := version.ProfileFor(hub)
	if ok && found && want.Release != got.Release {
		_, _ = fmt.Fprintf(w, "warning: the values file says ocmVersion %s but the hub runs %s; rendering for the hub\n", recorded, got.Release)
	}
}

// saveRender records in the values file what a later scaffold without flags
// or a hub needs to render the same objects. A file that cannot be written is
// a warning: the render itself is still right.
func saveRender(w io.Writer, file string, values *render.Values, profile version.Profile, saveIPs bool) {
	var fields []render.Field
	if saveIPs {
		fields = append(fields, render.Field{Key: "extraIPs", Value: values.ExtraIPs})
	}
	if values.OCMVersion == "" && profile.Release != version.Default {
		fields = append(fields, render.Field{Key: "ocmVersion", Value: profile.Release})
	}
	if len(fields) == 0 {
		return
	}
	if _, err := render.SetValues(file, fields); err != nil {
		_, _ = fmt.Fprintf(w, "warning: not saved to the values file: %v\n", err)
		return
	}
	for _, f := range fields {
		_, _ = fmt.Fprintf(w, "note: saved %s to %s\n", f.Key, file)
	}
}

// printObjects writes objects as a YAML stream, or a JSON/YAML list.
func printObjects(cmd *cobra.Command, objs []*unstructured.Unstructured) error {
	out := cmd.OutOrStdout()
	items := make([]map[string]any, len(objs))
	for i, o := range objs {
		items[i] = o.Object
	}
	if outputFormat(cmd) == cliout.FormatJSON {
		return cliout.PrintJSON(out, items)
	}
	return writeYAMLStream(out, items)
}

func writeYAMLStream(w io.Writer, items []map[string]any) error {
	for i, item := range items {
		if i > 0 {
			if _, err := io.WriteString(w, "---\n"); err != nil {
				return err
			}
		}
		if err := yamlx.Print(w, item); err != nil {
			return err
		}
	}
	return nil
}

// writeObjects writes one mode 600 file per object. private says dir holds
// credentials, so an existing one is closed to others too; a template output
// directory is the user's own and keeps its mode.
func writeObjects(dir string, objs []*unstructured.Unstructured, private bool) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", dir, err)
	}
	if private {
		if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // a directory needs its execute bit
			return fmt.Errorf("closing %s to others: %w", dir, err)
		}
	}
	for i, o := range objs {
		b, err := yamlx.Marshal(o.Object)
		if err != nil {
			return err
		}
		name := fmt.Sprintf("%02d-%s-%s.yaml", i, strings.ToLower(o.GetKind()), o.GetName())
		if err := fileutil.WritePrivate(filepath.Join(dir, name), b); err != nil {
			return fmt.Errorf("writing %s: %w", name, err)
		}
	}
	return nil
}
