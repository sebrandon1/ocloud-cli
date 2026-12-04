package cmd

import (
	"fmt"
	"strconv"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func printHubInfo(cmd *cobra.Command, info *ocloud.HubInfo) error {
	out := cmd.OutOrStdout()
	switch outputFormat(cmd) {
	case cliout.FormatJSON:
		return cliout.PrintJSON(out, info)
	case cliout.FormatYAML:
		return yamlx.Print(out, info)
	}

	if _, err := fmt.Fprintf(out, "Cluster   %s   %s\n\n", info.Context, info.ServerVersion); err != nil {
		return err
	}

	componentRows := make([][]string, 0, 3)
	for _, c := range []ocloud.Component{info.OCloudManager, info.ACM, info.MCE} {
		componentRows = append(componentRows, []string{
			c.Name, dash(c.Version), dash(c.Phase), yesNo(c.Found), c.Namespace, dash(c.Profile),
		})
	}
	if err := cliout.PrintTable(out, []string{"COMPONENT", "VERSION", "PHASE", "FOUND", "NAMESPACE", "PROFILE"}, componentRows); err != nil {
		return err
	}

	inventoryRows := [][]string{{"(none)", "-", "not found", "-", "-"}}
	if inv := info.Inventory; inv != nil {
		inventoryRows = [][]string{{
			inv.Name, yesNo(inv.Ready), dash(inv.Reason), dash(inv.IngressHost), dash(inv.ClusterID),
		}}
	}
	if err := cliout.PrintTable(out, []string{"INVENTORY", "READY", "REASON", "INGRESS", "CLUSTER ID"}, inventoryRows); err != nil {
		return err
	}

	podRows := make([][]string, 0, len(info.Pods))
	for _, p := range info.Pods {
		podRows = append(podRows, []string{
			p.Name, dash(p.Component), yesNo(p.Ready), p.Phase, strconv.Itoa(int(p.Restarts)), dash(p.Node),
		})
	}
	if len(podRows) == 0 {
		podRows = append(podRows, []string{"(none)", "-", "-", "-", "-", "-"})
	}
	return cliout.PrintTable(out, []string{"POD", "COMPONENT", "READY", "STATUS", "RESTARTS", "NODE"}, podRows)
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
