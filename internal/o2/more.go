package o2

import (
	"context"
	"encoding/json"
	"net/url"
)

// API roots beside the inventory.
const (
	ClusterPrefix      = "/O2ims_infrastructureCluster/v1"
	ProvisioningPrefix = "/O2ims_infrastructureProvisioning/v1"
	MonitoringRoot     = "/O2ims_infrastructureMonitoring"
)

// AlarmsPrefix is the monitoring API root for a release: alarms v1 on 4.22,
// v2 on 5.1.
func AlarmsPrefix(version string) string {
	if version == "" {
		version = "v1"
	}
	return MonitoringRoot + "/" + version
}

// NodeClusterType describes a kind of cluster.
type NodeClusterType struct {
	NodeClusterTypeID string `json:"nodeClusterTypeId" yaml:"nodeClusterTypeId"`
	Name              string `json:"name,omitempty" yaml:"name,omitempty"`
	Description       string `json:"description,omitempty" yaml:"description,omitempty"`
}

// NodeCluster is a cluster O-Cloud Manager manages.
type NodeCluster struct {
	NodeClusterID      string   `json:"nodeClusterId" yaml:"nodeClusterId"`
	Name               string   `json:"name,omitempty" yaml:"name,omitempty"`
	NodeClusterTypeID  string   `json:"nodeClusterTypeId,omitempty" yaml:"nodeClusterTypeId,omitempty"`
	ClusterResourceIDs []string `json:"clusterResourceIds,omitempty" yaml:"clusterResourceIds,omitempty"`
	// ClusterResourceGroups exists only in the 5.x cluster API.
	ClusterResourceGroups []string       `json:"clusterResourceGroups,omitempty" yaml:"clusterResourceGroups,omitempty"`
	Extensions            map[string]any `json:"extensions,omitempty" yaml:"extensions,omitempty"`
}

// ClusterResource is one resource of the cluster service.
type ClusterResource struct {
	ClusterResourceID     string         `json:"clusterResourceId" yaml:"clusterResourceId"`
	ClusterResourceTypeID string         `json:"clusterResourceTypeId,omitempty" yaml:"clusterResourceTypeId,omitempty"`
	Description           string         `json:"description,omitempty" yaml:"description,omitempty"`
	Elements              map[string]any `json:"elements,omitempty" yaml:"elements,omitempty"`
}

// ProvisioningRequest is a request seen through the O2 API. The API nests
// the request fields under provisioningRequestData; the flat fields below
// are filled from it, and from a flat object for older shapes.
type ProvisioningRequest struct {
	ProvisioningRequestID string         `json:"provisioningRequestId" yaml:"provisioningRequestId"`
	Name                  string         `json:"name,omitempty" yaml:"name,omitempty"`
	Description           string         `json:"description,omitempty" yaml:"description,omitempty"`
	TemplateName          string         `json:"templateName,omitempty" yaml:"templateName,omitempty"`
	TemplateVersion       string         `json:"templateVersion,omitempty" yaml:"templateVersion,omitempty"`
	TemplateParameters    map[string]any `json:"templateParameters,omitempty" yaml:"templateParameters,omitempty"`
	NodeClusterID         string         `json:"nodeClusterId,omitempty" yaml:"nodeClusterId,omitempty"`
	ResourceIDs           []string       `json:"infrastructureResourceIds,omitempty" yaml:"infrastructureResourceIds,omitempty"`
	UpdateTime            string         `json:"updateTime,omitempty" yaml:"updateTime,omitempty"`
	Message               string         `json:"message,omitempty" yaml:"message,omitempty"`
}

// UnmarshalJSON reads either the nested API shape or a flat object.
func (p *ProvisioningRequest) UnmarshalJSON(b []byte) error {
	type flat ProvisioningRequest
	var top flat
	if err := json.Unmarshal(b, &top); err != nil {
		return err
	}
	var nested struct {
		Data struct {
			ProvisioningRequestID string         `json:"provisioningRequestId"`
			Name                  string         `json:"name"`
			Description           string         `json:"description"`
			TemplateName          string         `json:"templateName"`
			TemplateVersion       string         `json:"templateVersion"`
			TemplateParameters    map[string]any `json:"templateParameters"`
		} `json:"provisioningRequestData"`
		Resources struct {
			InfrastructureResourceIDs []string `json:"infrastructureResourceIds"`
			NodeClusterID             string   `json:"nodeClusterId"`
		} `json:"provisionedResourceSet"`
		Status struct {
			UpdateTime string `json:"updateTime"`
			Message    string `json:"message"`
		} `json:"status"`
	}
	if err := json.Unmarshal(b, &nested); err != nil {
		return err
	}
	*p = ProvisioningRequest(top)
	if nested.Data.ProvisioningRequestID != "" {
		p.ProvisioningRequestID = nested.Data.ProvisioningRequestID
		p.Name = nested.Data.Name
		p.Description = nested.Data.Description
		p.TemplateName = nested.Data.TemplateName
		p.TemplateVersion = nested.Data.TemplateVersion
		p.TemplateParameters = nested.Data.TemplateParameters
	}
	p.NodeClusterID = nested.Resources.NodeClusterID
	p.ResourceIDs = nested.Resources.InfrastructureResourceIDs
	if nested.Status.UpdateTime != "" {
		p.UpdateTime = nested.Status.UpdateTime
		p.Message = nested.Status.Message
	}
	return nil
}

// AlarmEventRecord is one alarm.
type AlarmEventRecord struct {
	AlarmEventRecordID    string         `json:"alarmEventRecordId" yaml:"alarmEventRecordId"`
	AlarmDefinitionID     string         `json:"alarmDefinitionId,omitempty" yaml:"alarmDefinitionId,omitempty"`
	ResourceID            string         `json:"resourceID,omitempty" yaml:"resourceID,omitempty"`
	ResourceTypeID        string         `json:"resourceTypeID,omitempty" yaml:"resourceTypeID,omitempty"`
	AlarmRaisedTime       string         `json:"alarmRaisedTime,omitempty" yaml:"alarmRaisedTime,omitempty"`
	AlarmChangedTime      string         `json:"alarmChangedTime,omitempty" yaml:"alarmChangedTime,omitempty"`
	AlarmClearedTime      string         `json:"alarmClearedTime,omitempty" yaml:"alarmClearedTime,omitempty"`
	AlarmAcknowledged     bool           `json:"alarmAcknowledged,omitempty" yaml:"alarmAcknowledged,omitempty"`
	AlarmAcknowledgedTime string         `json:"alarmAcknowledgedTime,omitempty" yaml:"alarmAcknowledgedTime,omitempty"`
	ProbableCauseID       string         `json:"probableCauseID,omitempty" yaml:"probableCauseID,omitempty"`
	PerceivedSeverity     string         `json:"perceivedSeverity,omitempty" yaml:"perceivedSeverity,omitempty"`
	ObjectClass           string         `json:"objectClass,omitempty" yaml:"objectClass,omitempty"`
	Extensions            map[string]any `json:"extensions,omitempty" yaml:"extensions,omitempty"`
}

// UnmarshalJSON accepts both monitoring API spellings. v1 (4.22) names the
// alarm's subject resourceID/resourceTypeID and its probable cause
// probableCauseID, with alarmAcknowledgedTime; v2 (5.x) calls the subject
// objectId/objectTypeId (objectClass names its kind) and spells the rest
// alarmDefinitionId, probableCauseId and alarmAcknowledgeTime. An alarm's
// object is the resource it is about, so the object fields fill the resource
// fields.
func (a *AlarmEventRecord) UnmarshalJSON(b []byte) error {
	type flat AlarmEventRecord
	var v struct {
		flat
		ProbableCauseID      string `json:"probableCauseId"`
		AlarmDefinitionID    string `json:"alarmDefinitionID"`
		ObjectID             string `json:"objectId"`
		ObjectTypeID         string `json:"objectTypeId"`
		AlarmAcknowledgeTime string `json:"alarmAcknowledgeTime"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	*a = AlarmEventRecord(v.flat)
	if a.ResourceID == "" {
		a.ResourceID = v.ObjectID
	}
	if a.ResourceTypeID == "" {
		a.ResourceTypeID = v.ObjectTypeID
	}
	if a.ProbableCauseID == "" {
		a.ProbableCauseID = v.ProbableCauseID
	}
	if a.AlarmDefinitionID == "" {
		a.AlarmDefinitionID = v.AlarmDefinitionID
	}
	if a.AlarmAcknowledgedTime == "" {
		a.AlarmAcknowledgedTime = v.AlarmAcknowledgeTime
	}
	return nil
}

// Subscription is an inventory or cluster subscription.
type Subscription struct {
	SubscriptionID   string   `json:"subscriptionId" yaml:"subscriptionId"`
	ConsumerEndpoint string   `json:"consumerSubscriptionId,omitempty" yaml:"consumerSubscriptionId,omitempty"`
	Callback         string   `json:"callback,omitempty" yaml:"callback,omitempty"`
	EventTypes       []string `json:"eventTypes,omitempty" yaml:"eventTypes,omitempty"`
}

// NodeClusterTypes lists the cluster types.
func (c *Client) NodeClusterTypes(ctx context.Context) ([]NodeClusterType, error) {
	var out []NodeClusterType
	err := c.getList(ctx, ClusterPrefix+"/nodeClusterTypes", "nodeClusterTypes", &out)
	return out, err
}

// NodeClusters lists the clusters.
func (c *Client) NodeClusters(ctx context.Context) ([]NodeCluster, error) {
	var out []NodeCluster
	err := c.getList(ctx, ClusterPrefix+"/nodeClusters", "nodeClusters", &out)
	return out, err
}

// ClusterResourceType is one resource type of the cluster service.
type ClusterResourceType struct {
	ClusterResourceTypeID string `json:"clusterResourceTypeId" yaml:"clusterResourceTypeId"`
	Name                  string `json:"name,omitempty" yaml:"name,omitempty"`
	Description           string `json:"description,omitempty" yaml:"description,omitempty"`
}

// ClusterResourceTypes lists the cluster service's resource types.
func (c *Client) ClusterResourceTypes(ctx context.Context) ([]ClusterResourceType, error) {
	var out []ClusterResourceType
	err := c.getList(ctx, ClusterPrefix+"/clusterResourceTypes", "clusterResourceTypes", &out)
	return out, err
}

// ClusterResources lists the cluster service's resources.
func (c *Client) ClusterResources(ctx context.Context) ([]ClusterResource, error) {
	var out []ClusterResource
	err := c.getList(ctx, ClusterPrefix+"/clusterResources", "clusterResources", &out)
	return out, err
}

// ProvisioningRequests lists the O2 provisioning requests.
func (c *Client) ProvisioningRequests(ctx context.Context) ([]ProvisioningRequest, error) {
	var out []ProvisioningRequest
	err := c.getList(ctx, ProvisioningPrefix+"/provisioningRequests", "provisioningRequests", &out)
	return out, err
}

// ProvisioningRequest reads one request.
func (c *Client) ProvisioningRequest(ctx context.Context, id string) (*ProvisioningRequest, error) {
	var out ProvisioningRequest
	if err := c.get(ctx, ProvisioningPrefix+"/provisioningRequests/"+url.PathEscape(id), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Alarms lists alarms from the monitoring API of the given version.
func (c *Client) Alarms(ctx context.Context, version string) ([]AlarmEventRecord, error) {
	var out []AlarmEventRecord
	err := c.getList(ctx, AlarmsPrefix(version)+"/alarms", "alarms", &out)
	return out, err
}

// Subscriptions lists the inventory subscriptions.
func (c *Client) Subscriptions(ctx context.Context) ([]Subscription, error) {
	var out []Subscription
	err := c.getList(ctx, InventoryPrefix+"/subscriptions", "subscriptions", &out)
	return out, err
}

// ArtifactsPrefix is the artifacts API root.
const ArtifactsPrefix = "/O2ims_infrastructureArtifacts/v1"

// ManagedInfrastructureTemplate is a template the artifacts API serves.
type ManagedInfrastructureTemplate struct {
	ArtifactResourceID string         `json:"artifactResourceId" yaml:"artifactResourceId"`
	Name               string         `json:"name,omitempty" yaml:"name,omitempty"`
	Description        string         `json:"description,omitempty" yaml:"description,omitempty"`
	ParameterSchema    map[string]any `json:"parameterSchema,omitempty" yaml:"parameterSchema,omitempty"`
	Extensions         map[string]any `json:"extensions,omitempty" yaml:"extensions,omitempty"`
}

// ID is the artifact resource id; it exists for commands that predate the
// field's name.
func (m ManagedInfrastructureTemplate) ID() string { return m.ArtifactResourceID }

// ManagedInfrastructureTemplates lists the templates.
func (c *Client) ManagedInfrastructureTemplates(ctx context.Context) ([]ManagedInfrastructureTemplate, error) {
	var out []ManagedInfrastructureTemplate
	err := c.getList(ctx, ArtifactsPrefix+"/managedInfrastructureTemplates", "managedInfrastructureTemplates", &out)
	return out, err
}

// TemplateDefaults returns one template's defaults document.
func (c *Client) TemplateDefaults(ctx context.Context, id string) (map[string]any, error) {
	var out map[string]any
	path := ArtifactsPrefix + "/managedInfrastructureTemplates/" + url.PathEscape(id) + "/defaults"
	if err := c.get(ctx, path, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// CreateSubscription creates an inventory subscription.
func (c *Client) CreateSubscription(ctx context.Context, sub Subscription) (*Subscription, error) {
	var out Subscription
	if err := c.request(ctx, "POST", InventoryPrefix+"/subscriptions", sub, "application/json", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteSubscription removes an inventory subscription.
func (c *Client) DeleteSubscription(ctx context.Context, id string) error {
	return c.request(ctx, "DELETE", InventoryPrefix+"/subscriptions/"+url.PathEscape(id), nil, "", nil)
}

// MergePatchMediaType is what the O2 API accepts for PATCH.
const MergePatchMediaType = "application/merge-patch+json"

// AcknowledgeAlarm sets alarmAcknowledged on one alarm.
func (c *Client) AcknowledgeAlarm(ctx context.Context, version, id string) error {
	path := AlarmsPrefix(version) + "/alarms/" + url.PathEscape(id)
	body := map[string]any{"alarmAcknowledged": true}
	return c.request(ctx, "PATCH", path, body, MergePatchMediaType, nil)
}

// AlarmServiceConfiguration reads the alarm service configuration.
func (c *Client) AlarmServiceConfiguration(ctx context.Context, version string) (map[string]any, error) {
	var out map[string]any
	if err := c.get(ctx, AlarmsPrefix(version)+"/alarmServiceConfiguration", &out); err != nil {
		return nil, err
	}
	return out, nil
}

// PatchAlarmServiceConfiguration merge-patches the service configuration.
func (c *Client) PatchAlarmServiceConfiguration(ctx context.Context, version string, patch map[string]any) error {
	path := AlarmsPrefix(version) + "/alarmServiceConfiguration"
	return c.request(ctx, "PATCH", path, patch, MergePatchMediaType, nil)
}
