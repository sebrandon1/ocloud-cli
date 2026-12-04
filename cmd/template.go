package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
	"github.com/sebrandon1/ocloud-cli/internal/render"
)

func newTemplateCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "template",
		Short: "Scaffold and manage ClusterTemplates",
	}
	cmd.AddCommand(
		newTemplateScaffoldCommand(opts),
		newTemplateListCommand(opts),
		newTemplateGetCommand(opts, "show", "Print a ClusterTemplate"),
		newTemplateGetCommand(opts, "schema", "Print the templateParameterSchema a ProvisioningRequest must satisfy",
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
updates them on the hub.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			values, err := render.LoadValues(file)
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
				}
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

			if outDir != "" {
				if err := writeObjects(outDir, objs); err != nil {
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
	_ = cmd.MarkFlagRequired("file")
	return cmd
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

// writeObjects writes one file per object, numbered in apply order.
func writeObjects(dir string, objs []*unstructured.Unstructured) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating %s: %w", dir, err)
	}
	for i, o := range objs {
		b, err := yamlx.Marshal(o.Object)
		if err != nil {
			return err
		}
		name := fmt.Sprintf("%02d-%s-%s.yaml", i, strings.ToLower(o.GetKind()), o.GetName())
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			return fmt.Errorf("writing %s: %w", name, err)
		}
	}
	return nil
}
