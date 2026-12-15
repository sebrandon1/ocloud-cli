package ocloud

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// devLogAliases maps a short component name to the pod-name prefix the
// operator gives it. A product build uses another package name, so matching
// also falls back to a substring of the pod name and the app label.
var devLogAliases = map[string]string{
	"controller":      "oran-o2ims-controller-manager",
	"hardware":        "hardwaremanager-server",
	"hardwaremanager": "hardwaremanager-server",
	"alarms":          "alarms-server",
	"artifacts":       "artifacts-server",
	"cluster":         "cluster-server",
	"provisioning":    "provisioning-server",
	"resource":        "resource-server",
}

// PodLogTarget is one container to read.
type PodLogTarget struct {
	Namespace string
	Pod       string
	Container string
}

// LogLine is one line read from a container.
type LogLine struct {
	Pod       string `json:"pod" yaml:"pod"`
	Container string `json:"container" yaml:"container"`
	Line      string `json:"line" yaml:"line"`
}

// LogComponentInfo is one component discovered on the hub.
type LogComponentInfo struct {
	Component string `json:"component" yaml:"component"`
	Pods      int    `json:"pods" yaml:"pods"`
	Ready     int    `json:"ready" yaml:"ready"`
}

// LogReadOptions bound and filter a non-following read.
type LogReadOptions struct {
	Since    time.Duration
	Tail     int64
	Previous bool
	Grep     string
}

// SelectLogTargets lists the containers of the pods that make up component,
// or of every pod in the namespace when component is empty.
func SelectLogTargets(ctx context.Context, k kubernetes.Interface, namespace, component string) ([]PodLogTarget, error) {
	pods, err := k.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing pods in %s: %w", namespace, err)
	}
	var targets []PodLogTarget
	for i := range pods.Items {
		pod := &pods.Items[i]
		if pod.Status.Phase == corev1.PodSucceeded {
			continue
		}
		if component != "" && !podMatchesComponent(pod, component) {
			continue
		}
		for _, container := range pod.Spec.Containers {
			targets = append(targets, PodLogTarget{Namespace: pod.Namespace, Pod: pod.Name, Container: container.Name})
		}
	}
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].Pod != targets[j].Pod {
			return targets[i].Pod < targets[j].Pod
		}
		return targets[i].Container < targets[j].Container
	})
	if len(targets) == 0 && component != "" {
		available, _ := LogComponents(ctx, k, namespace)
		if len(available) == 0 {
			return nil, fmt.Errorf("no pods in %s; is O-Cloud Manager running?", namespace)
		}
		names := make([]string, 0, len(available))
		for _, info := range available {
			names = append(names, info.Component)
		}
		return nil, fmt.Errorf("no pod matches %q; components on this hub: %s", component, strings.Join(names, ", "))
	}
	return targets, nil
}

// podMatchesComponent reports whether a pod belongs to component.
func podMatchesComponent(pod *corev1.Pod, component string) bool {
	lower := strings.ToLower(component)
	if prefix, ok := devLogAliases[lower]; ok && strings.HasPrefix(pod.GetName(), prefix+"-") {
		return true
	}
	if strings.Contains(strings.ToLower(pod.GetName()), lower) {
		return true
	}
	return strings.Contains(strings.ToLower(pod.GetLabels()["app"]), lower)
}

// LogComponents groups the pods in namespace by component, for --list.
func LogComponents(ctx context.Context, k kubernetes.Interface, namespace string) ([]LogComponentInfo, error) {
	pods, err := k.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing pods in %s: %w", namespace, err)
	}
	byName := map[string]*LogComponentInfo{}
	for i := range pods.Items {
		pod := &pods.Items[i]
		if pod.Status.Phase == corev1.PodSucceeded {
			continue
		}
		name := logComponentName(pod)
		info, ok := byName[name]
		if !ok {
			info = &LogComponentInfo{Component: name}
			byName[name] = info
		}
		info.Pods++
		if podReady(pod) {
			info.Ready++
		}
	}
	out := make([]LogComponentInfo, 0, len(byName))
	for _, info := range byName {
		out = append(out, *info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Component < out[j].Component })
	return out, nil
}

// logComponentName is the app label, else the alias the pod name starts with,
// else the pod name without its replica-set suffix.
func logComponentName(pod *corev1.Pod) string {
	if app := pod.GetLabels()["app"]; app != "" {
		return app
	}
	for _, prefix := range devLogAliases {
		if strings.HasPrefix(pod.GetName(), prefix+"-") {
			return prefix
		}
	}
	parts := strings.Split(pod.GetName(), "-")
	if len(parts) > 2 {
		return strings.Join(parts[:len(parts)-2], "-")
	}
	return pod.GetName()
}

// ReadLogs reads the recent log of each target, keeps the lines that contain
// grep (all lines when grep is empty), and returns them in target order.
func ReadLogs(ctx context.Context, k kubernetes.Interface, targets []PodLogTarget, opts LogReadOptions) ([]LogLine, []string, error) {
	var lines []LogLine
	var notes []string
	for _, target := range targets {
		podOpts := &corev1.PodLogOptions{Container: target.Container, Previous: opts.Previous}
		if opts.Since > 0 {
			seconds := int64(opts.Since.Seconds())
			podOpts.SinceSeconds = &seconds
		}
		if opts.Tail > 0 {
			tail := opts.Tail
			podOpts.TailLines = &tail
		}
		stream, err := k.CoreV1().Pods(target.Namespace).GetLogs(target.Pod, podOpts).Stream(ctx)
		if err != nil {
			notes = append(notes, fmt.Sprintf("%s/%s: %v", target.Pod, target.Container, err))
			continue
		}
		err = scanLines(stream, func(line string) error {
			if opts.Grep == "" || strings.Contains(line, opts.Grep) {
				lines = append(lines, LogLine{Pod: target.Pod, Container: target.Container, Line: line})
			}
			return nil
		})
		_ = stream.Close()
		if err != nil {
			notes = append(notes, fmt.Sprintf("%s/%s: %v", target.Pod, target.Container, err))
		}
	}
	return lines, notes, nil
}

// FollowLogs streams each target's log to w until the context is cancelled,
// prefixing every line with pod/container.
func FollowLogs(ctx context.Context, k kubernetes.Interface, targets []PodLogTarget, opts LogReadOptions, w io.Writer) error {
	var (
		mu   sync.Mutex
		wg   sync.WaitGroup
		werr error
	)
	write := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		if _, err := fmt.Fprintf(w, format, args...); err != nil && werr == nil {
			werr = err
		}
	}
	for _, target := range targets {
		podOpts := &corev1.PodLogOptions{Container: target.Container, Follow: true, Previous: opts.Previous}
		if opts.Since > 0 {
			seconds := int64(opts.Since.Seconds())
			podOpts.SinceSeconds = &seconds
		}
		if opts.Tail > 0 {
			tail := opts.Tail
			podOpts.TailLines = &tail
		}
		wg.Add(1)
		go func(target PodLogTarget, podOpts *corev1.PodLogOptions) {
			defer wg.Done()
			stream, err := k.CoreV1().Pods(target.Namespace).GetLogs(target.Pod, podOpts).Stream(ctx)
			if err != nil {
				write("# %s/%s: %v\n", target.Pod, target.Container, err)
				return
			}
			defer func() { _ = stream.Close() }()
			prefix := target.Pod + "/" + target.Container
			_ = scanLines(stream, func(line string) error {
				if opts.Grep == "" || strings.Contains(line, opts.Grep) {
					write("%s: %s\n", prefix, line)
				}
				return nil
			})
		}(target, podOpts)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil
	}
	return werr
}

// scanLines calls fn for each line, with a bound on line length.
func scanLines(r io.Reader, fn func(string) error) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), maxLogLine)
	for sc.Scan() {
		if err := fn(sc.Text()); err != nil {
			return err
		}
	}
	return sc.Err()
}
