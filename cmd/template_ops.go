package cmd

import (
	"context"
	"fmt"
	"time"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

// imageChecker is swapped in tests so they never reach a real registry.
var imageChecker ocloud.ImageChecker = ocloud.RegistryImageChecker

// hubProfile selects the profile for the hub's O-Cloud Manager, falling back
// to the default with a note when the version is unknown.
func hubProfile(ctx context.Context, cmd *cobra.Command, dyn dynamic.Interface) version.Profile {
	comp, _ := ocloud.DetectOCM(ctx, dyn)
	if p, ok := version.ProfileFor(comp.Version); ok {
		return p
	}
	_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "note: O-Cloud Manager version unknown; using the %s profile\n", version.Default)
	return version.Profiles[version.Default]
}

func newTemplateListCommand(opts *options) *cobra.Command {
	var namespace string
	cmd := &cobra.Command{
		Use:     "list",
		Short:   "List ClusterTemplates and whether they are validated",
		Example: `  ocloud template list`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			infos, err := ocloud.ListTemplates(cmd.Context(), clients.Dyn, namespace)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			switch outputFormat(cmd) {
			case cliout.FormatJSON:
				return cliout.PrintJSON(out, infos)
			case cliout.FormatYAML:
				return yamlx.Print(out, infos)
			}
			rows := make([][]string, 0, len(infos))
			for _, i := range infos {
				rows = append(rows, []string{i.Namespace, i.Name, i.Release, i.Validated, dash(i.Reason)})
			}
			if len(rows) == 0 {
				rows = append(rows, []string{"(none)", "-", "-", "-", "-"})
			}
			return cliout.PrintTable(out, []string{"NAMESPACE", "NAME", "RELEASE", "VALIDATED", "REASON"}, rows)
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "only this namespace (default: all)")
	return cmd
}

// newTemplateGetCommand builds `show` and `schema`, which differ only in
// which part of the ClusterTemplate they print.
func newTemplateGetCommand(opts *options, use, short, example string, path ...string) *cobra.Command {
	return &cobra.Command{
		Use:     use + " [NAMESPACE/]NAME",
		Short:   short,
		Example: example,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ns, name, err := templateRef(cmd.Context(), clients, args[0])
			if err != nil {
				return err
			}
			ct, err := ocloud.GetTemplate(cmd.Context(), clients.Dyn, ns, name)
			if err != nil {
				return err
			}
			var v any = ct.Object
			for _, key := range path {
				m, _ := v.(map[string]any)
				v = m[key]
			}
			if outputFormat(cmd) == cliout.FormatJSON {
				return cliout.PrintJSON(cmd.OutOrStdout(), v)
			}
			return yamlx.Print(cmd.OutOrStdout(), v)
		},
	}
}

func newTemplateValidateCommand(opts *options) *cobra.Command {
	var (
		skipImage bool
		wait      bool
		timeout   time.Duration
	)
	cmd := &cobra.Command{
		Use:   "validate [NAMESPACE/]NAME",
		Short: "Check a ClusterTemplate before provisioning and wait for O-Cloud Manager to validate it",
		Long: `Run the checks that O-Cloud Manager validation and provisioning depend on:
the defaults ConfigMaps exist, the ManagedCluster cluster-version label is set,
the ClusterImageSet version equals spec.release, the release image can still
be pulled with the template's pull secret, and the ztp-<namespace> policy
namespace exists.

With --wait it then waits for the ClusterTemplateValidated condition.`,
		Example: `  ocloud template validate example-sno-v4-22/example-sno.v4-22-1
  ocloud template validate example-sno-v4-22/example-sno.v4-22-1 --wait`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ns, name, err := templateRef(cmd.Context(), clients, args[0])
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			ct, err := ocloud.GetTemplate(ctx, clients.Dyn, ns, name)
			if err != nil {
				return err
			}
			images := imageChecker
			if skipImage {
				images = nil
			}
			checks := ocloud.PrecheckTemplate(ctx, clients, ct, hubProfile(ctx, cmd, clients.Dyn), images)
			if wait && !ocloud.AnyFailed(checks) {
				info, err := ocloud.WaitValidated(ctx, clients.Dyn, ns, name, timeout)
				if err != nil {
					checks = append(checks, ocloud.Check{Name: "operator validation", Status: ocloud.CheckFail, Detail: err.Error()})
				} else {
					checks = append(checks, ocloud.Check{Name: "operator validation", Status: ocloud.CheckOK, Detail: info.Message})
				}
			}
			return printChecks(cmd, checks)
		},
	}
	cmd.Flags().BoolVar(&skipImage, "skip-image-check", false, "do not contact the registry for the release image")
	cmd.Flags().BoolVar(&wait, "wait", false, "wait for O-Cloud Manager to validate the template")
	cmd.Flags().DurationVar(&timeout, "timeout", 10*time.Minute, "how long --wait waits")
	return cmd
}

func newTemplateBumpCommand(opts *options) *cobra.Command {
	var bump ocloud.BumpOptions
	cmd := &cobra.Command{
		Use:   "bump [NAMESPACE/]NAME",
		Short: "Copy a ClusterTemplate and its defaults to a new version",
		Long: `O-Cloud Manager makes the defaults ConfigMaps of a validated ClusterTemplate
immutable. To change them, or to move to a new OpenShift release, copy the
template to a new version. The ConfigMaps are copied under names with the new
version; --image-set and --cluster-version edit the copied defaults.`,
		Example: `  ocloud template bump example-sno-v4-22/example-sno.v4-22-1 --to-version v4-22-2
  ocloud template bump example-sno-v4-22/example-sno.v4-22-1 --to-version v4-22-2 --dry-run`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			ns, name, err := templateRef(cmd.Context(), clients, args[0])
			if err != nil {
				return err
			}
			p := hubProfile(cmd.Context(), cmd, clients.Dyn)
			results, err := ocloud.BumpTemplate(cmd.Context(), clients, ns, name, bump, p)
			if perr := printInfraResults(cmd, results); perr != nil && err == nil {
				err = perr
			}
			return err
		},
	}
	f := cmd.Flags()
	f.StringVar(&bump.Version, "to-version", "", "new template version (required)")
	f.StringVar(&bump.Release, "release", "", "new spec.release (OpenShift version)")
	f.StringVar(&bump.ImageSet, "image-set", "", "new clusterImageSetNameRef in the defaults")
	f.StringVar(&bump.ClusterVersion, "cluster-version", "", "new cluster-version ManagedCluster label")
	f.BoolVar(&bump.DryRun, "dry-run", false, "report what would be created without changing the hub")
	_ = cmd.MarkFlagRequired("to-version")
	return cmd
}

// templateRef resolves a ClusterTemplate given as NAMESPACE/NAME or NAME.
func templateRef(ctx context.Context, clients *kube.Clients, ref string) (string, string, error) {
	ct, err := ocloud.FindByRef(ctx, clients.Dyn, kube.GVRClusterTemplate, "ClusterTemplate", ref)
	if err != nil {
		return "", "", err
	}
	return ct.GetNamespace(), ct.GetName(), nil
}
