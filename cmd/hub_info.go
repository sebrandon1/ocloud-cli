package cmd

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/sebrandon1/go-toolbox/cliout"
	"github.com/sebrandon1/go-toolbox/yamlx"
	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"

	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
)

func printHubInfo(cmd *cobra.Command, info *ocloud.HubInfo, showCompleted bool) error {
	out := cmd.OutOrStdout()
	switch outputFormat(cmd) {
	case cliout.FormatJSON:
		return cliout.PrintJSON(out, info)
	case cliout.FormatYAML:
		return yamlx.Print(out, info)
	}

	if _, err := fmt.Fprintf(out, "Hub  %s  ·  Kubernetes %s\n\n", dash(info.Context), dash(info.ServerVersion)); err != nil {
		return err
	}

	if err := writeLine(out, "Components"); err != nil {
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
	if err := writeLine(out, ""); err != nil {
		return err
	}

	if err := writeLine(out, "Inventory"); err != nil {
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
	if err := writeLine(out, ""); err != nil {
		return err
	}

	if err := printSpokes(out, info.Spokes); err != nil {
		return err
	}
	if err := writeLine(out, ""); err != nil {
		return err
	}

	visible, completed, nodes := splitPods(info.Pods, showCompleted)
	if err := writeLine(out, podSummary(visible, completed, nodes)); err != nil {
		return err
	}

	podRows := make([][]string, 0, len(visible))
	for _, p := range visible {
		podRows = append(podRows, []string{
			p.Name, dash(p.Component), yesNo(p.Ready), p.Phase, strconv.Itoa(int(p.Restarts)),
		})
	}
	header := []string{"POD", "COMPONENT", "READY", "STATUS", "RESTARTS"}
	// The reason a pod is down earns a column only when some pod has one, so
	// a healthy hub's table stays narrow.
	if podWhyColumn(visible) {
		header = append(header, "WHY")
		for i := range podRows {
			podRows[i] = append(podRows[i], dash(podWhy(visible[i])))
		}
	}
	// The node is the same on every row of a single-node hub, so it only
	// earns a column when it distinguishes the rows.
	if len(nodes) > 1 {
		header = append(header, "NODE")
		for i := range podRows {
			podRows[i] = append(podRows[i], dash(visible[i].Node))
		}
	}
	if len(podRows) == 0 {
		empty := make([]string, len(header))
		for i := range empty {
			empty[i] = "-"
		}
		empty[0] = "(none)"
		podRows = append(podRows, empty)
	}
	return cliout.PrintTable(out, header, podRows)
}

// podWhyColumn reports whether any pod has a reason or log line to show.
func podWhyColumn(pods []ocloud.PodInfo) bool {
	for _, p := range pods {
		if podWhy(p) != "" {
			return true
		}
	}
	return false
}

// podWhy is a pod's reason and last error log line on one line.
func podWhy(p ocloud.PodInfo) string {
	switch {
	case p.Reason != "" && p.Message != "":
		return p.Reason + ": " + p.Message
	case p.Reason != "":
		return p.Reason
	default:
		return p.Message
	}
}

// writeLine writes one line of the report and propagates a write error.
func writeLine(out io.Writer, s string) error {
	_, err := fmt.Fprintln(out, s)
	return err
}

// splitPods drops completed pods unless they were asked for, counts them,
// and returns the distinct nodes the listed pods run on.
func splitPods(pods []ocloud.PodInfo, showCompleted bool) (visible []ocloud.PodInfo, completed int, nodes []string) {
	seen := map[string]bool{}
	for _, p := range pods {
		if !showCompleted && p.Phase == string(corev1.PodSucceeded) {
			completed++
			continue
		}
		visible = append(visible, p)
		if p.Node != "" && !seen[p.Node] {
			seen[p.Node] = true
			nodes = append(nodes, p.Node)
		}
	}
	return visible, completed, nodes
}

// podSummary is the line above the pod table: how many are ready, how many
// completed jobs were hidden, and where they run.
func podSummary(visible []ocloud.PodInfo, completed int, nodes []string) string {
	ready := 0
	for _, p := range visible {
		if p.Ready {
			ready++
		}
	}
	var b strings.Builder
	if ready == len(visible) {
		fmt.Fprintf(&b, "Pods  %d ready", ready)
	} else {
		fmt.Fprintf(&b, "Pods  %d of %d ready", ready, len(visible))
	}
	if completed > 0 {
		noun := "jobs"
		if completed == 1 {
			noun = "job"
		}
		fmt.Fprintf(&b, "  ·  %d completed %s hidden", completed, noun)
	}
	if len(nodes) == 1 {
		fmt.Fprintf(&b, "  ·  all on %s", nodes[0])
	} else if len(nodes) > 1 {
		fmt.Fprintf(&b, "  ·  on %d nodes", len(nodes))
	}
	return b.String()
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
