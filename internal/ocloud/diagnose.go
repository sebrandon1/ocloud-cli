package ocloud

import (
	"bytes"
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/o2"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

// DiagnoseSchema is the versioned document shape emitted by `ocloud diagnose`.
const DiagnoseSchema = "ocloud.diagnose/v1"

// TimelineSchema is the versioned document shape emitted by
// `ocloud provision timeline`.
const TimelineSchema = "ocloud.timeline/v1"

// CollectionError records a diagnostic input that could not be read. It is
// data, not a command failure: the remaining evidence is still evaluated.
type CollectionError struct {
	Source  string `json:"source" yaml:"source"`
	Object  string `json:"object,omitempty" yaml:"object,omitempty"`
	Message string `json:"message" yaml:"message"`
}

// Evidence is one normalized observation used by the signature engine.
type Evidence struct {
	Source     string            `json:"source" yaml:"source"`
	Object     string            `json:"object,omitempty" yaml:"object,omitempty"`
	Fields     map[string]string `json:"fields,omitempty" yaml:"fields,omitempty"`
	ObservedAt *time.Time        `json:"observedAt,omitempty" yaml:"observedAt,omitempty"`
	Raw        string            `json:"raw" yaml:"raw"`
}

// Finding is one ranked root-cause result.
type Finding struct {
	ID         string     `json:"id" yaml:"id"`
	Severity   string     `json:"severity" yaml:"severity"`
	Confidence string     `json:"confidence" yaml:"confidence"`
	Terminal   bool       `json:"terminal" yaml:"terminal"`
	Cause      string     `json:"cause" yaml:"cause"`
	Evidence   []Evidence `json:"evidence" yaml:"evidence"`
	NextStep   string     `json:"nextStep" yaml:"nextStep"`
	KCS        string     `json:"kcs,omitempty" yaml:"kcs,omitempty"`
	Verify     string     `json:"verify,omitempty" yaml:"verify,omitempty"`
}

// TimelineEntry is one point in the merged condition/Event/alarm stream.
type TimelineEntry struct {
	Time    time.Time `json:"time" yaml:"time"`
	Offset  string    `json:"offset" yaml:"offset"`
	Source  string    `json:"source" yaml:"source"`
	Object  string    `json:"object,omitempty" yaml:"object,omitempty"`
	Reason  string    `json:"reason,omitempty" yaml:"reason,omitempty"`
	Message string    `json:"message" yaml:"message"`
}

// Diagnosis is the complete `ocloud diagnose` result.
type Diagnosis struct {
	Schema           string            `json:"schema" yaml:"schema"`
	Cluster          string            `json:"cluster,omitempty" yaml:"cluster,omitempty"`
	UUID             string            `json:"uuid" yaml:"uuid"`
	Findings         []Finding         `json:"findings" yaml:"findings"`
	CollectionErrors []CollectionError `json:"collectionErrors,omitempty" yaml:"collectionErrors,omitempty"`
	Timeline         []TimelineEntry   `json:"timeline,omitempty" yaml:"timeline,omitempty"`
}

// TimelineResult is the `ocloud provision timeline` result.
type TimelineResult struct {
	Schema           string            `json:"schema" yaml:"schema"`
	Cluster          string            `json:"cluster,omitempty" yaml:"cluster,omitempty"`
	UUID             string            `json:"uuid" yaml:"uuid"`
	Entries          []TimelineEntry   `json:"entries" yaml:"entries"`
	CollectionErrors []CollectionError `json:"collectionErrors,omitempty" yaml:"collectionErrors,omitempty"`
}

// AlarmLister is the O2 monitoring surface diagnose needs.
type AlarmLister interface {
	Alarms(ctx context.Context, version string) ([]o2.AlarmEventRecord, error)
}

// DiagnoseOptions configures evidence collection. Alarms may be nil; AlarmErr
// records why they were unavailable without failing the diagnosis.
type DiagnoseOptions struct {
	Profile         version.Profile
	Since           time.Duration
	IncludeTimeline bool
	NoLogs          bool
	Now             time.Time
	Alarms          AlarmLister
	AlarmVersion    string
	AlarmErr        error
}

// ResolveProvisionTarget accepts a ProvisioningRequest name/UUID or a cluster
// name. An exact request name wins; a cluster name must be unambiguous.
func ResolveProvisionTarget(ctx context.Context, dyn dynamic.Interface, target string) (string, error) {
	list, err := dyn.Resource(kube.GVRProvisioningRequest).List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", fmt.Errorf("listing ProvisioningRequests: %w", err)
	}
	if target == "" {
		if len(list.Items) != 1 {
			return "", fmt.Errorf("the hub has %d ProvisioningRequests; name one (see `ocloud provision list`)", len(list.Items))
		}
		return list.Items[0].GetName(), nil
	}
	var clusterMatches []string
	for i := range list.Items {
		pr := &list.Items[i]
		if pr.GetName() == target {
			return pr.GetName(), nil
		}
		if str(pr, "spec", "name") == target {
			clusterMatches = append(clusterMatches, pr.GetName())
		}
	}
	switch len(clusterMatches) {
	case 1:
		return clusterMatches[0], nil
	case 0:
		return "", fmt.Errorf("no ProvisioningRequest or cluster named %q", target)
	default:
		return "", fmt.Errorf("cluster %q has %d ProvisioningRequests; use a UUID", target, len(clusterMatches))
	}
}

// Diagnose collects the request's dependency chain, Events, BMH/policy state,
// bounded logs and O2 alarms, then evaluates the curated signatures.
func Diagnose(ctx context.Context, c *kube.Clients, target string, opts DiagnoseOptions) (*Diagnosis, error) {
	if c == nil || c.Dyn == nil {
		return nil, fmt.Errorf("no Kubernetes client")
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	id, err := ResolveProvisionTarget(ctx, c.Dyn, target)
	if err != nil {
		return nil, err
	}
	status, err := GetProvisionStatus(ctx, c.Dyn, id, opts.Profile)
	if err != nil {
		return nil, err
	}
	d := &Diagnosis{Schema: DiagnoseSchema, Cluster: status.Cluster, UUID: status.UUID}
	for _, warning := range status.Warnings {
		d.CollectionErrors = append(d.CollectionErrors, CollectionError{Source: "status", Message: warning})
	}

	evidence := evidenceFromStatus(status)
	evidence = append(evidence, evidenceFromRawStatus(status)...)

	bmhEvidence, bmhErrors := collectBMHEvidence(ctx, c, status)
	evidence = append(evidence, bmhEvidence...)
	d.CollectionErrors = append(d.CollectionErrors, bmhErrors...)

	policyEvidence, policyErrors := collectPolicyEvidence(ctx, c, status)
	evidence = append(evidence, policyEvidence...)
	d.CollectionErrors = append(d.CollectionErrors, policyErrors...)

	eventEvidence, eventErrors := collectEventEvidence(ctx, c, status, opts.Since, now)
	evidence = append(evidence, eventEvidence...)
	d.CollectionErrors = append(d.CollectionErrors, eventErrors...)

	if !opts.NoLogs {
		logEvidence, logErrors := collectLogEvidence(ctx, c, status, opts.Since, now)
		evidence = append(evidence, logEvidence...)
		d.CollectionErrors = append(d.CollectionErrors, logErrors...)
	}

	if opts.AlarmErr != nil {
		d.CollectionErrors = append(d.CollectionErrors, CollectionError{Source: "alarms", Message: opts.AlarmErr.Error()})
	} else if opts.Alarms != nil {
		alarmEvidence, alarmErrors := collectAlarmEvidence(ctx, opts.Alarms, opts.AlarmVersion, status, opts.Since, now)
		evidence = append(evidence, alarmEvidence...)
		d.CollectionErrors = append(d.CollectionErrors, alarmErrors...)
	}

	sortEvidence(evidence)
	signatures, err := LoadSignatures()
	if err != nil {
		return nil, err
	}
	d.Findings = matchSignatures(evidence, signatures, now)
	if opts.IncludeTimeline {
		d.Timeline = buildTimeline(evidence, opts.Since, now)
	}
	return d, nil
}

// Timeline collects the same evidence and returns only the ordered stream.
func Timeline(ctx context.Context, c *kube.Clients, target string, opts DiagnoseOptions) (*TimelineResult, error) {
	opts.IncludeTimeline = true
	d, err := Diagnose(ctx, c, target, opts)
	if err != nil {
		return nil, err
	}
	return &TimelineResult{
		Schema:           TimelineSchema,
		Cluster:          d.Cluster,
		UUID:             d.UUID,
		Entries:          d.Timeline,
		CollectionErrors: d.CollectionErrors,
	}, nil
}

func evidenceFromStatus(s *ProvisionStatus) []Evidence {
	object := "ProvisioningRequest/" + s.UUID
	out := []Evidence{{
		Source: "request",
		Object: object,
		Fields: map[string]string{
			"uuid":         s.UUID,
			"cluster":      s.Cluster,
			"phase":        string(s.Phase),
			"details":      s.Details,
			"templateName": s.Template,
		},
		ObservedAt: timePtr(parseTime(s.Updated)),
		Raw:        fmt.Sprintf("ProvisioningRequest/%s phase=%s: %s", s.UUID, s.Phase, s.Details),
	}}
	for _, c := range s.Conditions {
		out = append(out, conditionEvidence("requestCondition", object, c))
	}
	for _, n := range s.Nodes {
		out = append(out, Evidence{
			Source: "node",
			Object: "AllocatedNode/" + n.Name,
			Fields: map[string]string{
				"name": n.Name, "group": n.Group, "bmh": n.BMH, "hostname": n.Hostname,
				"phase": n.Phase, "provisioned": n.Provisioned, "message": n.Message,
			},
			Raw: fmt.Sprintf("AllocatedNode/%s phase=%s provisioned=%s: %s", n.Name, n.Phase, n.Provisioned, n.Message),
		})
	}
	for _, c := range s.NodeAllocation {
		out = append(out, conditionEvidence("nodeAllocationCondition", "NodeAllocationRequest/"+s.UUID, c))
	}
	for _, c := range s.ClusterInstance {
		out = append(out, conditionEvidence("clusterInstanceCondition", "ClusterInstance/"+s.Cluster+"/"+s.Cluster, c))
	}
	if s.Install != nil {
		out = append(out, Evidence{
			Source: "install",
			Object: "AgentClusterInstall/" + s.Cluster + "/" + s.Cluster,
			Fields: map[string]string{
				"state": s.Install.State, "stateInfo": s.Install.StateInfo,
				"percent": fmt.Sprintf("%d", s.Install.Percent),
			},
			Raw: fmt.Sprintf("AgentClusterInstall/%s state=%s: %s (%d%%)", s.Cluster, s.Install.State, s.Install.StateInfo, s.Install.Percent),
		})
	}
	for _, a := range s.Agents {
		out = append(out, Evidence{
			Source: "agent",
			Object: "Agent/" + a.Name,
			Fields: map[string]string{
				"name": a.Name, "hostname": a.Hostname, "state": a.State, "stage": a.Stage,
			},
			Raw: fmt.Sprintf("Agent/%s state=%s stage=%s", a.Name, a.State, a.Stage),
		})
	}
	if mc := s.ManagedCluster; mc != nil {
		out = append(out, Evidence{
			Source: "managedCluster",
			Object: "ManagedCluster/" + s.Cluster,
			Fields: map[string]string{
				"name": s.Cluster, "available": mc.Available, "joined": mc.Joined,
				"importSucceeded": mc.ImportSucceeded, "importReason": mc.ImportReason,
				"importMessage": mc.ImportMessage, "guidance": mc.Guidance,
				"templateId": mc.TemplateID, "importFailed": fmt.Sprintf("%t", mc.ImportFailed()),
			},
			ObservedAt: timePtr(rawConditionTime(s.raw, conditionMCImport)),
			Raw:        fmt.Sprintf("ManagedCluster/%s available=%s joined=%s import=%s: %s", s.Cluster, mc.Available, mc.Joined, mc.ImportSucceeded, mc.ImportMessage),
		})
	}
	return out
}

func evidenceFromRawStatus(s *ProvisionStatus) []Evidence {
	if s.raw == nil {
		return nil
	}
	var out []Evidence
	if aci := s.raw.agentClusterInstall; aci != nil {
		for _, c := range conditionsOf(aci) {
			out = append(out, conditionEvidence("installCondition", "AgentClusterInstall/"+aci.GetNamespace()+"/"+aci.GetName(), c))
		}
	}
	if mc := s.raw.managedCluster; mc != nil {
		for _, c := range conditionsOf(mc) {
			out = append(out, conditionEvidence("managedClusterCondition", "ManagedCluster/"+mc.GetName(), c))
		}
	}
	return out
}

func conditionEvidence(source, object string, c Condition) Evidence {
	return Evidence{
		Source: source,
		Object: object,
		Fields: map[string]string{
			"type": c.Type, "status": c.Status, "reason": c.Reason, "message": c.Message,
		},
		ObservedAt: timePtr(c.ObservedAt),
		Raw:        fmt.Sprintf("%s %s=%s %s: %s", object, c.Type, c.Status, c.Reason, c.Message),
	}
}

func rawConditionTime(raw *provisionRaw, conditionType string) time.Time {
	if raw == nil || raw.managedCluster == nil {
		return time.Time{}
	}
	if c := findCondition(raw.managedCluster, conditionType); c != nil {
		ts, _ := c["lastTransitionTime"].(string)
		return parseTime(ts)
	}
	return time.Time{}
}

func collectBMHEvidence(ctx context.Context, c *kube.Clients, status *ProvisionStatus) ([]Evidence, []CollectionError) {
	var out []Evidence
	var errs []CollectionError
	for _, node := range status.Nodes {
		if node.BMH == "" {
			continue
		}
		namespace, name := splitNamespacedName(node.BMH, status.Cluster)
		bmh, err := c.Dyn.Resource(kube.GVRBareMetalHost).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			errs = append(errs, CollectionError{Source: "baremetalhost", Object: node.BMH, Message: err.Error()})
			continue
		}
		state := str(bmh, "status", "provisioning", "state")
		errorMessage := str(bmh, "status", "errorMessage")
		online, _, _ := unstructured.NestedBool(bmh.Object, "spec", "online")
		poweredOn, _, _ := unstructured.NestedBool(bmh.Object, "status", "poweredOn")
		operational := str(bmh, "status", "operationalStatus")
		consumer := str(bmh, "spec", "consumerRef", "name")
		hwProfile := str(bmh, "spec", "hardwareProfile")
		provisionStart := str(bmh, "status", "operationHistory", "provision", "start")
		inspectStart := str(bmh, "status", "operationHistory", "inspect", "start")
		observed := bmhObservedTime(bmh, state)
		object := "BareMetalHost/" + namespace + "/" + name
		out = append(out, Evidence{
			Source: "bmh",
			Object: object,
			Fields: map[string]string{
				"name": name, "namespace": namespace, "state": state,
				"online": fmt.Sprintf("%t", online), "poweredOn": fmt.Sprintf("%t", poweredOn),
				"operationalStatus": operational, "errorMessage": errorMessage,
				"consumer": consumer, "hardwareProfile": hwProfile,
				"provisionStartedAt": provisionStart, "inspectStartedAt": inspectStart,
			},
			ObservedAt: timePtr(observed),
			Raw:        fmt.Sprintf("%s state=%s operational=%s: %s", object, state, operational, errorMessage),
		})
		for _, condition := range conditionsOf(bmh) {
			out = append(out, conditionEvidence("bmhCondition", object, condition))
		}
	}
	return out, errs
}

func bmhObservedTime(bmh *unstructured.Unstructured, state string) time.Time {
	var candidate string
	switch state {
	case "provisioning":
		candidate = str(bmh, "status", "operationHistory", "provision", "start")
	case "inspecting":
		candidate = str(bmh, "status", "operationHistory", "inspect", "start")
	}
	if t := parseTime(candidate); !t.IsZero() {
		return t
	}
	var latest time.Time
	for _, c := range conditionsOf(bmh) {
		if c.ObservedAt.After(latest) {
			latest = c.ObservedAt
		}
	}
	return latest
}

func collectPolicyEvidence(ctx context.Context, c *kube.Clients, status *ProvisionStatus) ([]Evidence, []CollectionError) {
	if status.Cluster == "" {
		return nil, nil
	}
	list, err := c.Dyn.Resource(kube.GVRPolicy).Namespace(status.Cluster).List(ctx, metav1.ListOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, []CollectionError{{Source: "policies", Object: status.Cluster, Message: err.Error()}}
	}
	var out []Evidence
	for i := range list.Items {
		policy := &list.Items[i]
		compliant := str(policy, "status", "compliant")
		message := ""
		statuses, _, _ := unstructured.NestedSlice(policy.Object, "status", "status")
		for _, raw := range statuses {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			clusterName, _ := m["clustername"].(string)
			clusterNS, _ := m["clusternamespace"].(string)
			if clusterName != status.Cluster && clusterNS != status.Cluster {
				continue
			}
			if value, _ := m["compliant"].(string); value != "" {
				compliant = value
			}
			message, _ = m["message"].(string)
		}
		if compliant == "" {
			continue
		}
		disabled, _, _ := unstructured.NestedBool(policy.Object, "spec", "disabled")
		object := "Policy/" + policy.GetNamespace() + "/" + policy.GetName()
		out = append(out, Evidence{
			Source: "policy",
			Object: object,
			Fields: map[string]string{
				"name": policy.GetName(), "namespace": policy.GetNamespace(),
				"compliant": compliant, "disabled": fmt.Sprintf("%t", disabled),
				"cluster": status.Cluster, "message": message,
			},
			Raw: fmt.Sprintf("%s compliant=%s: %s", object, compliant, message),
		})
	}
	return out, nil
}

func collectEventEvidence(ctx context.Context, c *kube.Clients, status *ProvisionStatus, since time.Duration, now time.Time) ([]Evidence, []CollectionError) {
	if c.Kube == nil {
		return nil, nil
	}
	list, err := c.Kube.CoreV1().Events(metav1.NamespaceAll).List(ctx, metav1.ListOptions{Limit: 1000})
	if err != nil {
		return nil, []CollectionError{{Source: "events", Message: err.Error()}}
	}
	terms := LogTerms(status)
	cutoff := now.Add(-since)
	var out []Evidence
	for i := range list.Items {
		event := &list.Items[i]
		ts := eventTime(event)
		if since > 0 && !ts.IsZero() && ts.Before(cutoff) {
			continue
		}
		if !eventRelevant(event, status, terms) {
			continue
		}
		object := event.InvolvedObject.Kind + "/" + event.InvolvedObject.Name
		if event.InvolvedObject.Namespace != "" {
			object = event.InvolvedObject.Kind + "/" + event.InvolvedObject.Namespace + "/" + event.InvolvedObject.Name
		}
		out = append(out, Evidence{
			Source: "event",
			Object: object,
			Fields: map[string]string{
				"reason": event.Reason, "message": event.Message, "type": event.Type,
				"object": event.InvolvedObject.Name, "kind": event.InvolvedObject.Kind,
				"namespace": event.InvolvedObject.Namespace, "name": event.Name,
				"component": event.Source.Component,
			},
			ObservedAt: timePtr(ts),
			Raw:        fmt.Sprintf("%s %s %s: %s", event.Type, object, event.Reason, event.Message),
		})
	}
	return out, nil
}

func eventTime(event *corev1.Event) time.Time {
	for _, t := range []time.Time{
		event.LastTimestamp.Time,
		event.EventTime.Time,
		event.FirstTimestamp.Time,
		event.CreationTimestamp.Time,
	} {
		if !t.IsZero() {
			return t
		}
	}
	return time.Time{}
}

func eventRelevant(event *corev1.Event, status *ProvisionStatus, terms []string) bool {
	name := event.InvolvedObject.Name
	for _, term := range terms {
		if term == "" {
			continue
		}
		if name == term || strings.Contains(event.Message, term) {
			return true
		}
	}
	switch event.InvolvedObject.Kind {
	case "ProvisioningRequest", "NodeAllocationRequest", "AllocatedNode", "ClusterInstance",
		"AgentClusterInstall", "Agent", "BareMetalHost", "ManagedCluster", "Policy":
		return event.InvolvedObject.Namespace == status.Cluster ||
			event.InvolvedObject.Namespace == "oran-o2ims" ||
			event.InvolvedObject.Namespace == "openshift-machine-api"
	}
	return false
}

func collectLogEvidence(ctx context.Context, c *kube.Clients, status *ProvisionStatus, since time.Duration, now time.Time) ([]Evidence, []CollectionError) {
	if c.Kube == nil {
		return nil, nil
	}
	namespace := OCMNamespace(ctx, c.Dyn)
	if namespace == "" {
		namespace = "oran-o2ims"
	}
	writer := &cappedWriter{max: 256 << 10}
	notes, err := CollectLogs(ctx, c.Kube, ProvisionLogSources(namespace), LogTerms(status), since, writer)
	var errs []CollectionError
	if err != nil {
		errs = append(errs, CollectionError{Source: "logs", Message: err.Error()})
	}
	for _, note := range notes {
		errs = append(errs, CollectionError{Source: "logs", Message: note})
	}
	if writer.truncated {
		errs = append(errs, CollectionError{Source: "logs", Message: "log evidence truncated at 256 KiB"})
	}
	return parseLogEvidence(writer.String(), now), errs
}

func parseLogEvidence(text string, now time.Time) []Evidence {
	var out []Evidence
	for _, line := range strings.Split(text, "\n") {
		if line == "" {
			continue
		}
		source, message, _ := strings.Cut(line, ": ")
		out = append(out, Evidence{
			Source:     "log",
			Object:     "Pod/" + source,
			Fields:     map[string]string{"source": source, "line": message},
			ObservedAt: timePtr(now),
			Raw:        line,
		})
	}
	return out
}

func collectAlarmEvidence(ctx context.Context, lister AlarmLister, alarmVersion string, status *ProvisionStatus, since time.Duration, now time.Time) ([]Evidence, []CollectionError) {
	if alarmVersion == "" {
		alarmVersion = "v1"
	}
	alarms, err := lister.Alarms(ctx, alarmVersion)
	if err != nil {
		return nil, []CollectionError{{Source: "alarms", Message: err.Error()}}
	}
	ids := alarmCorrelationIDs(status)
	cutoff := now.Add(-since)
	var out []Evidence
	for _, alarm := range alarms {
		ts := parseTime(alarm.AlarmChangedTime)
		if ts.IsZero() {
			ts = parseTime(alarm.AlarmRaisedTime)
		}
		if since > 0 && !ts.IsZero() && ts.Before(cutoff) {
			continue
		}
		if !alarmRelevant(alarm, status, ids) {
			continue
		}
		text := alarmText(alarm)
		out = append(out, Evidence{
			Source: "alarm",
			Object: "Alarm/" + alarm.AlarmEventRecordID,
			Fields: map[string]string{
				"alarmType": alarm.AlarmDefinitionID, "severity": alarm.PerceivedSeverity,
				"text": text, "resourceId": alarm.ResourceID,
				"resourceTypeId": alarm.ResourceTypeID, "probableCause": alarm.ProbableCauseID,
				"objectClass":  alarm.ObjectClass,
				"acknowledged": fmt.Sprintf("%t", alarm.AlarmAcknowledged),
			},
			ObservedAt: timePtr(ts),
			Raw:        fmt.Sprintf("alarm %s severity=%s resource=%s: %s", alarm.AlarmEventRecordID, alarm.PerceivedSeverity, alarm.ResourceID, text),
		})
	}
	return out, nil
}

func alarmCorrelationIDs(status *ProvisionStatus) map[string]bool {
	ids := map[string]bool{
		status.UUID: true, status.Cluster: true, status.NodeClusterID: true,
	}
	for _, node := range status.Nodes {
		ids[node.Name] = true
		ids[node.Hostname] = true
		if _, name := splitNamespacedName(node.BMH, ""); name != "" {
			ids[name] = true
		}
	}
	for _, agent := range status.Agents {
		ids[agent.Name] = true
	}
	delete(ids, "")
	return ids
}

func alarmRelevant(alarm o2.AlarmEventRecord, status *ProvisionStatus, ids map[string]bool) bool {
	if ids[alarm.ResourceID] || ids[alarm.ResourceTypeID] {
		return true
	}
	for _, value := range alarm.Extensions {
		if text, ok := value.(string); ok {
			if status.Cluster != "" && strings.Contains(text, status.Cluster) ||
				status.UUID != "" && strings.Contains(text, status.UUID) {
				return true
			}
		}
	}
	return false
}

func alarmText(alarm o2.AlarmEventRecord) string {
	for _, key := range []string{"message", "alarmMessage", "description", "text", "summary", "probableCause"} {
		if value, ok := alarm.Extensions[key].(string); ok && value != "" {
			return value
		}
	}
	switch {
	case alarm.ProbableCauseID != "":
		return alarm.ProbableCauseID
	case alarm.AlarmDefinitionID != "":
		return alarm.AlarmDefinitionID
	default:
		return alarm.AlarmEventRecordID
	}
}

func buildTimeline(evidence []Evidence, since time.Duration, now time.Time) []TimelineEntry {
	cutoff := now.Add(-since)
	seen := map[string]bool{}
	var entries []TimelineEntry
	for _, ev := range evidence {
		if ev.ObservedAt == nil || ev.ObservedAt.IsZero() || !timelineSource(ev.Source) {
			continue
		}
		if since > 0 && ev.ObservedAt.Before(cutoff) {
			continue
		}
		message := ev.Raw
		if message == "" {
			message = ev.Fields["message"]
		}
		entry := TimelineEntry{
			Time:    *ev.ObservedAt,
			Offset:  formatOffset(now.Sub(*ev.ObservedAt)),
			Source:  ev.Source,
			Object:  ev.Object,
			Reason:  ev.Fields["reason"],
			Message: truncate(message, 500),
		}
		key := entry.Time.Format(time.RFC3339Nano) + "\x00" + entry.Source + "\x00" + entry.Object + "\x00" + entry.Message
		if seen[key] {
			continue
		}
		seen[key] = true
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool {
		if !entries[i].Time.Equal(entries[j].Time) {
			return entries[i].Time.Before(entries[j].Time)
		}
		if entries[i].Source != entries[j].Source {
			return entries[i].Source < entries[j].Source
		}
		if entries[i].Object != entries[j].Object {
			return entries[i].Object < entries[j].Object
		}
		return entries[i].Message < entries[j].Message
	})
	return entries
}

func timelineSource(source string) bool {
	switch source {
	case "request", "requestCondition", "nodeAllocationCondition", "clusterInstanceCondition",
		"installCondition", "managedClusterCondition", "bmhCondition", "event", "alarm":
		return true
	}
	return false
}

func formatOffset(d time.Duration) string {
	sign := "-"
	if d < 0 {
		sign = "+"
		d = -d
	}
	d = d.Round(time.Second)
	if d == 0 {
		return "0s"
	}
	return sign + d.String()
}

func sortEvidence(evidence []Evidence) {
	sort.SliceStable(evidence, func(i, j int) bool {
		a, b := evidence[i], evidence[j]
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		if a.Object != b.Object {
			return a.Object < b.Object
		}
		return a.Raw < b.Raw
	})
}

func splitNamespacedName(ref, defaultNamespace string) (string, string) {
	if namespace, name, ok := strings.Cut(ref, "/"); ok {
		return namespace, name
	}
	return defaultNamespace, ref
}

func parseTime(value string) time.Time {
	if value == "" {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339, value)
	return t
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func truncate(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return s[:limit] + "..."
}

type cappedWriter struct {
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	if w.max <= 0 {
		return len(p), nil
	}
	remaining := w.max - w.buf.Len()
	if remaining <= 0 {
		w.truncated = true
		return len(p), nil
	}
	if len(p) > remaining {
		_, _ = w.buf.Write(p[:remaining])
		w.truncated = true
		return len(p), nil
	}
	_, _ = w.buf.Write(p)
	return len(p), nil
}

func (w *cappedWriter) String() string {
	return w.buf.String()
}
