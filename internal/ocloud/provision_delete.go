package ocloud

import (
	"context"
	"fmt"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

// bmhAvailable is the BareMetalHost provisioning state of a free host.
const bmhAvailable = "available"

// DeleteOptions configures DeleteProvision.
type DeleteOptions struct {
	DryRun bool
	// Wait waits until the request is gone and its hosts are available.
	Wait     bool
	Interval time.Duration
	Timeout  time.Duration
}

// DeleteProvision deletes a ProvisioningRequest. O-Cloud Manager's finalizer
// then removes the cluster and releases its hosts; nothing is forced. report
// receives progress lines while waiting.
func DeleteProvision(ctx context.Context, dyn dynamic.Interface, id string, p version.Profile, opts DeleteOptions, report func(string)) ([]Result, error) {
	s, err := GetProvisionStatus(ctx, dyn, id, p)
	if err != nil {
		return nil, err
	}
	var bmhs []string
	for _, n := range s.Nodes {
		if n.BMH != "" {
			bmhs = append(bmhs, n.BMH)
		}
	}
	results := []Result{{Kind: provisioningRequestKind, Name: id, Detail: "cluster " + s.Cluster}}
	if opts.DryRun {
		results[0].Action = "would delete"
		for _, b := range bmhs {
			results = append(results, bmhResult(b, "would be released"))
		}
		return results, nil
	}
	err = dyn.Resource(kube.GVRProvisioningRequest).Delete(ctx, id, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("deleting ProvisioningRequest %s: %w", id, err)
	}
	results[0].Action = "deleted"
	if !opts.Wait {
		return results, nil
	}

	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	if err := waitGone(ctx, dyn, id, opts.Interval, report); err != nil {
		return results, err
	}
	for _, b := range bmhs {
		if err := waitAvailable(ctx, dyn, b, opts.Interval, report); err != nil {
			return results, err
		}
		results = append(results, bmhResult(b, bmhAvailable))
	}
	return results, nil
}

func bmhResult(ref string, action Action) Result {
	ns, name, _ := strings.Cut(ref, "/")
	return Result{Kind: kindBareMetalHost, Name: name, Namespace: ns, Action: action}
}

// poll calls check every interval until it reports done or ctx ends.
func poll(ctx context.Context, interval time.Duration, what string, check func() (bool, error)) error {
	for {
		done, err := check()
		if err != nil || done {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("timed out waiting for %s: %w", what, ctx.Err())
		case <-time.After(interval):
		}
	}
}

func waitGone(ctx context.Context, dyn dynamic.Interface, id string, interval time.Duration, report func(string)) error {
	last := ""
	var failed failures
	return poll(ctx, interval, "ProvisioningRequest "+id+" to be deleted", func() (bool, error) {
		pr, err := dyn.Resource(kube.GVRProvisioningRequest).Get(ctx, id, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			report("ProvisioningRequest " + id + " deleted")
			return true, nil
		}
		if err != nil {
			if failed.tolerate(ctx, err, report) {
				return false, nil
			}
			return false, fmt.Errorf("reading ProvisioningRequest %s: %w", id, err)
		}
		failed.ok()
		sm := summarize(pr)
		if line := fmt.Sprintf("ProvisioningRequest %s: %s", sm.Phase, sm.Details); line != last {
			report(line)
			last = line
		}
		return false, nil
	})
}

func waitAvailable(ctx context.Context, dyn dynamic.Interface, ref string, interval time.Duration, report func(string)) error {
	ns, name, _ := strings.Cut(ref, "/")
	last := ""
	var failed failures
	return poll(ctx, interval, "BareMetalHost "+ref+" to be available", func() (bool, error) {
		bmh, err := dyn.Resource(kube.GVRBareMetalHost).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			if failed.tolerate(ctx, err, report) {
				return false, nil
			}
			return false, fmt.Errorf("reading BareMetalHost %s: %w", ref, err)
		}
		failed.ok()
		state := str(bmh, "status", "provisioning", "state")
		if state != last {
			report("BareMetalHost " + ref + ": " + state)
			last = state
		}
		return state == bmhAvailable, nil
	})
}
