package ocloud

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	kfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func bmh(state string) runtime.Object {
	return kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "pool", "host-a", map[string]any{
		"status": map[string]any{"provisioning": map[string]any{"state": state}},
	})
}

// deleteHub is provisionedHub plus host-a, which turns available a few polls
// after the request is gone.
func deleteHub(t *testing.T) *dynfake.FakeDynamicClient {
	t.Helper()
	objs := append(provisionedHub(), bmh("provisioned"))
	d, ok := kubetest.Clients(nil, objs...).Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	// The request lingers for two polls while the finalizer runs.
	var prGets atomic.Int32
	d.PrependReactor("get", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		switch prGets.Add(1) {
		case 1: // the status read before deleting
			return false, nil, nil
		case 2, 3:
			return true, provisioningRequest(prUUID, PhaseDeleting), nil
		}
		return true, nil, apierrors.NewNotFound(kube.GVRProvisioningRequest.GroupResource(), prUUID)
	})
	var bmhGets atomic.Int32
	d.PrependReactor("get", "baremetalhosts", func(k8stesting.Action) (bool, runtime.Object, error) {
		if bmhGets.Add(1) < 3 {
			return true, bmh("deprovisioning"), nil
		}
		return true, bmh("available"), nil
	})
	return d
}

func TestDeleteProvisionDryRun(t *testing.T) {
	c := kubetest.Clients(nil, provisionedHub()...)
	res, err := DeleteProvision(context.Background(), c.Dyn, prUUID, p422, DeleteOptions{DryRun: true}, nil)
	if err != nil || actions(res) != "ProvisioningRequest:would delete,BareMetalHost:would be released" ||
		res[1].Namespace != "pool" || res[1].Name != "host-a" || res[0].Detail != "cluster example" {
		t.Errorf("res = %+v, %v", res, err)
	}
	if _, err := c.Dyn.Resource(kube.GVRProvisioningRequest).Get(context.Background(), prUUID, metav1.GetOptions{}); err != nil {
		t.Errorf("dry run deleted the request: %v", err)
	}
}

func TestDeleteProvisionNoWait(t *testing.T) {
	c := kubetest.Clients(nil, provisionedHub()...)
	res, err := DeleteProvision(context.Background(), c.Dyn, prUUID, p422, DeleteOptions{}, nil)
	if err != nil || actions(res) != "ProvisioningRequest:deleted" {
		t.Errorf("res = %+v, %v", res, err)
	}
	if _, err := c.Dyn.Resource(kube.GVRProvisioningRequest).Get(context.Background(), prUUID, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("request still there: %v", err)
	}
}

func TestDeleteProvisionWait(t *testing.T) {
	var lines []string
	opts := DeleteOptions{Wait: true, Interval: time.Millisecond, Timeout: 5 * time.Second}
	res, err := DeleteProvision(context.Background(), deleteHub(t), prUUID, p422, opts, func(l string) { lines = append(lines, l) })
	if err != nil || actions(res) != "ProvisioningRequest:deleted,BareMetalHost:available" {
		t.Fatalf("res = %+v, %v", res, err)
	}
	// Repeated states are reported once.
	want := "ProvisioningRequest deleting: details deleting|ProvisioningRequest " + prUUID + " deleted|" +
		"BareMetalHost pool/host-a: deprovisioning|BareMetalHost pool/host-a: available"
	if got := strings.Join(lines, "|"); got != want {
		t.Errorf("lines = %s", got)
	}
}

func TestDeleteProvisionErrors(t *testing.T) {
	ctx := context.Background()
	if _, err := DeleteProvision(ctx, kubetest.Clients(nil).Dyn, prUUID, p422, DeleteOptions{}, nil); !errors.Is(err, ErrProvisionNotFound) {
		t.Errorf("absent: %v", err)
	}

	d := deleteHub(t)
	d.PrependReactor("delete", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(kube.GVRProvisioningRequest.GroupResource(), prUUID, errors.New("no"))
	})
	if _, err := DeleteProvision(ctx, d, prUUID, p422, DeleteOptions{}, nil); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Errorf("delete error: %v", err)
	}

	// Deleted by someone else in the meantime: not an error.
	d = deleteHub(t)
	d.PrependReactor("delete", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(kube.GVRProvisioningRequest.GroupResource(), prUUID)
	})
	if res, err := DeleteProvision(ctx, d, prUUID, p422, DeleteOptions{}, nil); err != nil || actions(res) != "ProvisioningRequest:deleted" {
		t.Errorf("already gone: %+v %v", res, err)
	}

	noop := func(string) {}
	short := DeleteOptions{Wait: true, Interval: time.Millisecond, Timeout: 30 * time.Millisecond}
	// The request never goes away.
	stuck := kubetest.Clients(nil, provisionedHub()...).Dyn.(*dynfake.FakeDynamicClient)
	stuck.PrependReactor("delete", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, nil })
	if _, err := DeleteProvision(ctx, stuck, prUUID, p422, short, noop); err == nil || !strings.Contains(err.Error(), "timed out waiting for ProvisioningRequest") {
		t.Errorf("stuck request: %v", err)
	}

	// The request cannot be read while waiting.
	d = deleteHub(t)
	var n atomic.Int32
	d.PrependReactor("get", "provisioningrequests", func(k8stesting.Action) (bool, runtime.Object, error) {
		if n.Add(1) == 1 {
			return false, nil, nil
		}
		return true, nil, apierrors.NewForbidden(kube.GVRProvisioningRequest.GroupResource(), prUUID, errors.New("boom"))
	})
	if _, err := DeleteProvision(ctx, d, prUUID, p422, short, noop); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("read error: %v", err)
	}

	// The host is missing, or never becomes available.
	missing := kubetest.Clients(nil, provisionedHub()...).Dyn
	if _, err := DeleteProvision(ctx, missing, prUUID, p422, short, noop); err == nil || !strings.Contains(err.Error(), "BareMetalHost pool/host-a") {
		t.Errorf("missing host: %v", err)
	}
	busy := kubetest.Clients(nil, append(provisionedHub(), bmh("deprovisioning"))...).Dyn
	if _, err := DeleteProvision(ctx, busy, prUUID, p422, short, noop); err == nil || !strings.Contains(err.Error(), "to be available") {
		t.Errorf("busy host: %v", err)
	}
}

func logPod(ns, name string, containers ...string) *corev1.Pod {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
	for _, c := range containers {
		p.Spec.Containers = append(p.Spec.Containers, corev1.Container{Name: c})
	}
	return p
}

func TestLogTerms(t *testing.T) {
	s := &ProvisionStatus{
		ProvisionSummary: ProvisionSummary{UUID: prUUID, Cluster: "example"},
		Nodes:            []NodeStatus{{BMH: "pool/host-a", Hostname: "a.example.com"}, {Hostname: "a.example.com"}},
	}
	if got := strings.Join(LogTerms(s), ","); got != prUUID+",a.example.com,example,host-a" {
		t.Errorf("terms = %s", got)
	}
	if got := LogTerms(&ProvisionStatus{ProvisionSummary: ProvisionSummary{UUID: prUUID}}); len(got) != 1 {
		t.Errorf("uuid only = %v", got)
	}
}

func TestCollectLogs(t *testing.T) {
	ctx := context.Background()
	k := kfake.NewClientset(
		logPod("ocm", "oran-o2ims-controller-manager-abc", "manager"),
		logPod("ocm", "hardwaremanager-server-abc", "server"),
		logPod(metal3Namespace, "metal3-baremetal-operator-abc", "metal3-baremetal-operator"),
		logPod(metal3Namespace, "metal3-abc", "metal3-httpd", "metal3-ironic"),
		logPod("ocm", "unrelated-abc", "manager"),
	)
	// The fake log of every container is "fake logs".
	var out bytes.Buffer
	notes, err := CollectLogs(ctx, k, ProvisionLogSources("ocm"), []string{"nomatch", "fake"}, time.Hour, &out)
	if err != nil || len(notes) != 0 {
		t.Fatalf("notes = %v, err = %v", notes, err)
	}
	want := "oran-o2ims-controller-manager-abc/manager: fake logs\nhardwaremanager-server-abc/server: fake logs\n" +
		"metal3-baremetal-operator-abc/metal3-baremetal-operator: fake logs\nmetal3-abc/metal3-ironic: fake logs\n"
	if out.String() != want {
		t.Errorf("out:\n%s", out.String())
	}

	out.Reset()
	if _, err := CollectLogs(ctx, k, ProvisionLogSources("ocm"), []string{"nomatch"}, 0, &out); err != nil || out.Len() != 0 {
		t.Errorf("no match: %q %v", out.String(), err)
	}

	notes, err = CollectLogs(ctx, kfake.NewClientset(), ProvisionLogSources("ocm")[:1], []string{"fake"}, time.Hour, &out)
	if err != nil || len(notes) != 1 || !strings.Contains(notes[0], "no oran-o2ims-controller-manager-*/manager pod in ocm") {
		t.Errorf("no pods: %v %v", notes, err)
	}

	failing := kfake.NewClientset()
	failing.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "", errors.New("no"))
	})
	notes, err = CollectLogs(ctx, failing, ProvisionLogSources("ocm")[:1], []string{"fake"}, time.Hour, &out)
	if err != nil || len(notes) != 1 || !strings.Contains(notes[0], "forbidden") {
		t.Errorf("list error: %v %v", notes, err)
	}

	if _, err := CollectLogs(ctx, k, ProvisionLogSources("ocm")[:1], []string{"fake"}, time.Hour, &failingWriter{}); err == nil {
		t.Error("write error: expected an error")
	}
}

type failingWriter struct{}

func (*failingWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestFilterLines(t *testing.T) {
	var out bytes.Buffer
	in := "a uuid here\nnothing\n" + strings.Repeat("x", maxLogLine+1) + "\nafter\n"
	if err := filterLines(strings.NewReader(in), "p/c", []string{"uuid"}, &out); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.HasPrefix(got, "p/c: a uuid here\n# p/c: bufio.Scanner: token too long") {
		t.Errorf("out = %q", got)
	}
	if err := filterLines(strings.NewReader(strings.Repeat("x", maxLogLine+1)), "p/c", nil, &failingWriter{}); err == nil {
		t.Error("write after scan error: expected an error")
	}
}
