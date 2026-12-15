package cmd

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func newHubInventoryCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "inventory",
		Short:   "Inspect and configure the O-Cloud Inventory CR",
		Example: `  ocloud hub inventory show`,
	}
	cmd.AddCommand(newHubInventoryShowCommand(opts), newHubInventorySetCommand(opts), newHubInventoryWaitCommand(opts))
	return cmd
}

// inventoryNamespace is the Inventory's namespace unless -n says otherwise.
func inventoryNamespace(ctx context.Context, opts *options, namespace string) (string, error) {
	if namespace != "" {
		return namespace, nil
	}
	clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
	if err != nil {
		return "", err
	}
	return ocloud.OCMNamespace(ctx, clients.Dyn), nil
}

func newHubInventoryShowCommand(opts *options) *cobra.Command {
	var (
		namespace string
		name      string
	)
	cmd := &cobra.Command{
		Use:   "show",
		Short: "Show the Inventory spec and status",
		Long: `Print the SMO registration (URL, OAuth client), ingress host, CA bundle,
per-server settings, and the status conditions. Secret content is never part
of the spec: only the names of Secrets are shown.`,
		Example: `  ocloud hub inventory show
  ocloud hub inventory show -o yaml`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ns, err := inventoryNamespace(cmd.Context(), opts, namespace)
			if err != nil {
				return err
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			inventory, err := ocloud.FindInventory(cmd.Context(), clients.Dyn, ns, name)
			if err != nil {
				return err
			}
			report := ocloud.ReportInventory(inventory)
			out := cmd.OutOrStdout()
			switch outputFormat(cmd) {
			case cliout.FormatJSON:
				return cliout.PrintJSON(out, report)
			case cliout.FormatYAML:
				return yamlx.Print(out, report)
			}
			w := &errWriter{w: out}
			w.printf("Inventory %s (%s)\n", report.Name, report.Namespace)
			w.printf("  cloudID:     %s\n  smo:         %s\n  oauth:       %s (client secret %s)\n  ingress:     %s\n  caBundle:    %s\n",
				dash(report.CloudID), dash(report.SMOURL), dash(report.OAuthURL), dash(report.OAuthClientSecret),
				dash(report.IngressHost), dash(report.CABundleName))
			if len(report.Servers) > 0 {
				w.printf("  servers:     %s\n", joinOrDash(report.Servers))
			}
			w.printf("  ready:       %v (%s)\n", report.Ready, dash(report.Reason))
			w.section("Conditions", conditionTable(report.Conditions))
			return w.err
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the Inventory (default: O-Cloud Manager's)")
	cmd.Flags().StringVar(&name, "name", "", "Inventory name (default: the one in the namespace)")
	return cmd
}

func newHubInventorySetCommand(opts *options) *cobra.Command {
	var (
		namespace string
		name      string
		dryRun    bool
		cloudID   string
		smoURL    string
		oauth     string
		caBundle  string
		ingress   string
	)
	cmd := &cobra.Command{
		Use:   "set",
		Short: "Change selected Inventory fields, showing the diff first",
		Long: `Patch only the fields you give; everything else is left alone.

  --cloud-id               spec.cloudID (a UUID; it is the O-Cloud's globalCloudId)
  --smo-url                spec.smo.url
  --oauth-client-secret    spec.smo.oauth.clientSecretName
  --ca-bundle-configmap    spec.caBundleName
  --ingress-host           spec.ingress.ingressHost

--dry-run prints the diff and writes nothing. Secret content is never read
or printed: only the Secret's name is set.`,
		Example: `  ocloud hub inventory set --dry-run --smo-url https://smo.example.com
  ocloud hub inventory set --smo-url https://smo.example.com`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ns, err := inventoryNamespace(cmd.Context(), opts, namespace)
			if err != nil {
				return err
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			inventory, err := ocloud.FindInventory(cmd.Context(), clients.Dyn, ns, name)
			if err != nil {
				return err
			}
			if cmd.Flags().Changed("cloud-id") {
				if _, err := uuid.Parse(cloudID); err != nil {
					return fmt.Errorf("--cloud-id %q is not a UUID", cloudID)
				}
			}
			changes := ocloud.InventoryChanges{}
			for flag, target := range map[string]**string{
				"cloud-id":            &changes.CloudID,
				"smo-url":             &changes.SMOURL,
				"oauth-client-secret": &changes.OAuthClientSecret,
				"ca-bundle-configmap": &changes.CABundleName,
				"ingress-host":        &changes.IngressHost,
			} {
				if cmd.Flags().Changed(flag) {
					value := map[string]string{"cloud-id": cloudID, "smo-url": smoURL, "oauth-client-secret": oauth,
						"ca-bundle-configmap": caBundle, "ingress-host": ingress}[flag]
					*target = &value
				}
			}
			diff, action, err := ocloud.SetInventory(cmd.Context(), clients.Dyn, inventory, changes, dryRun)
			if err != nil {
				for _, line := range diff {
					_, _ = fmt.Fprintln(cmd.ErrOrStderr(), line)
				}
				return err
			}
			res := ocloud.Result{Kind: "Inventory", Name: inventory.GetName(), Namespace: inventory.GetNamespace(),
				Action: action}
			if outputFormat(cmd) == cliout.FormatTable {
				// The diff lines above the table say what changed.
				for _, line := range diff {
					_, _ = fmt.Fprintln(cmd.OutOrStdout(), line)
				}
			} else {
				res.Detail = strings.Join(diff, "; ")
			}
			return printInfraResults(cmd, []ocloud.Result{res})
		},
	}
	f := cmd.Flags()
	f.StringVarP(&namespace, "namespace", "n", "", "namespace of the Inventory (default: O-Cloud Manager's)")
	f.StringVar(&name, "name", "", "Inventory name (default: the one in the namespace)")
	f.BoolVar(&dryRun, "dry-run", false, "print the diff without changing anything")
	f.StringVar(&cloudID, "cloud-id", "", "spec.cloudID, a UUID")
	f.StringVar(&smoURL, "smo-url", "", "spec.smo.url")
	f.StringVar(&oauth, "oauth-client-secret", "", "spec.smo.oauth.clientSecretName")
	f.StringVar(&caBundle, "ca-bundle-configmap", "", "spec.caBundleName")
	f.StringVar(&ingress, "ingress-host", "", "spec.ingress.ingressHost")
	return cmd
}

func newHubInventoryWaitCommand(opts *options) *cobra.Command {
	var (
		namespace string
		name      string
		timeout   time.Duration
		interval  time.Duration
	)
	cmd := &cobra.Command{
		Use:     "wait-ready",
		Short:   "Wait until the Inventory reports ready",
		Example: `  ocloud hub inventory wait-ready`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ns, err := inventoryNamespace(cmd.Context(), opts, namespace)
			if err != nil {
				return err
			}
			clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
			if err != nil {
				return err
			}
			report, err := ocloud.WaitInventoryReady(cmd.Context(), clients.Dyn, ns, name, interval, timeout,
				func(line string) {
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s %s\n", time.Now().Format(time.TimeOnly), line)
				})
			if report != nil {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Inventory %s ready: %v (%s)\n", report.Name, report.Ready, dash(report.Reason))
			}
			return err
		},
	}
	cmd.Flags().StringVarP(&namespace, "namespace", "n", "", "namespace of the Inventory (default: O-Cloud Manager's)")
	cmd.Flags().StringVar(&name, "name", "", "Inventory name (default: the one in the namespace)")
	cmd.Flags().DurationVar(&timeout, "timeout", 10*time.Minute, "how long to wait")
	cmd.Flags().DurationVar(&interval, "interval", 5*time.Second, "how often to poll")
	return cmd
}
