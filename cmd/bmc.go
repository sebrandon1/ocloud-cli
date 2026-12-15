package cmd

import (
	"context"
	"fmt"
	"strings"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/spf13/cobra"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
	"github.com/sebrandon1/ocloud-cli/internal/redfish"
)

func newServerBMCCommand(opts *options) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "bmc",
		Short:   "Talk to a server's BMC over Redfish",
		Example: `  ocloud server bmc ping example-server-1`,
	}
	cmd.AddCommand(newBMCPingCommand(opts), newBMCPowerCommand(opts))
	return cmd
}

// bmcClient builds a Redfish client from a BareMetalHost and its credentials
// Secret.
func bmcClient(ctx context.Context, opts *options, namespace, name string, insecureTLS bool) (*redfish.Client, ocloud.Server, string, error) {
	clients, err := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
	if err != nil {
		return nil, ocloud.Server{}, "", err
	}
	u, server, err := ocloud.GetServer(ctx, clients.Dyn, namespace, name)
	if err != nil {
		return nil, ocloud.Server{}, "", err
	}
	address, _, _ := unstructured.NestedString(u.Object, "spec", "bmc", "address")
	credentialsName, _, _ := unstructured.NestedString(u.Object, "spec", "bmc", "credentialsName")
	if address == "" || credentialsName == "" {
		return nil, server, address, fmt.Errorf("BareMetalHost %s lacks spec.bmc.address or spec.bmc.credentialsName", server.Name)
	}
	secret, err := clients.Kube.CoreV1().Secrets(u.GetNamespace()).Get(ctx, credentialsName, metav1.GetOptions{})
	if err != nil {
		return nil, server, address, fmt.Errorf("reading BMC secret %s/%s: %w", u.GetNamespace(), credentialsName, err)
	}
	client, err := redfish.New(address, string(secret.Data["username"]), string(secret.Data["password"]), insecureTLS)
	if err != nil {
		return nil, server, address, err
	}
	return client, server, address, nil
}

type bmcStatus struct {
	Server  string `json:"server" yaml:"server"`
	Address string `json:"address" yaml:"address"`
	Redfish string `json:"redfish,omitempty" yaml:"redfish,omitempty"`
	Power   string `json:"power,omitempty" yaml:"power,omitempty"`
}

type bmcPowerResult struct {
	Server    string `json:"server" yaml:"server"`
	Action    string `json:"action" yaml:"action"`
	ResetType string `json:"resetType" yaml:"resetType"`
	DryRun    bool   `json:"dryRun" yaml:"dryRun"`
}

func printBMCPower(cmd *cobra.Command, r bmcPowerResult) error {
	if done, err := printStructured(cmd, r); done {
		return err
	}
	action := r.Action
	if r.DryRun {
		action = "would " + action
	}
	return cliout.PrintTable(cmd.OutOrStdout(),
		[]string{"SERVER", "ACTION", "RESET TYPE"},
		[][]string{{r.Server, action, r.ResetType}})
}

func newBMCPingCommand(opts *options) *cobra.Command {
	var (
		namespace   string
		insecureTLS bool
	)
	cmd := &cobra.Command{
		Use:   "ping [NAMESPACE/]NAME",
		Short: "Check that the BMC answers Redfish",
		Example: `  ocloud server bmc ping example-server-1
  ocloud server bmc ping example-server-1 --bmc-insecure-tls`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, server, address, err := bmcClient(cmd.Context(), opts, namespace, args[0], insecureTLS)
			if err != nil {
				return err
			}
			version, err := client.Ping(cmd.Context())
			if err != nil {
				return err
			}
			power, err := client.PowerState(cmd.Context())
			if err != nil {
				power = ""
			}
			if done, err := printStructured(cmd, bmcStatus{Server: server.Name, Address: address, Redfish: version, Power: power}); done {
				return err
			}
			return cliout.PrintTable(cmd.OutOrStdout(),
				[]string{"SERVER", "ADDRESS", "REDFISH", "POWER"},
				[][]string{{server.Name, address, dash(version), dash(power)}})
		},
	}
	cmd.Flags().StringVar(&namespace, "namespace", "", "namespace of the BareMetalHost (searched if empty)")
	cmd.Flags().BoolVar(&insecureTLS, "bmc-insecure-tls", false, "disable BMC certificate verification")
	return cmd
}

var powerActions = map[string]struct{ resetType, action string }{
	"on":    {"On", "power on"},
	"off":   {"GracefulShutdown", "power off"},
	"reset": {"GracefulRestart", "reset"},
}

func newBMCPowerCommand(opts *options) *cobra.Command {
	var (
		namespace   string
		state       string
		force       bool
		confirm     bool
		dryRun      bool
		insecureTLS bool
	)
	cmd := &cobra.Command{
		Use:   "power [NAMESPACE/]NAME --state on|off|reset",
		Short: "Power a server on, off or reset it",
		Example: `  ocloud server bmc power example-server-1 --state off --dry-run
  ocloud server bmc power example-server-1 --state on
  ocloud server bmc power example-server-1 --state off --confirm`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			state = strings.ToLower(state)
			action, ok := powerActions[state]
			if !ok {
				return fmt.Errorf("--state must be one of on, off or reset, got %q", state)
			}
			resetType := action.resetType
			actionName := action.action
			if force {
				switch state {
				case "off":
					resetType, actionName = "ForceOff", "force power off"
				case "reset":
					resetType, actionName = "ForceRestart", "force reset"
				}
			}

			client, server, _, err := bmcClient(cmd.Context(), opts, namespace, args[0], insecureTLS)
			if err != nil {
				return err
			}

			result := bmcPowerResult{Server: server.Name, Action: actionName, ResetType: resetType, DryRun: dryRun}
			if dryRun {
				return printBMCPower(cmd, result)
			}
			if state != "on" && !confirm {
				return fmt.Errorf("refusing to %s without --confirm", actionName)
			}
			if err := client.SetPower(cmd.Context(), resetType); err != nil {
				return err
			}
			return printBMCPower(cmd, result)
		},
	}
	cmd.Flags().StringVar(&namespace, "namespace", "", "namespace of the BareMetalHost (searched if empty)")
	cmd.Flags().StringVar(&state, "state", "", "on, off or reset")
	cmd.Flags().BoolVar(&force, "force", false, "use ForceOff/ForceRestart instead of graceful actions")
	cmd.Flags().BoolVar(&confirm, "confirm", false, "confirm the power change")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report the action without sending it")
	cmd.Flags().BoolVar(&insecureTLS, "bmc-insecure-tls", false, "disable BMC certificate verification")
	_ = cmd.MarkFlagRequired("state")
	return cmd
}
