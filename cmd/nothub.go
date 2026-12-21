package cmd

import (
	"errors"
	"fmt"
	"net/http"
	"os"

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

// explainError adds what to do to the errors a wrong or stale kubeconfig
// causes: rejected credentials, and a missing API because the cluster is not
// an O-Cloud Manager hub.
func explainError(opts *options, err error) error {
	if apierrors.IsUnauthorized(err) {
		return fmt.Errorf("%w\nthe cluster rejected the credentials in %s: log in again (oc login) or refresh the token", err, kubeconfigName(opts))
	}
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

// kubeconfigName says which kubeconfig the credentials came from.
func kubeconfigName(opts *options) string {
	name := "the kubeconfig"
	switch {
	case opts.kubeconfig != "":
		name = opts.kubeconfig
	case os.Getenv("KUBECONFIG") != "":
		name = os.Getenv("KUBECONFIG")
	}
	if opts.kubeContext != "" {
		name += " (context " + opts.kubeContext + ")"
	}
	return name
}

// explainErrors wraps argument validation and RunE of every command under
// root so these errors are explained and reported once, in one place.
func explainErrors(root *cobra.Command, opts *options) {
	for _, child := range root.Commands() {
		explainErrors(child, opts)
	}
	if root.Args != nil {
		args := root.Args
		root.Args = func(cmd *cobra.Command, positional []string) error {
			if err := args(cmd, positional); err != nil {
				return reportErrorAs(cmd, opts, err)
			}
			return nil
		}
	}
	if root.RunE == nil {
		return
	}
	run := root.RunE
	root.RunE = func(cmd *cobra.Command, args []string) error {
		if err := run(cmd, args); err != nil {
			flushStructured(cmd)
			return reportError(cmd, opts, explainError(opts, err))
		}
		return nil
	}
}
