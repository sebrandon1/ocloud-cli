package ocloud

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	kfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func inventoryObj() runtime.Object {
	return kubetest.Obj("ocloud.openshift.io/v1alpha1", "Inventory", "oran-o2ims", "default", map[string]any{
		"status": map[string]any{
			"conditions": []any{map[string]any{
				"type": "Ready", "status": "True", "reason": "AllServersReady", "message": "ok",
			}},
			"ingressHost": "o2.example.com",
			"clusterID":   "cluster-abc",
		},
	})
}

func pod(name, component string, ready bool, restarts int32, node string) runtime.Object {
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "oran-o2ims",
			Labels:    map[string]string{"app": component},
		},
		Spec: corev1.PodSpec{NodeName: node},
		Status: corev1.PodStatus{
			Phase:             corev1.PodRunning,
			Conditions:        []corev1.PodCondition{{Type: corev1.PodReady, Status: status}},
			ContainerStatuses: []corev1.ContainerStatus{{RestartCount: restarts}},
		},
	}
}

func fullHub() *kube.Clients {
	return kubetest.Clients(
		[]runtime.Object{
			pod("o2ims-server-b", "o2ims", true, 0, "worker-1"),
			pod("o2ims-server-a", "o2ims", false, 3, "worker-2"),
		},
		csvObj("oran-o2ims", "oran-o2ims.v4.22.3", "4.22.3", "Succeeded"),
		csvObj("open-cluster-management", "advanced-cluster-management.v2.17.5", "2.17.5", "Succeeded"),
		csvObj("multicluster-engine", "multicluster-engine.v2.10.1", "2.10.1", "Succeeded"),
		inventoryObj(),
	)
}

func TestGatherHub(t *testing.T) {
	info, err := GatherHub(context.Background(), fullHub(), "")
	if err != nil {
		t.Fatalf("GatherHub: %v", err)
	}
	if info.Context != "fake" || info.ServerVersion != "v1.35.9" {
		t.Errorf("context/version = %q/%q", info.Context, info.ServerVersion)
	}
	if !info.OCloudManager.Found || info.OCloudManager.Profile != "4.22" {
		t.Errorf("OCM = %+v", info.OCloudManager)
	}
	if !info.ACM.Found || info.ACM.Version != "2.17.5" {
		t.Errorf("ACM = %+v", info.ACM)
	}
	if !info.MCE.Found || info.MCE.Version != "2.10.1" {
		t.Errorf("MCE = %+v", info.MCE)
	}
	if info.Inventory == nil || !info.Inventory.Ready || info.Inventory.IngressHost != "o2.example.com" {
		t.Errorf("Inventory = %+v", info.Inventory)
	}
	if len(info.Pods) != 2 {
		t.Fatalf("Pods = %d, want 2", len(info.Pods))
	}
	// Sorted by name: server-a first.
	if info.Pods[0].Name != "o2ims-server-a" || info.Pods[0].Ready || info.Pods[0].Restarts != 3 {
		t.Errorf("Pods[0] = %+v", info.Pods[0])
	}
	if info.Pods[0].Node != "worker-2" {
		t.Errorf("Node = %q", info.Pods[0].Node)
	}
	if len(info.Warnings) != 0 {
		t.Errorf("Warnings = %v", info.Warnings)
	}
}

func TestGatherHubMissingACM(t *testing.T) {
	c := kubetest.Clients(nil,
		csvObj("oran-o2ims", "oran-o2ims.v4.22.3", "4.22.3", "Succeeded"),
		inventoryObj(),
	)
	info, err := GatherHub(context.Background(), c, "")
	if err != nil {
		t.Fatalf("GatherHub: %v", err)
	}
	if info.ACM.Found {
		t.Error("ACM.Found = true")
	}
	if !hasWarning(info.Warnings, "ACM: no cluster service version") {
		t.Errorf("Warnings = %v", info.Warnings)
	}
}

func TestGatherHubMissingInventory(t *testing.T) {
	c := kubetest.Clients(nil,
		csvObj("oran-o2ims", "oran-o2ims.v4.22.3", "4.22.3", "Succeeded"),
		csvObj("open-cluster-management", "advanced-cluster-management.v2.17.5", "2.17.5", "Succeeded"),
		csvObj("multicluster-engine", "multicluster-engine.v2.10.1", "2.10.1", "Succeeded"),
	)
	info, err := GatherHub(context.Background(), c, "")
	if err != nil {
		t.Fatalf("GatherHub: %v", err)
	}
	if info.Inventory != nil {
		t.Errorf("Inventory = %+v, want nil", info.Inventory)
	}
	if !hasWarning(info.Warnings, "no Inventory CR") {
		t.Errorf("Warnings = %v", info.Warnings)
	}
	if !hasWarning(info.Warnings, "does not serve ocloud.openshift.io") {
		t.Errorf("Warnings = %v", info.Warnings)
	}
}

func TestGatherHubForbiddenCSVs(t *testing.T) {
	c := fullHub()
	fakeDyn, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client type")
	}
	fakeDyn.PrependReactor("list", "clusterserviceversions", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(kube.GVRCSV.GroupResource(), "", nil)
	})
	fakeDyn.PrependReactor("get", "subscriptions", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(kube.GVRSubscription.GroupResource(), "", nil)
	})

	info, err := GatherHub(context.Background(), c, "")
	if err != nil {
		t.Fatalf("GatherHub should tolerate forbidden CSVs: %v", err)
	}
	if info.OCloudManager.Found || info.ACM.Found || info.MCE.Found {
		t.Errorf("components should be absent: %+v", info)
	}
	if len(info.Warnings) == 0 {
		t.Error("expected warnings")
	}
}

func TestGatherHubCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := GatherHub(ctx, fullHub(), ""); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func hasWarning(warnings []string, substr string) bool {
	for _, w := range warnings {
		if strings.Contains(w, substr) {
			return true
		}
	}
	return false
}

func TestInventoryReadiness(t *testing.T) {
	cond := func(typ, status, reason string) metav1.Condition {
		return metav1.Condition{Type: typ, Status: metav1.ConditionStatus(status), Reason: reason}
	}
	cases := []struct {
		name       string
		conds      []metav1.Condition
		wantReady  bool
		wantReason string
	}{
		{"ready condition wins", []metav1.Condition{cond("Ready", "False", "Waiting"), cond("AlarmServerAvailable", "True", "")}, false, "Waiting"},
		{"ready condition message fallback", []metav1.Condition{{Type: "Ready", Status: "True", Message: "all good"}}, true, "all good"},
		{"all available", []metav1.Condition{cond("AlarmServerAvailable", "True", ""), cond("ResourceServerAvailable", "True", "")}, true, ""},
		{"all available, no SMO", []metav1.Condition{cond("SmoRegistrationCompleted", "False", "SmoRegistrationSuccessful"), cond("ResourceServerAvailable", "True", "")}, true, "SMO not registered"},
		{"one server down", []metav1.Condition{cond("ResourceServerAvailable", "True", ""), cond("ClusterServerAvailable", "False", "")}, false, "ClusterServerAvailable=False"},
		{"no conditions", nil, false, "no availability conditions reported"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ready, reason := inventoryReadiness(tc.conds)
			if ready != tc.wantReady || reason != tc.wantReason {
				t.Errorf("got (%v, %q), want (%v, %q)", ready, reason, tc.wantReady, tc.wantReason)
			}
		})
	}
}

func TestGatherHubSpokes(t *testing.T) {
	c := kubetest.Clients(nil,
		spoke("example", "tmpl-1", "True", "True"),
		spoke("imported", "", "True", "True"),
	)
	info, err := GatherHub(context.Background(), c, "")
	if err != nil {
		t.Fatalf("GatherHub: %v", err)
	}
	if len(info.Spokes) != 2 || info.Spokes[0].Name != "example" || info.Spokes[0].Template != "tmpl-1" ||
		info.Spokes[1].Template != "" {
		t.Errorf("spokes = %+v", info.Spokes)
	}
}

func TestGatherHubSpokesErrorIsWarning(t *testing.T) {
	// A broken list must not stop the report: the rest of the hub still
	// prints, with a warning that names the failure.
	c := kubetest.Clients(nil)
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("list", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("boom")
	})
	info, err := GatherHub(context.Background(), c, "")
	if err != nil {
		t.Fatalf("GatherHub: %v", err)
	}
	joined := strings.Join(info.Warnings, "; ")
	if !strings.Contains(joined, "spokes") || !strings.Contains(joined, "boom") {
		t.Errorf("warnings = %v", info.Warnings)
	}
}

func crashingPod(name string, statuses ...corev1.ContainerStatus) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "oran-o2ims", Name: name, Labels: map[string]string{"app": "alarms-server"}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: statuses},
	}
}

func TestPodNotReadyReason(t *testing.T) {
	waiting := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
	terminated := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled"}}
	cs := func(state, last corev1.ContainerState) corev1.ContainerStatus {
		return corev1.ContainerStatus{Name: "c", State: state, LastTerminationState: last}
	}
	for name, tc := range map[string]struct {
		pod  *corev1.Pod
		want string
	}{
		"terminated state is not last": {pod: crashingPod("p", cs(terminated, corev1.ContainerState{})), want: ""},
		"last termination": {pod: crashingPod("p",
			cs(corev1.ContainerState{}, terminated)), want: "OOMKilled"},
		"waiting over last": {pod: crashingPod("p", cs(waiting, terminated)), want: "CrashLoopBackOff"},
		"waiting anywhere": {pod: crashingPod("p",
			cs(corev1.ContainerState{}, terminated), cs(waiting, corev1.ContainerState{})), want: "CrashLoopBackOff"},
		"no statuses": {pod: crashingPod("p"), want: ""},
	} {
		if got := podNotReadyReason(tc.pod); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

func TestLastErrorLine(t *testing.T) {
	cases := map[string]struct {
		logs string
		want string
	}{
		"last error wins":   {logs: "error: first\nok\nfailed: last\n", want: "failed: last"},
		"nothing to report": {logs: "starting\nready\n", want: ""},
		"empty":             {logs: "", want: ""},
		"truncated":         {logs: "error " + strings.Repeat("x", podLogLineMax), want: "error " + strings.Repeat("x", podLogLineMax-len("error ")) + "…"},
	}
	for name, tc := range cases {
		if got := lastErrorLine(tc.logs); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

func TestGatherPodsExplainsNotReady(t *testing.T) {
	c := kubetest.Clients([]runtime.Object{crashingPod("alarms-server-1", corev1.ContainerStatus{
		Name:         "alarms-server",
		RestartCount: 3,
		State:        corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
	})})
	k, ok := c.Kube.(*kfake.Clientset)
	if !ok {
		t.Fatal("unexpected typed client")
	}
	k.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() != "log" {
			return false, nil, nil
		}
		return true, &runtime.Unknown{Raw: []byte("starting\nfailed to get alerts: connection refused\n")}, nil
	})

	pods, warnings := gatherPods(context.Background(), c, "oran-o2ims")
	if len(warnings) != 0 || len(pods) != 1 {
		t.Fatalf("pods = %+v, warnings = %v", pods, warnings)
	}
	if pods[0].Reason != "CrashLoopBackOff" || pods[0].Message != "failed to get alerts: connection refused" {
		t.Errorf("pod = %+v", pods[0])
	}
}

func TestGatherPodsToleratesLogFailure(t *testing.T) {
	c := kubetest.Clients([]runtime.Object{crashingPod("alarms-server-1", corev1.ContainerStatus{
		Name:  "alarms-server",
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
	})})
	k, ok := c.Kube.(*kfake.Clientset)
	if !ok {
		t.Fatal("unexpected typed client")
	}
	k.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() != "log" {
			return false, nil, nil
		}
		return true, nil, errors.New("logs unavailable")
	})

	pods, _ := gatherPods(context.Background(), c, "oran-o2ims")
	if len(pods) != 1 || pods[0].Reason != "ImagePullBackOff" || pods[0].Message != "" {
		t.Errorf("pod = %+v", pods)
	}
}
