package ocloud

import (
	"context"
	"errors"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func TestUpsert(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil)
	obj := hwProfileObj("p1")

	if res, err := Upsert(ctx, c.Dyn, kube.GVRHardwareProfile, obj, UpsertOptions{DryRun: true}); err != nil || res.Action != ActionWouldCreate {
		t.Errorf("dry create = %+v, %v", res, err)
	}
	if res, err := Upsert(ctx, c.Dyn, kube.GVRHardwareProfile, obj, UpsertOptions{}); err != nil || res.Action != ActionCreated {
		t.Errorf("create = %+v, %v", res, err)
	}
	if res, err := Upsert(ctx, c.Dyn, kube.GVRHardwareProfile, hwProfileObj("p1"), UpsertOptions{}); err != nil || res.Action != ActionUnchanged {
		t.Errorf("unchanged = %+v, %v", res, err)
	}
	changed := hwProfileObj("p1")
	_ = unstructured.SetNestedField(changed.Object, "7.21", "spec", "bmcFirmware", "version")
	if res, err := Upsert(ctx, c.Dyn, kube.GVRHardwareProfile, changed, UpsertOptions{DryRun: true}); err != nil || res.Action != ActionWouldUpdate {
		t.Errorf("dry update = %+v, %v", res, err)
	}
	if res, err := Upsert(ctx, c.Dyn, kube.GVRHardwareProfile, changed, UpsertOptions{}); err != nil || res.Action != ActionUpdated {
		t.Errorf("update = %+v, %v", res, err)
	}
}

func TestUpsertCustomSame(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil, hwProfileObj("p1"))
	// Same can refuse a change, which is how immutable objects protect
	// themselves.
	bad := UpsertOptions{Same: func(_, _ *unstructured.Unstructured) (bool, error) { return false, errors.New("immutable") }}
	if _, err := Upsert(ctx, c.Dyn, kube.GVRHardwareProfile, hwProfileObj("p1"), bad); err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Errorf("refusal = %v", err)
	}
	if res, err := Upsert(ctx, c.Dyn, kube.GVRHardwareProfile, hwProfileObj("p1"),
		UpsertOptions{Same: func(_, _ *unstructured.Unstructured) (bool, error) { return true, nil }}); err != nil || res.Action != ActionUnchanged {
		t.Errorf("same = %+v, %v", res, err)
	}
}

func TestUpsertErrors(t *testing.T) {
	ctx := context.Background()
	obj := hwProfileObj("p1")

	deny := kubetest.Clients(nil)
	d := deny.Dyn.(*dynfake.FakeDynamicClient)
	d.PrependReactor("create", "hardwareprofiles", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewBadRequest("no")
	})
	if _, err := Upsert(ctx, deny.Dyn, kube.GVRHardwareProfile, obj, UpsertOptions{}); err == nil {
		t.Error("create error: expected an error")
	}

	readErr := kubetest.Clients(nil)
	d2 := readErr.Dyn.(*dynfake.FakeDynamicClient)
	d2.PrependReactor("get", "hardwareprofiles", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "hardwareprofiles"}, "", nil)
	})
	if _, err := Upsert(ctx, readErr.Dyn, kube.GVRHardwareProfile, obj, UpsertOptions{}); err == nil {
		t.Error("read error: expected an error")
	}

	updateErr := kubetest.Clients(nil, hwProfileObj("p1"))
	d3 := updateErr.Dyn.(*dynfake.FakeDynamicClient)
	d3.PrependReactor("update", "hardwareprofiles", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewBadRequest("no")
	})
	changed := hwProfileObj("p1")
	_ = unstructured.SetNestedField(changed.Object, "9", "spec", "bmcFirmware", "version")
	if _, err := Upsert(ctx, updateErr.Dyn, kube.GVRHardwareProfile, changed, UpsertOptions{}); err == nil {
		t.Error("update error: expected an error")
	}
}
