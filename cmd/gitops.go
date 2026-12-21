package cmd

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newGitOpsCommand(opts *options, cliVersion string) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "gitops",
		Short: "Render GitOps packages and move portable site bundles between hubs",
		Example: `  ocloud gitops render -f values.yaml --out ./apps/cluster-a --policy-version main --argocd
  ocloud gitops export --bundle site-a.tar.gz --include infra,templates,hwprofiles,values --redact
  ocloud gitops import site-a.tar.gz --pool pool-b --dry-run`,
	}
	cmd.AddCommand(
		newGitOpsRenderCommand(),
		newBundleExportCommand(opts, cliVersion, true),
		newBundleImportCommand(opts, true),
	)
	return cmd
}

func newGitOpsRenderCommand() *cobra.Command {
	var (
		file           string
		outDir         string
		ocmVersion     string
		name           string
		namespace      string
		clusterName    string
		site           string
		id             string
		prValues       string
		policyVersion  string
		policyRepo     string
		policyRevision string
		argoCD         bool
		argoRepo       string
		argoRevision   string
		argoPath       string
		force          bool
	)
	cmd := &cobra.Command{
		Use:   "render",
		Short: "Render a kustomize-ready ClusterTemplate, policies and ProvisioningRequest",
		Long: `Render a GitOps package from the same values file as template scaffold.
The package contains a kustomization, the ClusterTemplate and its supporting
objects, ACM policies and a ProvisioningRequest. The release profile decides
the node layout and upgrade shape; an unknown release is an error.

Secret payloads are never written. The pull Secret is emitted with empty data
and marked redacted; supply the real Secret with SealedSecrets, External
Secrets, or a kustomize secretGenerator outside this package.

The ProvisioningRequest name is a deterministic UUID, so repeated renders are
identical. Pass --uuid or --pr-values to control it, and --site to set the
O-Cloud site the request targets. --policy-version is recorded on the policy;
with --policy-repo it is resolved to an immutable commit when git can reach
the repository.`,
		Example: `  ocloud gitops render -f values.yaml --out ./apps/cluster-a --policy-version main --argocd
  ocloud gitops render -f values.yaml --out ./apps/cluster-a --ocm-version 5.1 --force
  ocloud gitops render -f values.yaml --out ./apps/cluster-a --pr-values pr-values.yaml --site example-site`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			pkg, err := ocloud.RenderGitOps(ocloud.GitOpsOptions{
				ValuesFile:       file,
				OCMVersion:       ocmVersion,
				Name:             name,
				Namespace:        namespace,
				ClusterName:      clusterName,
				Site:             site,
				UUID:             id,
				ProvisionValues:  prValues,
				PolicyVersion:    policyVersion,
				PolicyRepository: policyRepo,
				PolicyRevision:   policyRevision,
				ArgoCD:           argoCD,
				ArgoRepoURL:      argoRepo,
				ArgoRevision:     argoRevision,
				ArgoPath:         argoPath,
			})
			if err != nil {
				return err
			}
			if err := ocloud.WriteGitOps(outDir, pkg, force); err != nil {
				return err
			}
			if done, err := printStructured(cmd, pkg.Manifest); done {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "wrote %d files to %s (O-Cloud Manager %s)\n",
				len(pkg.Files), outDir, pkg.Manifest.Release)
			return err
		},
	}
	cmd.Flags().StringVarP(&file, "file", "f", "", "values file, as for template scaffold")
	cmd.Flags().StringVar(&outDir, "out", "", "directory for the kustomize package")
	cmd.Flags().StringVar(&ocmVersion, "ocm-version", "", "O-Cloud Manager release (4.22, 5.0, 5.1; default: the values file, then 4.22)")
	cmd.Flags().StringVar(&name, "name", "", "override the template name")
	cmd.Flags().StringVar(&namespace, "namespace", "", "override the template namespace")
	cmd.Flags().StringVar(&clusterName, "cluster-name", "", "cluster name for the ProvisioningRequest (default: the values name)")
	cmd.Flags().StringVar(&site, "site", "", "oCloudSiteId for the ProvisioningRequest")
	cmd.Flags().StringVar(&id, "uuid", "", "ProvisioningRequest name (default: a deterministic UUID)")
	cmd.Flags().StringVar(&prValues, "pr-values", "", "pr-values.yaml for the ProvisioningRequest")
	cmd.Flags().StringVar(&policyVersion, "policy-version", "main", "policy source version recorded on the policies")
	cmd.Flags().StringVar(&policyRepo, "policy-repo", "", "git repository used to resolve --policy-version to a commit")
	cmd.Flags().StringVar(&policyRevision, "policy-revision", "", "immutable policy source revision, instead of resolving one")
	cmd.Flags().BoolVar(&argoCD, "argocd", false, "also write an Argo CD Application")
	cmd.Flags().StringVar(&argoRepo, "argocd-repo", "https://example.com/ocloud-gitops.git", "git repository the Argo CD Application follows")
	cmd.Flags().StringVar(&argoRevision, "argocd-revision", "HEAD", "git revision the Argo CD Application follows")
	cmd.Flags().StringVar(&argoPath, "argocd-path", ".", "path of the kustomization in the Argo CD repository")
	cmd.Flags().BoolVar(&force, "force", false, "write into a non-empty output directory")
	_ = cmd.MarkFlagRequired("file")
	_ = cmd.MarkFlagRequired("out")
	return cmd
}

func newBundleExportCommand(opts *options, cliVersion string, gitops bool) *cobra.Command {
	var (
		bundlePath     string
		include        string
		namespace      string
		pool           string
		redact         bool
		valuesFiles    []string
		ocmVersion     string
		policyVersion  string
		policyRepo     string
		policyRevision string
	)
	example := `  ocloud export --bundle site-a.tar.gz --include infra,templates,hwprofiles,values --redact
  ocloud export --bundle site-a.tar.gz --include infra,templates --pool example-pool`
	if gitops {
		example = `  ocloud gitops export --bundle site-a.tar.gz --include infra,templates,hwprofiles,values --redact
  ocloud gitops export --bundle site-a.tar.gz --include infra,templates --pool example-pool`
	}
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Export a redacted site bundle for promotion to another hub",
		Long: `Export infrastructure, ClusterTemplates and their ConfigMaps,
hardware/firmware profiles and values files into a versioned tar.gz. The
manifest records the source release, policy revision and a SHA-256 for every
file. Secret payloads, kubeconfigs and hub URLs are never included; BMC
passwords stay on the hub and values files are redacted by default.

The bundle can be imported with ` + "`ocloud import`" + ` or applied from a GitOps
repository after supplying the secrets it references.`,
		Example: example,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			sections := splitCSV(include)
			var clients *kube.Clients
			if needsHub(sections) {
				c, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
				if err != nil {
					return err
				}
				clients = c
			}
			bundle, err := ocloud.ExportBundle(cmd.Context(), clients, ocloud.BundleOptions{
				Namespace:        namespace,
				Pool:             pool,
				Include:          sections,
				Redact:           redact,
				ValuesFiles:      valuesFiles,
				OCMVersion:       ocmVersion,
				CLIVersion:       cliVersion,
				PolicyVersion:    policyVersion,
				PolicyRepository: policyRepo,
				PolicyRevision:   policyRevision,
			})
			if err != nil {
				return err
			}
			if err := ocloud.WriteBundle(bundlePath, bundle); err != nil {
				return err
			}
			if done, err := printStructured(cmd, bundle.Manifest); done {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "wrote %s (%d files, O-Cloud Manager %s)\n",
				bundlePath, len(bundle.Files)+1, bundle.Manifest.Release)
			return err
		},
	}
	cmd.Flags().StringVar(&bundlePath, "bundle", "", "path of the tar.gz bundle to write")
	cmd.Flags().StringVar(&include, "include", "infra,templates,hwprofiles,values", "sections to include: infra, templates, hwprofiles, values")
	cmd.Flags().StringVar(&namespace, "namespace", ocloud.DefaultOCMNamespace, "namespace of the infrastructure and templates")
	cmd.Flags().StringVar(&pool, "pool", "", "ResourcePool to export (default: the only pool in the namespace)")
	cmd.Flags().BoolVar(&redact, "redact", true, "redact values files and credentials embedded in BMC addresses")
	cmd.Flags().StringArrayVar(&valuesFiles, "values", nil, "values file to include (repeatable)")
	cmd.Flags().StringVar(&ocmVersion, "ocm-version", "", "source O-Cloud Manager release (4.22, 5.0, 5.1; default: 4.22)")
	cmd.Flags().StringVar(&policyVersion, "policy-version", "main", "policy source version recorded in the manifest")
	cmd.Flags().StringVar(&policyRepo, "policy-repo", "", "git repository used to resolve --policy-version")
	cmd.Flags().StringVar(&policyRevision, "policy-revision", "", "immutable policy source revision")
	_ = cmd.MarkFlagRequired("bundle")
	return cmd
}

func newBundleImportCommand(opts *options, gitops bool) *cobra.Command {
	var (
		namespace     string
		pool          string
		name          string
		dryRun        bool
		confirm       bool
		credentials   string
		targetRelease string
	)
	example := `  ocloud import site-a.tar.gz --pool pool-b --dry-run
  ocloud import site-a.tar.gz --namespace example-ns --pool pool-b --name site-b --confirm
  ocloud import site-a.tar.gz --pool pool-b --credentials-dir ./bmc --confirm`
	if gitops {
		example = `  ocloud gitops import site-a.tar.gz --pool pool-b --dry-run
  ocloud gitops import site-a.tar.gz --namespace example-ns --pool pool-b --name site-b --confirm
  ocloud gitops import site-a.tar.gz --pool pool-b --credentials-dir ./bmc --confirm`
	}
	cmd := &cobra.Command{
		Use:   "import <bundle.tar.gz>",
		Short: "Validate and apply a site bundle, with optional name and pool rewriting",
		Long: `Validate a bundle's manifest, schema, release and file hashes before
writing anything. Then apply its infrastructure, templates and hardware
profiles. --dry-run reports the changes without making them; any other run
requires --confirm.

--namespace moves namespaced objects, --pool renames the ResourcePool and
--name renames the ClusterTemplate and the ConfigMaps it references. Servers
are imported only when --credentials-dir supplies the BMC credential files
the bundle deliberately left out.`,
		Example: example,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !dryRun && !confirm {
				return fmt.Errorf("refusing to import without --confirm (or use --dry-run)")
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			result, err := ocloud.ImportBundle(cmd.Context(), clients, ocloud.BundleImportOptions{
				BundlePath:     args[0],
				Namespace:      namespace,
				Pool:           pool,
				Name:           name,
				DryRun:         dryRun,
				CredentialsDir: credentials,
				TargetRelease:  targetRelease,
			})
			if err != nil {
				return err
			}
			return printInfraResults(cmd, result.Results)
		},
	}
	cmd.Flags().StringVar(&namespace, "namespace", "", "move namespaced objects to this namespace")
	cmd.Flags().StringVar(&pool, "pool", "", "rename the ResourcePool")
	cmd.Flags().StringVar(&name, "name", "", "rename the ClusterTemplate and its referenced ConfigMaps")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report what would change without changing the cluster")
	cmd.Flags().BoolVar(&confirm, "confirm", false, "confirm applying the bundle")
	cmd.Flags().StringVar(&credentials, "credentials-dir", "", "directory holding the BMC credential files named by the bundle")
	cmd.Flags().StringVar(&targetRelease, "target-release", "", "refuse the bundle unless it was exported from this O-Cloud Manager release")
	return cmd
}

func splitCSV(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func needsHub(sections []string) bool {
	for _, section := range sections {
		if section != "values" {
			return true
		}
	}
	return false
}
