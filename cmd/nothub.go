package cmd

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/spf13/cobra"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

// ocmAPIGroups are the API groups an O-Cloud Manager hub serves: the
// Inventory's and the ClusterTemplates'.
var ocmAPIGroups = []string{kube.GVRInventory.Group, kube.GVRClusterTemplate.Group}

// isMissingAPI reports whether err is the API server's NotFound for a whole
// resource type, which is what an uninstalled CRD looks like, rather than
// for one named object.
func isMissingAPI(err error) bool {
	var status *apierrors.StatusError
	if !errors.As(err, &status) || status.ErrStatus.Code != http.StatusNotFound {
		return false
	}
	details := status.ErrStatus.Details
	return details == nil || details.Name == ""
}

// notHubError explains that the cluster c points at does not serve group.
func notHubError(c *kube.Clients, group string) error {
	host := "the cluster"
	if c.Config != nil && c.Config.Host != "" {
		host = c.Config.Host
	}
	return fmt.Errorf("%s does not serve %s, so O-Cloud Manager is not installed there: "+
		"is --kubeconfig (or --context) pointing at the hub?", host, group)
}

// explainMissingAPI turns a missing-API error into one that says the
// cluster is not an O-Cloud Manager hub, when that is why.
func explainMissingAPI(opts *options, err error) error {
	if !isMissingAPI(err) {
		return err
	}
	clients, cerr := newClients(opts.kubeconfig, opts.kubeContext, opts.caFile)
	if cerr != nil || clients.Discovery == nil {
		return err
	}
	for _, group := range ocmAPIGroups {
		if ok, derr := kube.HasAPIGroup(clients.Discovery, group); derr == nil && !ok {
			return fmt.Errorf("%w\n%w", err, notHubError(clients, group))
		}
	}
	return err
}

// explainMissingAPIs wraps the RunE of every command under root so a
// missing-API error is explained once, in one place.
func explainMissingAPIs(root *cobra.Command, opts *options) {
	for _, child := range root.Commands() {
		explainMissingAPIs(child, opts)
	}
	if root.RunE == nil {
		return
	}
	run := root.RunE
	root.RunE = func(cmd *cobra.Command, args []string) error {
		if err := run(cmd, args); err != nil {
			return explainMissingAPI(opts, err)
		}
		return nil
	}
}
