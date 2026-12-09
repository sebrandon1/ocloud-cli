// Package kubetest builds fake clusters for tests.
package kubetest

import (
	"fmt"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/version"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynfake "k8s.io/client-go/dynamic/fake"
	kfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
)

// Clients is a fake cluster: typed objects go to the typed client, the rest
// (OLM, O-Cloud API) to the dynamic client.
func Clients(typed []runtime.Object, dynamic ...runtime.Object) *kube.Clients {
	k := kfake.NewClientset(typed...)
	dc := k.Discovery()
	if fd, ok := dc.(*fakediscovery.FakeDiscovery); ok {
		fd.FakedServerVersion = &version.Info{GitVersion: "v1.35.9"}
	}
	return &kube.Clients{
		Config:    &rest.Config{Host: "https://example.test:6443"},
		Kube:      k,
		Dyn:       fakeDynamic(dynamic),
		Discovery: dc,
		Context:   "fake",
		Namespace: "default",
	}
}

// fakeDynamic seeds the fake dynamic client through the GVRs ocloud uses.
// The default seeding guesses the resource from the kind, which is wrong
// for irregular plurals such as HardwareData.
func fakeDynamic(objects []runtime.Object) *dynfake.FakeDynamicClient {
	listKinds := kube.ListKinds()
	byKind := make(map[string]schema.GroupVersionResource, len(listKinds))
	for gvr, listKind := range listKinds {
		byKind[strings.TrimSuffix(listKind, "List")] = gvr
	}
	client := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds)
	for _, obj := range objects {
		u, ok := obj.(*unstructured.Unstructured)
		gvr, known := byKind[obj.GetObjectKind().GroupVersionKind().Kind]
		if !ok || !known {
			panic(fmt.Sprintf("kubetest: no GVR for %T %s", obj, obj.GetObjectKind().GroupVersionKind()))
		}
		if err := client.Tracker().Create(gvr, u, u.GetNamespace()); err != nil {
			panic(fmt.Sprintf("kubetest: seeding %s %s: %v", gvr.Resource, u.GetName(), err))
		}
	}
	return client
}

// Obj builds an unstructured object. ns may be empty.
func Obj(apiVersion, kind, ns, name string, fields map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind}}
	for k, v := range fields {
		u.Object[k] = v
	}
	u.SetName(name)
	if ns != "" {
		u.SetNamespace(ns)
	}
	u.SetUID(types.UID(kind + "-" + ns + "-" + name))
	u.SetCreationTimestamp(metav1.Now())
	return u
}

// Ready is a status with the given Ready condition.
func Ready(status, reason, message string) map[string]any {
	return map[string]any{"conditions": []any{map[string]any{
		"type": "Ready", "status": status, "reason": reason, "message": message,
	}}}
}

// ServeOCloudGroups makes c's discovery advertise the O-Cloud Manager API
// groups, as a real hub does, and returns c.
func ServeOCloudGroups(c *kube.Clients) *kube.Clients {
	if fd, ok := c.Discovery.(*fakediscovery.FakeDiscovery); ok {
		fd.Resources = append(fd.Resources,
			&metav1.APIResourceList{GroupVersion: "ocloud.openshift.io/v1alpha1"},
			&metav1.APIResourceList{GroupVersion: "clcm.openshift.io/v1alpha1"})
	}
	return c
}
