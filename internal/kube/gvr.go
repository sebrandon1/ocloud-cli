package kube

import (
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// GroupVersionResources for the objects ocloud reads.
var (
	GVRCSV                   = schema.GroupVersionResource{Group: "operators.coreos.com", Version: "v1alpha1", Resource: "clusterserviceversions"}
	GVRSubscription          = schema.GroupVersionResource{Group: "operators.coreos.com", Version: "v1alpha1", Resource: "subscriptions"}
	GVROperatorGroup         = schema.GroupVersionResource{Group: "operators.coreos.com", Version: "v1", Resource: "operatorgroups"}
	GVRInventory             = schema.GroupVersionResource{Group: "ocloud.openshift.io", Version: "v1alpha1", Resource: "inventories"}
	GVRLocation              = schema.GroupVersionResource{Group: "ocloud.openshift.io", Version: "v1alpha1", Resource: "locations"}
	GVROCloudSite            = schema.GroupVersionResource{Group: "ocloud.openshift.io", Version: "v1alpha1", Resource: "ocloudsites"}
	GVRResourcePool          = schema.GroupVersionResource{Group: "ocloud.openshift.io", Version: "v1alpha1", Resource: "resourcepools"}
	GVRBareMetalHost         = schema.GroupVersionResource{Group: "metal3.io", Version: "v1alpha1", Resource: "baremetalhosts"}
	GVRHardwareData          = schema.GroupVersionResource{Group: "metal3.io", Version: "v1alpha1", Resource: "hardwaredata"}
	GVRClusterInstance       = schema.GroupVersionResource{Group: "siteconfig.open-cluster-management.io", Version: "v1alpha1", Resource: "clusterinstances"}
	GVRClusterTemplate       = schema.GroupVersionResource{Group: "clcm.openshift.io", Version: "v1alpha1", Resource: "clustertemplates"}
	GVRClusterImageSet       = schema.GroupVersionResource{Group: "hive.openshift.io", Version: "v1", Resource: "clusterimagesets"}
	GVRProvisioningRequest   = schema.GroupVersionResource{Group: "clcm.openshift.io", Version: "v1alpha1", Resource: "provisioningrequests"}
	GVRNodeAllocationRequest = schema.GroupVersionResource{Group: "clcm.openshift.io", Version: "v1alpha1", Resource: "nodeallocationrequests"}
	GVRAllocatedNode         = schema.GroupVersionResource{Group: "clcm.openshift.io", Version: "v1alpha1", Resource: "allocatednodes"}
	GVRAgentClusterInstall   = schema.GroupVersionResource{Group: "extensions.hive.openshift.io", Version: "v1beta1", Resource: "agentclusterinstalls"}
	GVRAgent                 = schema.GroupVersionResource{Group: "agent-install.openshift.io", Version: "v1beta1", Resource: "agents"}
	GVRManagedCluster        = schema.GroupVersionResource{Group: "cluster.open-cluster-management.io", Version: "v1", Resource: "managedclusters"}
	GVRPolicy                = schema.GroupVersionResource{Group: "policy.open-cluster-management.io", Version: "v1", Resource: "policies"}
	GVRSecret                = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	GVRApplication           = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
	GVRRoute                 = schema.GroupVersionResource{Group: "route.openshift.io", Version: "v1", Resource: "routes"}
	GVRMultiClusterHub       = schema.GroupVersionResource{Group: "operator.open-cluster-management.io", Version: "v1", Resource: "multiclusterhubs"}
	GVRMultiClusterEngine    = schema.GroupVersionResource{Group: "multicluster.openshift.io", Version: "v1", Resource: "multiclusterengines"}
	GVRProvisioningConfig    = schema.GroupVersionResource{Group: "metal3.io", Version: "v1alpha1", Resource: "provisionings"}
	GVRMCO                   = schema.GroupVersionResource{Group: "observability.open-cluster-management.io", Version: "v1beta2", Resource: "multiclusterobservabilities"}
	GVRHardwareProfile       = schema.GroupVersionResource{Group: "clcm.openshift.io", Version: "v1alpha1", Resource: "hardwareprofiles"}
	GVRFirmwareCatalog       = schema.GroupVersionResource{Group: "clcm.openshift.io", Version: "v1alpha1", Resource: "firmwarecatalogs"}
	GVRMachineConfig         = schema.GroupVersionResource{Group: "machineconfiguration.openshift.io", Version: "v1", Resource: "machineconfigs"}
	GVRMachineConfigPool     = schema.GroupVersionResource{Group: "machineconfiguration.openshift.io", Version: "v1", Resource: "machineconfigpools"}
	GVRPods                  = schema.GroupVersionResource{Version: "v1", Resource: "pods"}
	GVRClusterVersion        = schema.GroupVersionResource{Group: "config.openshift.io", Version: "v1", Resource: "clusterversions"}
	GVRIngressConfig         = schema.GroupVersionResource{Group: "config.openshift.io", Version: "v1", Resource: "ingresses"}
	GVRKeycloak              = schema.GroupVersionResource{Group: "k8s.keycloak.org", Version: "v2alpha1", Resource: "keycloaks"}
	GVRKeycloakRealmImport   = schema.GroupVersionResource{Group: "k8s.keycloak.org", Version: "v2alpha1", Resource: "keycloakrealmimports"}
)

// ListKinds maps every GVR to its list kind so the fake dynamic client can
// serve lists in tests.
func ListKinds() map[schema.GroupVersionResource]string {
	return map[schema.GroupVersionResource]string{
		GVRCSV:                   "ClusterServiceVersionList",
		GVRCRD:                   "CustomResourceDefinitionList",
		GVRClusterRole:           "ClusterRoleList",
		GVRClusterRoleBinding:    "ClusterRoleBindingList",
		GVRRole:                  "RoleList",
		GVRRoleBinding:           "RoleBindingList",
		GVRServiceAccount:        "ServiceAccountList",
		GVRService:               "ServiceList",
		GVRConfigMap:             "ConfigMapList",
		GVRDeployment:            "DeploymentList",
		GVRServiceMonitor:        "ServiceMonitorList",
		GVRPrometheusRule:        "PrometheusRuleList",
		GVRSubscription:          "SubscriptionList",
		GVROperatorGroup:         "OperatorGroupList",
		GVRInventory:             "InventoryList",
		GVRLocation:              "LocationList",
		GVROCloudSite:            "OCloudSiteList",
		GVRResourcePool:          "ResourcePoolList",
		GVRBareMetalHost:         "BareMetalHostList",
		GVRHardwareData:          "HardwareDataList",
		GVRClusterInstance:       "ClusterInstanceList",
		GVRClusterTemplate:       "ClusterTemplateList",
		GVRClusterImageSet:       "ClusterImageSetList",
		GVRProvisioningRequest:   "ProvisioningRequestList",
		GVRNodeAllocationRequest: "NodeAllocationRequestList",
		GVRAllocatedNode:         "AllocatedNodeList",
		GVRAgentClusterInstall:   "AgentClusterInstallList",
		GVRAgent:                 "AgentList",
		GVRManagedCluster:        "ManagedClusterList",
		GVRPolicy:                "PolicyList",
		GVRSecret:                "SecretList",
		GVRApplication:           "ApplicationList",
		GVRRoute:                 "RouteList",
		GVRProvisioningConfig:    "ProvisioningList",
		GVRMCO:                   "MultiClusterObservabilityList",
		GVRMultiClusterHub:       "MultiClusterHubList",
		GVRMultiClusterEngine:    "MultiClusterEngineList",
		GVRHardwareProfile:       "HardwareProfileList",
		GVRFirmwareCatalog:       "FirmwareCatalogList",
		GVRMachineConfig:         "MachineConfigList",
		GVRMachineConfigPool:     "MachineConfigPoolList",
		GVRPods:                  "PodList",
		GVRClusterVersion:        "ClusterVersionList",
		GVRIngressConfig:         "IngressList",
		GVRKeycloak:              "KeycloakList",
		GVRKeycloakRealmImport:   "KeycloakRealmImportList",
	}
}

// GVRCRD is the CustomResourceDefinition resource dev-deploy applies.
var GVRCRD = schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}

// Resources dev-deploy applies beside the CSV.
var (
	GVRClusterRole        = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"}
	GVRClusterRoleBinding = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterrolebindings"}
	GVRRole               = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "roles"}
	GVRRoleBinding        = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "rolebindings"}
	GVRServiceAccount     = schema.GroupVersionResource{Version: "v1", Resource: "serviceaccounts"}
	GVRService            = schema.GroupVersionResource{Version: "v1", Resource: "services"}
	GVRConfigMap          = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	GVRDeployment         = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	GVRServiceMonitor     = schema.GroupVersionResource{Group: "monitoring.coreos.com", Version: "v1", Resource: "servicemonitors"}
	GVRPrometheusRule     = schema.GroupVersionResource{Group: "monitoring.coreos.com", Version: "v1", Resource: "prometheusrules"}
)
