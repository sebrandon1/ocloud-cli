package ocloud

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// LogSource is one container whose log may mention a request.
type LogSource struct {
	Namespace string
	PodPrefix string
	Container string
}

// metal3Namespace is where OpenShift runs Ironic and the BareMetalHost
// operator.
const metal3Namespace = "openshift-machine-api"

// ProvisionLogSources are the containers that act on a ProvisioningRequest:
// the O-Cloud Manager controller and hardware manager, the BareMetalHost
// operator and Ironic.
func ProvisionLogSources(ocmNamespace string) []LogSource {
	return []LogSource{
		{ocmNamespace, "oran-o2ims-controller-manager-", "manager"},
		{ocmNamespace, "hardwaremanager-server-", "server"},
		{metal3Namespace, "metal3-baremetal-operator-", "metal3-baremetal-operator"},
		{metal3Namespace, "metal3-", "metal3-ironic"},
	}
}

// LogTerms are the strings that tie a log line to the request: its UUID,
// the cluster name, and its hosts' BareMetalHost names and hostnames.
func LogTerms(s *ProvisionStatus) []string {
	set := map[string]bool{s.UUID: true}
	if s.Cluster != "" {
		set[s.Cluster] = true
	}
	for _, n := range s.Nodes {
		if _, name, ok := strings.Cut(n.BMH, "/"); ok {
			set[name] = true
		}
		if n.Hostname != "" {
			set[n.Hostname] = true
		}
	}
	terms := make([]string, 0, len(set))
	for t := range set {
		terms = append(terms, t)
	}
	sort.Strings(terms)
	return terms
}

// maxLogLine bounds one log line; Ironic logs can carry large payloads.
const maxLogLine = 1 << 20

// CollectLogs writes the lines of each source's recent log that contain any
// of the terms, prefixed with pod/container. Sources without a matching pod
// are reported in the returned notes.
func CollectLogs(ctx context.Context, k kubernetes.Interface, sources []LogSource, terms []string, since time.Duration, w io.Writer) ([]string, error) {
	var notes []string
	seconds := int64(since.Seconds())
	for _, src := range sources {
		pods, err := k.CoreV1().Pods(src.Namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			notes = append(notes, fmt.Sprintf("%s/%s*: %v", src.Namespace, src.PodPrefix, err))
			continue
		}
		found := false
		for i := range pods.Items {
			pod := &pods.Items[i]
			if !strings.HasPrefix(pod.Name, src.PodPrefix) || !hasContainer(pod, src.Container) {
				continue
			}
			found = true
			if err := matchLog(ctx, k, pod, src.Container, seconds, terms, w); err != nil {
				return notes, err
			}
		}
		if !found {
			notes = append(notes, fmt.Sprintf("no %s*/%s pod in %s", src.PodPrefix, src.Container, src.Namespace))
		}
	}
	return notes, nil
}

func hasContainer(pod *corev1.Pod, name string) bool {
	for _, c := range pod.Spec.Containers {
		if c.Name == name {
			return true
		}
	}
	return false
}

func matchLog(ctx context.Context, k kubernetes.Interface, pod *corev1.Pod, container string, seconds int64, terms []string, w io.Writer) error {
	opts := &corev1.PodLogOptions{Container: container}
	if seconds > 0 {
		opts.SinceSeconds = &seconds
	}
	stream, err := k.CoreV1().Pods(pod.Namespace).GetLogs(pod.Name, opts).Stream(ctx)
	if err != nil {
		_, werr := fmt.Fprintf(w, "# %s/%s: %v\n", pod.Name, container, err)
		return werr
	}
	defer func() { _ = stream.Close() }()
	return filterLines(stream, pod.Name+"/"+container, terms, w)
}

// filterLines copies the lines of r that contain any term to w, prefixed.
// With no terms every line is copied. A line too long to scan ends the copy
// with a comment line, not an error.
func filterLines(r io.Reader, prefix string, terms []string, w io.Writer) error {
	var writeErr error
	err := scanLines(r, func(line string) error {
		if len(terms) > 0 {
			matched := false
			for _, t := range terms {
				if strings.Contains(line, t) {
					matched = true
					break
				}
			}
			if !matched {
				return nil
			}
		}
		_, writeErr = fmt.Fprintf(w, "%s: %s\n", prefix, line)
		return writeErr
	})
	if writeErr != nil {
		return writeErr
	}
	if err != nil {
		_, werr := fmt.Fprintf(w, "# %s: %v\n", prefix, err)
		return werr
	}
	return nil
}
