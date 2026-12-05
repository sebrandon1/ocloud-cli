package ocloud

import (
	"context"
	"fmt"

	"github.com/sebrandon1/ocloud-cli/internal/o2"
)

// VerifyO2 checks that the O2 IMS APIs know the cluster: its node cluster,
// cluster resources, alarms and subscriptions. It is appended by
// `verify cluster` when an O2 endpoint is given.
func VerifyO2(ctx context.Context, client *o2.Client, cluster, alarmsVersion string) []Check {
	var checks []Check

	clusters, err := client.NodeClusters(ctx)
	switch {
	case err != nil:
		checks = append(checks, fail("o2 node cluster", err.Error()))
	case !hasNodeCluster(clusters, cluster):
		checks = append(checks, fail("o2 node cluster",
			fmt.Sprintf("the O2 cluster API lists %d clusters and none is %q; is the inventory subscribed to the cluster server?", len(clusters), cluster)))
	default:
		checks = append(checks, ok("o2 node cluster", fmt.Sprintf("%q is listed", cluster)))
	}

	if resources, err := client.ClusterResources(ctx); err != nil {
		checks = append(checks, warn("o2 cluster resources", err.Error()))
	} else {
		checks = append(checks, ok("o2 cluster resources", fmt.Sprintf("%d resources", len(resources))))
	}

	if alarms, err := client.Alarms(ctx, alarmsVersion); err != nil {
		checks = append(checks, warn("o2 alarms", err.Error()))
	} else {
		checks = append(checks, ok("o2 alarms", fmt.Sprintf("%d active alarms (%s)", len(alarms), alarmsVersion)))
	}

	if subs, err := client.Subscriptions(ctx); err != nil {
		checks = append(checks, warn("o2 subscriptions", err.Error()))
	} else {
		checks = append(checks, ok("o2 subscriptions", fmt.Sprintf("%d subscriptions", len(subs))))
	}
	return checks
}

func hasNodeCluster(clusters []o2.NodeCluster, name string) bool {
	for _, c := range clusters {
		if c.Name == name || c.NodeClusterID == name {
			return true
		}
	}
	return false
}
