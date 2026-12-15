package cmd

import (
	"fmt"
	"sort"
	"strings"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newHardwareProfileCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "hwprofile",
		Aliases: []string{"hardwareprofile"},
		Short:   "Manage HardwareProfiles (BIOS settings and firmware)",
		Example: `  ocloud hwprofile list`,
	}
	cmd.AddCommand(newHardwareProfileListCommand(opts), newHardwareProfileShowCommand(opts),
		newHardwareProfileApplyCommand(opts), newHardwareProfileDeleteCommand(opts))
	return cmd
}

func newHardwareProfileListCommand(opts *options) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:     "list",
		Short:   "List HardwareProfiles",
		Example: `  ocloud hwprofile list`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			profiles, err := ocloud.ListHardwareProfiles(cmd.Context(), clients.Dyn, namespace)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			switch outputFormat(cmd) {
			case cliout.FormatJSON:
				return cliout.PrintJSON(out, profiles)
			case cliout.FormatYAML:
				return yamlx.Print(out, profiles)
			}
			rows := make([][]string, 0, len(profiles))
			for _, p := range profiles {
				rows = append(rows, []string{p.Name, dash(p.Namespace), fmt.Sprint(len(p.BIOSAttributes)),
					dash(p.BIOSFirmware), dash(p.BMCFirmware), fmt.Sprint(len(p.NICFirmware)), fmt.Sprint(len(p.FirmwareImages))})
			}
			if len(rows) == 0 {
				rows = append(rows, []string{"(none)", "-", "-", "-", "-", "-", "-"})
			}
			return cliout.PrintTable(out, []string{"NAME", "NAMESPACE", "BIOS ATTRS", "BIOS FW", "BMC FW", "NIC FW", "FW IMAGES"}, rows)
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "only this namespace (default: all)")
	return cmd
}

func newHardwareProfileShowCommand(opts *options) *cobra.Command {
	var export bool
	cmd := &cobra.Command{
		Use:   "show [NAMESPACE/]NAME [--export]",
		Short: "Show a HardwareProfile and what uses it",
		Example: `  ocloud hwprofile show example-sno
  ocloud hwprofile show example-sno --export`,
		Long: `Show a HardwareProfile and what uses it. --export prints the profile as a
manifest ` + "`hwprofile apply -f`" + ` reads instead; applying it unchanged reports
unchanged.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			profile, err := ocloud.GetHardwareProfile(ctx, clients.Dyn, args[0])
			if err != nil {
				return err
			}
			if export {
				manifest := ocloud.ExportHardwareProfile(profile)
				if outputFormat(cmd) == cliout.FormatJSON {
					return cliout.PrintJSON(cmd.OutOrStdout(), manifest.Object)
				}
				return yamlx.Print(cmd.OutOrStdout(), manifest.Object)
			}
			info := ocloud.ReportHardwareProfile(profile)
			users, err := ocloud.HardwareProfileUsage(ctx, clients, profile.GetName())
			if err != nil {
				return err
			}
			info.UsedBy = users
			out := cmd.OutOrStdout()
			switch outputFormat(cmd) {
			case cliout.FormatJSON:
				return cliout.PrintJSON(out, info)
			case cliout.FormatYAML:
				return yamlx.Print(out, info)
			}
			w := &errWriter{w: out}
			w.printf("HardwareProfile %s (%s)\n", info.Name, dash(info.Namespace))
			w.printf("  bios firmware: %s\n  bmc firmware:  %s\n", dash(info.BIOSFirmware), dash(info.BMCFirmware))
			if len(info.NICFirmware) > 0 {
				w.printf("  nic firmware:  %s\n", joinOrDash(info.NICFirmware))
			}
			if len(info.FirmwareImages) > 0 {
				w.printf("  firmware images: %s\n", joinOrDash(info.FirmwareImages))
			}
			w.printf("  used by:       %s\n", dash(joinOrDash(info.UsedBy)))
			if len(info.BIOSAttributes) > 0 {
				keys := make([]string, 0, len(info.BIOSAttributes))
				for k := range info.BIOSAttributes {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				w.printf("\nBIOS attributes:\n")
				for _, k := range keys {
					w.printf("  %s = %s\n", k, info.BIOSAttributes[k])
				}
			}
			return w.err
		},
	}
	cmd.Flags().BoolVar(&export, "export", false, "print the profile as a manifest for hwprofile apply -f")
	return cmd
}

func newHardwareProfileApplyCommand(opts *options) *cobra.Command {
	var (
		file   string
		dryRun bool
	)
	cmd := &cobra.Command{
		Use:   "apply -f FILE",
		Short: "Validate and create or update a HardwareProfile",
		Long: `Validate a HardwareProfile (spec.bios present, firmware URLs absolute, no
duplicate firmware components), then create or update it.

Changing the profile of a running cluster is a day-2 operation: apply only
changes the CR; the ProvisioningRequest's hardware profile change is a
separate command.`,
		Example: `  ocloud hwprofile apply -f examples/hardwareprofile-4.22.yaml --dry-run
  ocloud hwprofile apply -f examples/hardwareprofile-4.22.yaml`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			profile, err := ocloud.LoadHardwareProfile(file)
			if err != nil {
				return err
			}
			if err := printChecks(cmd, ocloud.ValidateHardwareProfile(profile)); err != nil {
				return err
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			res, err := ocloud.ApplyHardwareProfile(cmd.Context(), clients.Dyn, profile, dryRun)
			if err != nil {
				return err
			}
			return printInfraResults(cmd, []ocloud.Result{res})
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "path to the HardwareProfile YAML")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "validate and report what would change")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

func newHardwareProfileDeleteCommand(opts *options) *cobra.Command {
	var (
		confirm bool
		dryRun  bool
	)
	cmd := &cobra.Command{
		Use:   "delete [NAMESPACE/]NAME",
		Short: "Delete a HardwareProfile that nothing uses",
		Long: `Delete a HardwareProfile. It refuses while any ClusterTemplate's cluster
instance defaults or any AllocatedNode still references it.`,
		Example: `  ocloud hwprofile delete example-sno --dry-run
  ocloud hwprofile delete example-sno --confirm`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !dryRun && !confirm {
				return fmt.Errorf("refusing to delete HardwareProfile %s without --confirm", args[0])
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			results, err := ocloud.DeleteHardwareProfile(cmd.Context(), clients, args[0], dryRun)
			if perr := printInfraResults(cmd, results); perr != nil && err == nil {
				err = perr
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&confirm, "confirm", false, "confirm the deletion")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report what would be deleted")
	return cmd
}

func newFirmwareCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "firmware",
		Short:   "Inspect FirmwareCatalogs (O-Cloud Manager 5.x only)",
		Example: `  ocloud firmware catalog list`,
	}
	catalog := &cobra.Command{
		Use:     "catalog",
		Short:   "Inspect FirmwareCatalogs",
		Example: `  ocloud firmware catalog list`,
	}
	catalog.AddCommand(newFirmwareCatalogListCommand(opts), newFirmwareCatalogShowCommand(opts))
	cmd.AddCommand(catalog)
	return cmd
}

// requireFirmwareCatalog fails on a release without the FirmwareCatalog CRD.
func requireFirmwareCatalog(profileRelease string, has bool) error {
	if has {
		return nil
	}
	return fmt.Errorf("FirmwareCatalog is not available on O-Cloud Manager %s; it exists only on 5.x", profileRelease)
}

func newFirmwareCatalogListCommand(opts *options) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List FirmwareCatalogs in every namespace",
		Example: `  ocloud firmware catalog list`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			p := hubProfile(ctx, cmd, clients.Dyn)
			if err := requireFirmwareCatalog(p.Release, p.FirmwareCatalog); err != nil {
				return err
			}
			catalogs, err := ocloud.ListFirmwareCatalogs(ctx, clients.Dyn)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			switch outputFormat(cmd) {
			case cliout.FormatJSON:
				return cliout.PrintJSON(out, catalogs)
			case cliout.FormatYAML:
				return yamlx.Print(out, catalogs)
			}
			rows := make([][]string, 0, len(catalogs))
			for _, c := range catalogs {
				rows = append(rows, []string{c.Name, dash(c.Namespace), fmt.Sprint(len(c.Images)), fmt.Sprint(len(c.Status))})
			}
			if len(rows) == 0 {
				rows = append(rows, []string{"(none)", "-", "-", "-"})
			}
			return cliout.PrintTable(out, []string{"NAME", "NAMESPACE", "IMAGES", "STATUSES"}, rows)
		},
	}
}

func newFirmwareCatalogShowCommand(opts *options) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:     "show [NAMESPACE/]NAME",
		Short:   "Show a FirmwareCatalog and its image validation",
		Example: `  ocloud firmware catalog show dell-xr8620t`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			p := hubProfile(ctx, cmd, clients.Dyn)
			if err := requireFirmwareCatalog(p.Release, p.FirmwareCatalog); err != nil {
				return err
			}
			ns, name := namespace, args[0]
			if strings.Contains(name, "/") {
				refNS, refName, err := ocloud.ParseRef(name)
				if err != nil {
					return err
				}
				if ns != "" && ns != refNS {
					return fmt.Errorf("%s names namespace %s, but --namespace is %s", name, refNS, ns)
				}
				ns, name = refNS, refName
			}
			if ns == "" {
				ns = ocloud.OCMNamespace(ctx, clients.Dyn)
			}
			catalog, err := ocloud.GetFirmwareCatalog(ctx, clients.Dyn, ns, name)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			switch outputFormat(cmd) {
			case cliout.FormatJSON:
				return cliout.PrintJSON(out, catalog)
			case cliout.FormatYAML:
				return yamlx.Print(out, catalog)
			}
			rows := make([][]string, 0, len(catalog.Images))
			for _, img := range catalog.Images {
				rows = append(rows, []string{img.Name, dash(img.Component), dash(img.Version), dash(catalog.Status[img.Name])})
			}
			return cliout.PrintTable(out, []string{"IMAGE", "COMPONENT", "VERSION", "STATUS"}, rows)
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "",
		"namespace holding the catalog (default: the O-Cloud Manager namespace)")
	return cmd
}
