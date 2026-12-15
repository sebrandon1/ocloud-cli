// Package ocloud reads O-Cloud Manager state from a hub cluster.
package ocloud

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Component is one OLM-managed piece of the O-Cloud stack.
type Component struct {
	Name      string `json:"name" yaml:"name"`
	Namespace string `json:"namespace" yaml:"namespace"`
	Version   string `json:"version,omitempty" yaml:"version,omitempty"`
	Phase     string `json:"phase,omitempty" yaml:"phase,omitempty"`
	Profile   string `json:"profile,omitempty" yaml:"profile,omitempty"`
	Found     bool   `json:"found" yaml:"found"`
}

// InventoryInfo summarises the O-Cloud Inventory custom resource.
type InventoryInfo struct {
	Name        string             `json:"name" yaml:"name"`
	Namespace   string             `json:"namespace" yaml:"namespace"`
	Ready       bool               `json:"ready" yaml:"ready"`
	Reason      string             `json:"reason,omitempty" yaml:"reason,omitempty"`
	IngressHost string             `json:"ingressHost,omitempty" yaml:"ingressHost,omitempty"`
	ClusterID   string             `json:"clusterID,omitempty" yaml:"clusterID,omitempty"`
	Conditions  []metav1.Condition `json:"conditions,omitempty" yaml:"conditions,omitempty"`
}

// PodInfo is one pod of the O-Cloud Manager operand deployment.
type PodInfo struct {
	Name      string `json:"name" yaml:"name"`
	Component string `json:"component,omitempty" yaml:"component,omitempty"`
	Phase     string `json:"phase" yaml:"phase"`
	Ready     bool   `json:"ready" yaml:"ready"`
	Restarts  int32  `json:"restarts" yaml:"restarts"`
	Node      string `json:"node,omitempty" yaml:"node,omitempty"`
	// Reason is why a pod that is not ready is not: a waiting reason such as
	// CrashLoopBackOff, else the container's last termination reason.
	Reason string `json:"reason,omitempty" yaml:"reason,omitempty"`
	// Message is the pod's last error-level log line, truncated.
	Message string `json:"message,omitempty" yaml:"message,omitempty"`
}

// HubInfo is the hub info report.
type HubInfo struct {
	Context       string         `json:"context" yaml:"context"`
	ServerVersion string         `json:"serverVersion" yaml:"serverVersion"`
	OCloudManager Component      `json:"oCloudManager" yaml:"oCloudManager"`
	ACM           Component      `json:"acm" yaml:"acm"`
	MCE           Component      `json:"mce" yaml:"mce"`
	Inventory     *InventoryInfo `json:"inventory,omitempty" yaml:"inventory,omitempty"`
	Spokes        []SpokeSummary `json:"spokes,omitempty" yaml:"spokes,omitempty"`
	Pods          []PodInfo      `json:"pods,omitempty" yaml:"pods,omitempty"`
	Warnings      []string       `json:"warnings,omitempty" yaml:"warnings,omitempty"`
}
