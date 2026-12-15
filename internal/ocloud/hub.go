package ocloud

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

// DefaultOCMNamespace is where the operator is installed by default.
const DefaultOCMNamespace = "oran-o2ims"

// inventoryStatus is the status subresource ocloud reads.
type inventoryStatus struct {
	Conditions  []metav1.Condition `json:"conditions"`
	IngressHost string             `json:"ingressHost"`
	ClusterID   string             `json:"clusterID"`
}

// GatherHub collects the O-Cloud Manager report. Only an unreachable API
// server is fatal; absent components become warnings so a partially
// installed hub still produces output.
func GatherHub(ctx context.Context, c *kube.Clients, ocmNamespace string) (*HubInfo, error) {
	if ocmNamespace == "" {
		ocmNamespace = DefaultOCMNamespace
	}

	serverVersion, err := c.ServerVersion()
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info := &HubInfo{Context: c.Context, ServerVersion: serverVersion}

	ocm, warnings := DetectOCM(ctx, c.Dyn)
	info.OCloudManager = ocm
	info.Warnings = append(info.Warnings, warnings...)

	for _, spec := range componentSpecs[1:] {
		comp, err := findCSV(ctx, c.Dyn, spec)
		if err != nil {
			info.Warnings = append(info.Warnings, fmt.Sprintf("%s: %v", spec.Display, err))
		} else if !comp.Found {
			info.Warnings = append(info.Warnings,
				fmt.Sprintf("%s: no cluster service version found in %s", spec.Display, spec.Namespace))
		}
		switch spec.Key {
		case "acm":
			info.ACM = comp
		case "mce":
			info.MCE = comp
		}
	}

	pods, warnings := gatherPods(ctx, c, ocmNamespace)
	info.Pods = pods
	info.Warnings = append(info.Warnings, warnings...)

	inv, warnings := gatherInventory(ctx, c, ocmNamespace)
	info.Inventory = inv
	info.Warnings = append(info.Warnings, warnings...)

	spokes, err := ListSpokes(ctx, c)
	if err != nil {
		info.Warnings = append(info.Warnings, fmt.Sprintf("spokes: %v", err))
	}
	info.Spokes = spokes

	if inv == nil {
		if ok, err := kube.HasAPIGroup(c.Discovery, "ocloud.openshift.io"); err == nil && !ok {
			info.Warnings = append(info.Warnings,
				"the cluster does not serve ocloud.openshift.io; O-Cloud Manager is not installed")
		}
	}

	return info, nil
}

func gatherPods(ctx context.Context, c *kube.Clients, namespace string) ([]PodInfo, []string) {
	var warnings []string
	list, err := c.Kube.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, []string{fmt.Sprintf("listing pods in %s: %v", namespace, err)}
	}

	pods := make([]PodInfo, 0, len(list.Items))
	for i := range list.Items {
		pod := &list.Items[i]
		info := PodInfo{
			Name:      pod.Name,
			Component: pod.Labels["app"],
			Phase:     string(pod.Status.Phase),
			Ready:     podReady(pod),
			Restarts:  podRestarts(pod),
			Node:      pod.Spec.NodeName,
		}
		// A pod that is not ready is the one worth explaining; completed
		// Job pods are left alone.
		if !info.Ready && pod.Status.Phase != corev1.PodSucceeded {
			info.Reason = podNotReadyReason(pod)
			info.Message = podLogErrorLine(ctx, c, pod)
		}
		pods = append(pods, info)
	}
	sort.Slice(pods, func(i, j int) bool { return pods[i].Name < pods[j].Name })
	return pods, warnings
}

// Log reading is best effort: a bounded tail of the last attempt, and a
// timeout so an unavailable log endpoint cannot stall the report.
const (
	podLogTailLines = int64(50)
	podLogTimeout   = 3 * time.Second
	podLogLineMax   = 200
)

// podNotReadyReason is the container state that explains a pod that is not
// ready: a waiting reason such as CrashLoopBackOff first, since it names the
// current state, then the last termination reason.
func podNotReadyReason(pod *corev1.Pod) string {
	var waiting, terminated string
	for _, cs := range pod.Status.ContainerStatuses {
		if w := cs.State.Waiting; w != nil && w.Reason != "" && waiting == "" {
			waiting = w.Reason
		}
		if t := cs.LastTerminationState.Terminated; t != nil && t.Reason != "" {
			terminated = t.Reason
		}
	}
	if waiting != "" {
		return waiting
	}
	return terminated
}

// podLogErrorLine is the last error-looking line of the pod's container log,
// read from the previous attempt after a restart. It is empty when no log is
// readable or no line looks like an error.
func podLogErrorLine(ctx context.Context, c *kube.Clients, pod *corev1.Pod) string {
	for _, cs := range pod.Status.ContainerStatuses {
		tail := podLogTailLines
		opts := &corev1.PodLogOptions{Container: cs.Name, TailLines: &tail, Previous: cs.RestartCount > 0}
		readCtx, cancel := context.WithTimeout(ctx, podLogTimeout)
		raw, err := c.Kube.CoreV1().Pods(pod.Namespace).GetLogs(pod.Name, opts).DoRaw(readCtx)
		cancel()
		if err != nil {
			continue
		}
		if line := lastErrorLine(string(raw)); line != "" {
			return line
		}
	}
	return ""
}

// lastErrorLine is the last non-empty log line that mentions an error or a
// failure, truncated to fit a table cell.
func lastErrorLine(logs string) string {
	lines := strings.Split(logs, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		low := strings.ToLower(line)
		if !strings.Contains(low, "error") && !strings.Contains(low, "failed") {
			continue
		}
		if r := []rune(line); len(r) > podLogLineMax {
			return string(r[:podLogLineMax]) + "…"
		}
		return line
	}
	return ""
}

func podReady(pod *corev1.Pod) bool {
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodReady {
			return cond.Status == corev1.ConditionTrue
		}
	}
	return false
}

func podRestarts(pod *corev1.Pod) int32 {
	var restarts int32
	for _, cs := range pod.Status.ContainerStatuses {
		restarts += cs.RestartCount
	}
	for _, cs := range pod.Status.InitContainerStatuses {
		restarts += cs.RestartCount
	}
	return restarts
}

func gatherInventory(ctx context.Context, c *kube.Clients, namespace string) (*InventoryInfo, []string) {
	res := c.Dyn.Resource(kube.GVRInventory).Namespace(namespace)

	obj, err := res.Get(ctx, "default", metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		list, listErr := res.List(ctx, metav1.ListOptions{})
		if listErr != nil {
			return nil, []string{fmt.Sprintf("reading the Inventory CR in %s: %v", namespace, listErr)}
		}
		if len(list.Items) == 0 {
			return nil, []string{fmt.Sprintf("no Inventory CR found in %s", namespace)}
		}
		obj = &list.Items[0]
	} else if err != nil {
		return nil, []string{fmt.Sprintf("reading the Inventory CR in %s: %v", namespace, err)}
	}

	info := &InventoryInfo{Name: obj.GetName(), Namespace: obj.GetNamespace()}
	if status, found, _ := unstructured.NestedMap(obj.Object, "status"); found {
		var st inventoryStatus
		if convErr := runtime.DefaultUnstructuredConverter.FromUnstructured(status, &st); convErr == nil {
			info.Conditions = st.Conditions
			info.IngressHost = st.IngressHost
			info.ClusterID = st.ClusterID
		}
		info.Ready, info.Reason = inventoryReadiness(info.Conditions)
	}
	return info, nil
}

// Inventory condition types read by inventoryReadiness.
const (
	condReady           = "Ready"
	condAvailableSuffix = "Available"
	condSMORegistered   = "SmoRegistrationCompleted"
)

// inventoryReadiness derives readiness from the Inventory conditions. Older
// operators set a Ready condition; v4.22 sets one <Server>Available
// condition per service instead, which must all be True. SMO registration
// does not affect readiness, since a hub may run without an SMO, but an
// unregistered SMO is reported as the reason.
func inventoryReadiness(conds []metav1.Condition) (bool, string) {
	for _, cond := range conds {
		if cond.Type == condReady {
			reason := cond.Reason
			if reason == "" {
				reason = cond.Message
			}
			return cond.Status == metav1.ConditionTrue, reason
		}
	}
	var down []string
	available, smo := 0, ""
	for _, cond := range conds {
		switch {
		case strings.HasSuffix(cond.Type, condAvailableSuffix):
			available++
			if cond.Status != metav1.ConditionTrue {
				down = append(down, cond.Type+"="+string(cond.Status))
			}
		case cond.Type == condSMORegistered && cond.Status != metav1.ConditionTrue:
			smo = "SMO not registered"
		}
	}
	if available == 0 {
		return false, "no availability conditions reported"
	}
	if len(down) > 0 {
		return false, strings.Join(down, ", ")
	}
	return true, smo
}
