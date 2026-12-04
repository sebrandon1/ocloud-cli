package ocloud

import (
	"context"
	"fmt"
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

// Disk is one storage device from HardwareData.
type Disk struct {
	Name       string `json:"name" yaml:"name"`
	ByPath     string `json:"byPath,omitempty" yaml:"byPath,omitempty"`
	SizeGiB    int64  `json:"sizeGiB" yaml:"sizeGiB"`
	Rotational bool   `json:"rotational" yaml:"rotational"`
	Model      string `json:"model,omitempty" yaml:"model,omitempty"`
}

// NIC is one network interface from HardwareData.
type NIC struct {
	Name string `json:"name" yaml:"name"`
	MAC  string `json:"mac" yaml:"mac"`
	IP   string `json:"ip,omitempty" yaml:"ip,omitempty"`
}

// HardwareSummary is the inspection result that matters when writing a
// ClusterTemplate: it is what rootDeviceHints and boot NICs are chosen from.
type HardwareSummary struct {
	CPUModel   string `json:"cpuModel,omitempty" yaml:"cpuModel,omitempty"`
	CPUThreads int64  `json:"cpuThreads" yaml:"cpuThreads"`
	RAMGiB     int64  `json:"ramGiB" yaml:"ramGiB"`
	Disks      []Disk `json:"disks,omitempty" yaml:"disks,omitempty"`
	NICs       []NIC  `json:"nics,omitempty" yaml:"nics,omitempty"`
}

const gib = 1 << 30

// GetHardwareSummary reads the HardwareData that inspection wrote for a BMH.
func GetHardwareSummary(ctx context.Context, dyn dynamic.Interface, namespace, name string) (HardwareSummary, error) {
	u, err := dyn.Resource(kube.GVRHardwareData).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return HardwareSummary{}, fmt.Errorf("reading HardwareData %s/%s: %w", namespace, name, err)
	}
	return hardwareFrom(u), nil
}

func hardwareFrom(u *unstructured.Unstructured) HardwareSummary {
	hw, _, _ := unstructured.NestedMap(u.Object, "spec", "hardware")
	var s HardwareSummary
	s.CPUModel, _, _ = unstructured.NestedString(hw, "cpu", "model")
	s.CPUThreads, _, _ = unstructured.NestedInt64(hw, "cpu", "count")
	if mib, _, _ := unstructured.NestedInt64(hw, "ramMebibytes"); mib > 0 {
		s.RAMGiB = mib / 1024
	}

	storage, _, _ := unstructured.NestedSlice(hw, "storage")
	for _, raw := range storage {
		d, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		disk := Disk{}
		disk.Name, _, _ = unstructured.NestedString(d, "name")
		disk.Model, _, _ = unstructured.NestedString(d, "model")
		disk.Rotational, _, _ = unstructured.NestedBool(d, "rotational")
		if size, _, _ := unstructured.NestedInt64(d, "sizeBytes"); size > 0 {
			disk.SizeGiB = size / gib
		}
		disk.ByPath = byPath(d)
		s.Disks = append(s.Disks, disk)
	}
	sort.Slice(s.Disks, func(i, j int) bool { return s.Disks[i].Name < s.Disks[j].Name })

	nics, _, _ := unstructured.NestedSlice(hw, "nics")
	for _, raw := range nics {
		n, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		nic := NIC{}
		nic.Name, _, _ = unstructured.NestedString(n, "name")
		nic.MAC, _, _ = unstructured.NestedString(n, "mac")
		nic.IP, _, _ = unstructured.NestedString(n, "ip")
		s.NICs = append(s.NICs, nic)
	}
	sort.Slice(s.NICs, func(i, j int) bool { return s.NICs[i].Name < s.NICs[j].Name })
	return s
}

// byPath returns the stable /dev/disk/by-path name of a disk, which is what
// rootDeviceHints.deviceName should use; /dev/sdX names can change per boot.
func byPath(d map[string]any) string {
	if name, _, _ := unstructured.NestedString(d, "name"); strings.HasPrefix(name, "/dev/disk/by-path/") {
		return name
	}
	alternates, _, _ := unstructured.NestedStringSlice(d, "alternateNames")
	for _, a := range alternates {
		if strings.HasPrefix(a, "/dev/disk/by-path/") {
			return a
		}
	}
	return ""
}
