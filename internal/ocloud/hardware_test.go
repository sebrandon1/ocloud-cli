package ocloud

import (
	"context"
	"testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func fakeHardwareData() map[string]any {
	return map[string]any{"spec": map[string]any{"hardware": map[string]any{
		"cpu":          map[string]any{"model": "Example CPU", "count": int64(64)},
		"ramMebibytes": int64(196608),
		"storage": []any{
			map[string]any{
				"name": "/dev/sdb", "sizeBytes": int64(480 << 30), "rotational": false, "model": "SSD",
				"alternateNames": []any{"/dev/disk/by-id/wwn-0x1", "/dev/disk/by-path/pci-0000:18:00.0-scsi-0:2:1:0"},
			},
			map[string]any{"name": "/dev/disk/by-path/pci-0000:18:00.0-scsi-0:2:0:0", "sizeBytes": int64(1 << 40), "rotational": true},
			map[string]any{"name": "/dev/sdc", "alternateNames": []any{"/dev/disk/by-id/wwn-0x2"}},
			"ignored",
		},
		"nics": []any{
			map[string]any{"name": "eno2", "mac": "02:00:00:00:00:02"},
			map[string]any{"name": "eno1", "mac": "02:00:00:00:00:01", "ip": "192.0.2.10"},
			"ignored",
		},
	}}}
}

func TestGetHardwareSummary(t *testing.T) {
	c := kubetest.Clients(nil, kubetest.Obj("metal3.io/v1alpha1", "HardwareData", "example-pool", "example-server-1", fakeHardwareData()))
	hw, err := GetHardwareSummary(context.Background(), c.Dyn, "example-pool", "example-server-1")
	if err != nil {
		t.Fatal(err)
	}
	if hw.CPUModel != "Example CPU" || hw.CPUThreads != 64 || hw.RAMGiB != 192 {
		t.Errorf("cpu/ram = %+v", hw)
	}
	if len(hw.Disks) != 3 || len(hw.NICs) != 2 {
		t.Fatalf("disks=%v nics=%v", hw.Disks, hw.NICs)
	}
	// Sorted by name: the by-path disk sorts before /dev/sdb.
	if hw.Disks[0].ByPath != hw.Disks[0].Name || hw.Disks[0].SizeGiB != 1024 || !hw.Disks[0].Rotational {
		t.Errorf("disk 0 = %+v", hw.Disks[0])
	}
	if hw.Disks[1].ByPath != "/dev/disk/by-path/pci-0000:18:00.0-scsi-0:2:1:0" || hw.Disks[1].SizeGiB != 480 {
		t.Errorf("disk 1 = %+v", hw.Disks[1])
	}
	// No by-path name and no size reported: both stay empty.
	if hw.Disks[2].Name != "/dev/sdc" || hw.Disks[2].ByPath != "" || hw.Disks[2].SizeGiB != 0 {
		t.Errorf("disk 2 = %+v", hw.Disks[2])
	}
	if hw.NICs[0].Name != "eno1" || hw.NICs[0].IP != "192.0.2.10" {
		t.Errorf("nics = %+v", hw.NICs)
	}
}

func TestGetHardwareSummaryMissing(t *testing.T) {
	c := kubetest.Clients(nil)
	if _, err := GetHardwareSummary(context.Background(), c.Dyn, "example-pool", "absent"); err == nil {
		t.Error("expected an error")
	}
}
