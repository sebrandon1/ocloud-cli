package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/o2"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

// defaultTokenCache is where `o2 login` saves its token (mode 600).
func defaultTokenCache() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".ocloud/o2-token.yaml"
	}
	return filepath.Join(home, ".config", "ocloud", "o2-token.yaml")
}

func newO2Command(opts *options) *cobra.Command {
	o2Hub = opts
	cmd := &cobra.Command{
		Use:   "o2",
		Short: "Talk to the O2 IMS REST APIs",
		Example: `  ocloud o2 login --service-account oran-o2ims/test-client
  ocloud o2 clusters`,
	}
	cmd.PersistentFlags().StringVar(&o2Endpoint, "endpoint", "", "O2 IMS endpoint, such as https://o2ims.apps.example.com")
	cmd.PersistentFlags().StringVar(&o2Token, "token", "", "bearer token (default: the one saved by o2 login)")
	cmd.PersistentFlags().StringVar(&o2CachePath, "token-cache", defaultTokenCache(), "where o2 login saves its token")
	cmd.PersistentFlags().StringVar(&o2CA, "o2-ca", "", "PEM CA bundle to trust for the O2 endpoint (for a lab router)")
	cmd.PersistentFlags().StringVar(&o2ServerName, "o2-server-name", "", "TLS server name to verify when reaching the endpoint by IP, such as through a port-forward")
	cmd.AddCommand(
		newO2LoginCommand(opts),
		newO2LocationsCommand(),
		newO2SitesCommand(),
		newO2PoolsCommand(),
		newO2ResourcesCommand(),
		newO2ResourceTypesCommand(),
		newO2ClustersCommand(),
		newO2ProvisioningCommand(),
		newO2AlarmsCommand(opts),
		newO2SubscriptionsCommand(),
		newO2ArtifactsCommand(),
		newO2AlarmConfigCommand(opts),
		newO2SmokeCommand(opts),
	)
	return cmd
}

var (
	o2Endpoint   string
	o2Token      string
	o2CachePath  string
	o2CA         string
	o2ServerName string
	// o2Hub holds the root flags, so the o2 commands can find the endpoint
	// and the router CA on the hub.
	o2Hub *options
)

// o2Options says how to reach an O2 endpoint. hub, when set, is where a
// missing endpoint and an untrusted router CA are looked up.
type o2Options struct {
	endpoint, token, cachePath, caFile, serverName string
	hub                                            *options
}

// o2Client builds a client from the o2 group's flags and the token cache.
func o2Client(ctx context.Context, cachePath string) (*o2.Client, error) {
	return newO2Client(ctx, o2Options{endpoint: o2Endpoint, token: o2Token, cachePath: cachePath,
		caFile: o2CA, serverName: o2ServerName, hub: o2Hub})
}

// o2DiscoveryTimeout bounds the hub lookups, so a stale kubeconfig does not
// stall an O2 call.
const o2DiscoveryTimeout = 10 * time.Second

// hubLookup connects to the hub for one bounded lookup. The caller cancels
// the returned context.
func hubLookup(ctx context.Context, hub *options) (context.Context, context.CancelFunc, *kube.Clients, error) {
	if hub == nil {
		return nil, nil, nil, errors.New("no hub to ask")
	}
	clients, err := newClients(hub.kubeconfig, hub.kubeContext, hub.caFile)
	if err != nil {
		return nil, nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, o2DiscoveryTimeout)
	return ctx, cancel, clients, nil
}

// discoverO2Endpoint reads the O2 IMS endpoint from the hub's Inventory.
func discoverO2Endpoint(ctx context.Context, hub *options) (string, error) {
	ctx, cancel, clients, err := hubLookup(ctx, hub)
	if err != nil {
		return "", err
	}
	defer cancel()
	inventory, err := ocloud.FindInventory(ctx, clients.Dyn, ocloud.OCMNamespace(ctx, clients.Dyn), "")
	if err != nil {
		return "", err
	}
	host, _, _ := unstructured.NestedString(inventory.Object, "status", "ingressHost")
	if host == "" {
		return "", fmt.Errorf("the Inventory %s reports no status.ingressHost yet", inventory.GetName())
	}
	return "https://" + host, nil
}

// routerCAFrom returns a CAFallback that reads the router CA from the hub.
func routerCAFrom(hub *options) func(context.Context) ([]byte, error) {
	return func(ctx context.Context) ([]byte, error) {
		ctx, cancel, clients, err := hubLookup(ctx, hub)
		if err != nil {
			return nil, err
		}
		defer cancel()
		return ocloud.RouterCA(ctx, clients)
	}
}

// newO2Client fills the endpoint and token from the cache where they are not
// given, then from the hub.
func newO2Client(ctx context.Context, opts o2Options) (*o2.Client, error) {
	cache, err := o2.LoadTokenCache(opts.cachePath)
	if err != nil {
		return nil, err
	}
	endpoint, token := opts.endpoint, opts.token
	if endpoint == "" {
		endpoint = cache.Endpoint
	}
	if token == "" {
		token = cache.TokenFor(endpoint)
	}
	if endpoint == "" {
		found, err := discoverO2Endpoint(ctx, opts.hub)
		if err != nil {
			return nil, fmt.Errorf("no endpoint: pass --endpoint, run `o2 login`, or point --kubeconfig at the hub (%w)", err)
		}
		endpoint = found
		if token == "" {
			token = cache.TokenFor(endpoint)
		}
	}
	var ca []byte
	if opts.caFile != "" {
		if ca, err = os.ReadFile(opts.caFile); err != nil {
			return nil, fmt.Errorf("reading --o2-ca: %w", err)
		}
	}
	client, err := o2.NewWithCA(endpoint, token, ca)
	if err != nil {
		return nil, err
	}
	if opts.serverName != "" {
		client = client.WithServerName(opts.serverName)
	}
	// Only a token from the cache can be described by the cache; one from
	// --token is the caller's to replace.
	if token != "" && token == cache.TokenFor(endpoint) {
		client.TokenHint = cache.UnauthorizedHint(time.Now())
	}
	if opts.caFile == "" && opts.hub != nil {
		client.CAFallback = routerCAFrom(opts.hub)
	}
	return client, nil
}

func newO2LoginCommand(opts *options) *cobra.Command {
	var (
		serviceAccount string
		audiences      []string
		duration       time.Duration
		allowLong      bool
	)
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Save an O2 IMS token",
		Long: `Obtain a token for the O2 IMS APIs and save it at mode 600.

With --service-account namespace/name, the token comes from the TokenRequest
API on the hub, with the audiences the hub's release expects: the API server's
default on 4.22, and one per O2 service on 5.x. --audience, repeatable,
overrides them.
With --token, that token is saved instead, such as from an OAuth flow.

--endpoint defaults to the O2 IMS endpoint the hub's Inventory reports, as
shown in ` + "`hub info`" + `, such as https://o2ims.apps.<domain>.`,
		Example: `  ocloud o2 login --service-account oran-o2ims/test-client`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if o2Endpoint == "" {
				found, err := discoverO2Endpoint(cmd.Context(), opts)
				if err != nil {
					return fmt.Errorf("--endpoint is required: it could not be read from the hub (%w)", err)
				}
				o2Endpoint = found
			}
			token, expiry := o2Token, time.Time{}
			if serviceAccount != "" {
				ns, name, err := ocloud.ParseRef(serviceAccount)
				if err != nil {
					return fmt.Errorf("--service-account: %w", err)
				}
				if err := o2.CheckTokenDuration(duration, allowLong); err != nil {
					return err
				}
				clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
				if err != nil {
					return err
				}
				requested := audiences
				if len(requested) == 0 && hubProfile(cmd.Context(), cmd, clients.Dyn).TokenAudience == version.AudiencePerService {
					requested = version.O2Services
				}
				if token, expiry, err = o2.ServiceAccountToken(cmd.Context(), clients.Kube, ns, name, requested, duration); err != nil {
					return err
				}
			}
			if token == "" {
				return fmt.Errorf("give --token, or --service-account namespace/name to mint one")
			}
			if err := o2.SaveTokenCache(o2CachePath, &o2.TokenCache{Endpoint: o2Endpoint, Token: token,
				ExpiresAt: expiry, ServiceAccount: serviceAccount}); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "saved a token for %s in %s (mode 600)\n", o2Endpoint, o2CachePath)
			return nil
		},
	}
	cmd.Flags().StringVar(&serviceAccount, "service-account", "", "namespace/name of a service account whose token to request")
	cmd.Flags().StringArrayVar(&audiences, "audience", nil, "token audience (repeatable; default: what the hub's release expects)")
	addTokenDurationFlags(cmd, &duration, &allowLong, time.Hour)
	return cmd
}

// printO2 lists items as a table or as JSON/YAML.
func printO2[T any](cmd *cobra.Command, header []string, items []T, row func(T) []string) error {
	out := cmd.OutOrStdout()
	switch outputFormat(cmd) {
	case cliout.FormatJSON:
		return cliout.PrintJSON(out, items)
	case cliout.FormatYAML:
		return yamlx.Print(out, items)
	}
	rows := make([][]string, 0, len(items))
	for _, item := range items {
		rows = append(rows, row(item))
	}
	if len(rows) == 0 {
		empty := make([]string, len(header))
		for i := range empty {
			empty[i] = "-"
		}
		empty[0] = "(none)"
		rows = append(rows, empty)
	}
	return cliout.PrintTable(out, header, rows)
}

func newO2LocationsCommand() *cobra.Command {
	return &cobra.Command{
		Use:     "locations",
		Short:   "List global locations",
		Example: `  ocloud o2 locations`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := o2Client(cmd.Context(), o2CachePath)
			if err != nil {
				return err
			}
			items, err := client.Locations(cmd.Context())
			if err != nil {
				return err
			}
			return printO2(cmd, []string{"GLOBAL LOCATION ID", "PARENT", "RESOURCE URI"}, items, func(l o2.Location) []string {
				return []string{l.GlobalLocationID, dash(l.ParentLocationID), dash(l.ResourceURI)}
			})
		},
	}
}

func newO2SitesCommand() *cobra.Command {
	return &cobra.Command{
		Use:     "sites",
		Short:   "List O-Cloud sites",
		Example: `  ocloud o2 sites`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := o2Client(cmd.Context(), o2CachePath)
			if err != nil {
				return err
			}
			items, err := client.OCloudSites(cmd.Context())
			if err != nil {
				return err
			}
			return printO2(cmd, []string{"O-CLOUD SITE ID", "LOCATION", "SERVICE URI"}, items, func(s o2.OCloudSite) []string {
				return []string{s.OCloudSiteID, dash(s.GlobalLocationID), dash(s.OCloudServiceURI)}
			})
		},
	}
}

func newO2PoolsCommand() *cobra.Command {
	return &cobra.Command{
		Use:     "pools",
		Short:   "List resource pools",
		Example: `  ocloud o2 pools`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := o2Client(cmd.Context(), o2CachePath)
			if err != nil {
				return err
			}
			items, err := client.ResourcePools(cmd.Context())
			if err != nil {
				return err
			}
			return printO2(cmd, []string{"POOL ID", "NAME", "SITE", "LOCATION"}, items, func(p o2.ResourcePool) []string {
				return []string{p.ResourcePoolID, dash(p.Name), dash(p.OCloudSiteID), dash(p.GlobalLocationID)}
			})
		},
	}
}

func newO2ResourcesCommand() *cobra.Command {
	var pool string
	cmd := &cobra.Command{
		Use:     "resources",
		Short:   "List a pool's resources (or every pool's)",
		Example: `  ocloud o2 resources`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := o2Client(cmd.Context(), o2CachePath)
			if err != nil {
				return err
			}
			var pools []string
			if pool != "" {
				pools = []string{pool}
			} else {
				listed, err := client.ResourcePools(cmd.Context())
				if err != nil {
					return err
				}
				for _, p := range listed {
					pools = append(pools, p.ResourcePoolID)
				}
			}
			var items []o2.Resource
			for _, id := range pools {
				found, err := client.Resources(cmd.Context(), id)
				if err != nil {
					return err
				}
				items = append(items, found...)
			}
			return printO2(cmd, []string{"RESOURCE ID", "RESOURCE TYPE", "DESCRIPTION"}, items, func(r o2.Resource) []string {
				return []string{r.ResourceID, dash(r.ResourceTypeID), dash(r.Description)}
			})
		},
	}
	cmd.Flags().StringVar(&pool, "pool", "", "only this resource pool")
	return cmd
}

func newO2ResourceTypesCommand() *cobra.Command {
	return &cobra.Command{
		Use:     "resource-types",
		Short:   "List resource types",
		Example: `  ocloud o2 resource-types`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, err := o2Client(cmd.Context(), o2CachePath)
			if err != nil {
				return err
			}
			items, err := client.ResourceTypes(cmd.Context())
			if err != nil {
				return err
			}
			return printO2(cmd, []string{"RESOURCE TYPE ID", "NAME", "DESCRIPTION"}, items, func(r o2.ResourceType) []string {
				return []string{r.ResourceTypeID, dash(r.Name), dash(r.Description)}
			})
		},
	}
}

// addTokenDurationFlags registers --duration and --allow-long-token, which
// o2.CheckTokenDuration validates, for the commands that mint tokens.
func addTokenDurationFlags(cmd *cobra.Command, duration *time.Duration, allowLong *bool, def time.Duration) {
	cmd.Flags().DurationVar(duration, "duration", def,
		fmt.Sprintf("how long the token lasts (%s to %s)", o2.MinTokenDuration, o2.MaxTokenDuration))
	cmd.Flags().BoolVar(allowLong, "allow-long-token", false,
		fmt.Sprintf("allow a --duration over %s", o2.MaxTokenDuration))
}
