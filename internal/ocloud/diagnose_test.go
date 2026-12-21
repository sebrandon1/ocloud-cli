package ocloud

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	kfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/o2"
)

type fakeAlarmLister struct {
	records []o2.AlarmEventRecord
	err     error
}

func (f fakeAlarmLister) Alarms(context.Context, string) ([]o2.AlarmEventRecord, error) {
	return f.records, f.err
}

func TestResolveProvisionTarget(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil, provisionedHub()...)
	for _, target := range []string{prUUID, "example", ""} {
		id, err := ResolveProvisionTarget(ctx, c.Dyn, target)
		if err != nil || id != prUUID {
			t.Errorf("target %q: id=%q err=%v", target, id, err)
		}
	}
	if _, err := ResolveProvisionTarget(ctx, c.Dyn, "missing"); err == nil {
		t.Error("missing target: expected an error")
	}

	other := provisioningRequest(otherUUID, PhaseFulfilled)
	c = kubetest.Clients(nil, append(provisionedHub(), other)...)
	if _, err := ResolveProvisionTarget(ctx, c.Dyn, "example"); err == nil || !strings.Contains(err.Error(), "use a UUID") {
		t.Errorf("ambiguous target: %v", err)
	}
	if _, err := ResolveProvisionTarget(ctx, kubetest.Clients(nil).Dyn, ""); err == nil {
		t.Error("empty hub: expected an error")
	}
}

func diagnoseFixture(now time.Time) (*kube.Clients, fakeAlarmLister) {
	objects := provisionedHub()
	bmh := kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "pool", "host-a", map[string]any{
		"spec": map[string]any{
			"online":      true,
			"consumerRef": map[string]any{"name": "node-a"},
		},
		"status": map[string]any{
			"provisioning": map[string]any{"state": "provisioning"},
			"operationHistory": map[string]any{
				"provision": map[string]any{"start": now.Add(-31 * time.Minute).Format(time.RFC3339)},
			},
			"conditions": []any{map[string]any{
				"type": "Ready", "status": "False", "reason": "Provisioning", "message": "provisioning",
				"lastTransitionTime": now.Add(-31 * time.Minute).Format(time.RFC3339),
			}},
		},
	})
	policy := kubetest.Obj("policy.open-cluster-management.io/v1", "Policy", "example", "policy-1", map[string]any{
		"spec": map[string]any{"disabled": false},
		"status": map[string]any{
			"compliant": "NonCompliant",
			"status": []any{map[string]any{
				"clustername": "example", "clusternamespace": "example",
				"compliant": "NonCompliant", "message": "missing configuration",
			}},
		},
	})
	event := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "event-1", Namespace: "example"},
		InvolvedObject: corev1.ObjectReference{Kind: "BareMetalHost", Namespace: "pool", Name: "host-a"},
		Reason:         "InspectionFailed",
		Message:        "inspection failed: timeout",
		Type:           "Warning",
		LastTimestamp:  metav1.NewTime(now.Add(-5 * time.Minute)),
	}
	clients := kubetest.Clients([]runtime.Object{event}, append(objects, bmh, policy)...)
	alarms := fakeAlarmLister{records: []o2.AlarmEventRecord{{
		AlarmEventRecordID: "alarm-1",
		ResourceID:         "nc-1",
		PerceivedSeverity:  "CRITICAL",
		AlarmRaisedTime:    now.Add(-10 * time.Minute).Format(time.RFC3339),
		Extensions:         map[string]any{"message": "NodeCluster degraded"},
	}}}
	return clients, alarms
}

func findingIDs(findings []Finding) []string {
	ids := make([]string, 0, len(findings))
	for _, f := range findings {
		ids = append(ids, f.ID)
	}
	return ids
}

func hasFinding(findings []Finding, id string) bool {
	for _, f := range findings {
		if f.ID == id {
			return true
		}
	}
	return false
}

func TestDiagnoseFindsBMHPolicyAndAlarm(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clients, alarms := diagnoseFixture(now)
	result, err := Diagnose(context.Background(), clients, "example", DiagnoseOptions{
		Profile: p422, Since: 24 * time.Hour, NoLogs: true, Now: now,
		Alarms: alarms, AlarmVersion: "v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"BMH_PROVISIONING_STALLED", "BMH_INSPECTION_FAILED", "ACM_POLICY_NONCOMPLIANT", "O2_CRITICAL_ALARM"} {
		if !hasFinding(result.Findings, id) {
			t.Errorf("missing %s; got %v", id, findingIDs(result.Findings))
		}
	}
	if !result.HasTerminalBlocker() {
		t.Error("expected a terminal blocker")
	}
	if len(result.CollectionErrors) != 0 {
		t.Errorf("collection errors = %+v", result.CollectionErrors)
	}
}

func TestDiagnoseNoFindings(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clients := kubetest.Clients(nil, provisionedHub()...)
	result, err := Diagnose(context.Background(), clients, prUUID, DiagnoseOptions{
		Profile: p422, Since: 24 * time.Hour, NoLogs: true, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Findings) != 0 {
		t.Errorf("findings = %v", findingIDs(result.Findings))
	}
	if result.HasTerminalBlocker() {
		t.Error("healthy request has a terminal blocker")
	}
}

func TestDiagnoseCollectionErrorsAreData(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clients := kubetest.Clients(nil, provisionedHub()...)
	result, err := Diagnose(context.Background(), clients, prUUID, DiagnoseOptions{
		Profile: p422, Since: 24 * time.Hour, NoLogs: true, Now: now,
		Alarms: fakeAlarmLister{err: errors.New("no O2 token")}, AlarmVersion: "v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, collectionErr := range result.CollectionErrors {
		if collectionErr.Source == "alarms" && strings.Contains(collectionErr.Message, "no O2 token") {
			found = true
		}
	}
	if !found {
		t.Errorf("collection errors = %+v", result.CollectionErrors)
	}
}

func TestTimelineOrdersEvidence(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	objects := provisionedHub()
	pr := objects[0].(*unstructured.Unstructured)
	status := pr.Object["status"].(map[string]any)
	conditions := status["conditions"].([]any)
	for i := range conditions {
		condition, ok := conditions[i].(map[string]any)
		if !ok {
			continue
		}
		condition["lastTransitionTime"] = now.Add(-time.Duration(20-i) * time.Minute).Format(time.RFC3339)
	}
	bmh := kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "pool", "host-a", map[string]any{
		"status": map[string]any{
			"provisioning": map[string]any{"state": "provisioning"},
			"conditions": []any{map[string]any{
				"type": "Ready", "status": "False", "reason": "Provisioning",
				"lastTransitionTime": now.Add(-15 * time.Minute).Format(time.RFC3339),
			}},
		},
	})
	event := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "event-1", Namespace: "example"},
		InvolvedObject: corev1.ObjectReference{Kind: "BareMetalHost", Namespace: "pool", Name: "host-a"},
		Reason:         "ProvisioningStarted",
		Message:        "provisioning started",
		Type:           "Normal",
		LastTimestamp:  metav1.NewTime(now.Add(-5 * time.Minute)),
	}
	clients := kubetest.Clients([]runtime.Object{event}, append(objects, bmh)...)
	result, err := Timeline(context.Background(), clients, prUUID, DiagnoseOptions{
		Profile: p422, Since: 24 * time.Hour, NoLogs: true, Now: now,
		Alarms: fakeAlarmLister{records: []o2.AlarmEventRecord{{
			AlarmEventRecordID: "alarm-1", ResourceID: "nc-1", PerceivedSeverity: "CRITICAL",
			AlarmRaisedTime: now.Add(-10 * time.Minute).Format(time.RFC3339),
		}}}, AlarmVersion: "v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Schema != TimelineSchema {
		t.Errorf("schema = %q", result.Schema)
	}
	if len(result.Entries) < 4 {
		t.Fatalf("entries = %d: %+v", len(result.Entries), result.Entries)
	}
	for i := 1; i < len(result.Entries); i++ {
		if result.Entries[i].Time.Before(result.Entries[i-1].Time) {
			t.Fatalf("timeline out of order: %+v", result.Entries)
		}
	}
	if result.Entries[0].Offset == "" {
		t.Error("missing relative offset")
	}
}

func TestDiagnoseRejectsMissingClient(t *testing.T) {
	if _, err := Diagnose(context.Background(), nil, prUUID, DiagnoseOptions{}); err == nil {
		t.Error("expected an error")
	}
	if _, err := Timeline(context.Background(), nil, prUUID, DiagnoseOptions{}); err == nil {
		t.Error("timeline: expected an error")
	}
}

func TestEvidenceFromRawEdges(t *testing.T) {
	if got := evidenceFromRawStatus(&ProvisionStatus{}); got != nil {
		t.Errorf("nil raw = %+v", got)
	}
	aci := kubetest.Obj("extensions.hive.openshift.io/v1beta1", "AgentClusterInstall", "example", "example", map[string]any{
		"status": map[string]any{"conditions": []any{map[string]any{
			"type": "Completed", "status": "False", "reason": "Installing",
			"lastTransitionTime": time.Now().Format(time.RFC3339),
		}}},
	})
	evidence := evidenceFromRawStatus(&ProvisionStatus{raw: &provisionRaw{agentClusterInstall: aci}})
	if len(evidence) != 1 || evidence[0].Source != "installCondition" {
		t.Errorf("ACI evidence = %+v", evidence)
	}

	mc := kubetest.Obj("cluster.open-cluster-management.io/v1", "ManagedCluster", "", "example", map[string]any{
		"status": map[string]any{"conditions": []any{map[string]any{
			"type": conditionMCImport, "status": "False",
			"lastTransitionTime": time.Now().Format(time.RFC3339),
		}}},
	})
	if got := rawConditionTime(&provisionRaw{managedCluster: mc}, conditionMCImport); got.IsZero() {
		t.Error("raw condition time was not read")
	}
	if got := rawConditionTime(nil, conditionMCImport); !got.IsZero() {
		t.Error("nil raw returned a time")
	}
	if got := rawConditionTime(&provisionRaw{managedCluster: mc}, "Missing"); !got.IsZero() {
		t.Error("missing condition returned a time")
	}
}

func TestCollectLogAndAlarmEdges(t *testing.T) {
	if evidence, errs := collectLogEvidence(context.Background(), &kube.Clients{}, &ProvisionStatus{}, time.Hour, time.Now()); evidence != nil || errs != nil {
		t.Errorf("nil kube client: %+v %+v", evidence, errs)
	}
	w := &cappedWriter{max: 5}
	if n, err := w.Write([]byte("abc")); n != 3 || err != nil || w.String() != "abc" || w.truncated {
		t.Errorf("small write = %d, %v, %q, %v", n, err, w.String(), w.truncated)
	}

	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	status := &ProvisionStatus{ProvisionSummary: ProvisionSummary{UUID: "uuid-1", Cluster: "cluster-a"}}
	lister := fakeAlarmLister{records: []o2.AlarmEventRecord{
		{AlarmEventRecordID: "old", ResourceID: "uuid-1", AlarmRaisedTime: now.Add(-2 * time.Hour).Format(time.RFC3339)},
		{AlarmEventRecordID: "other", ResourceID: "other", AlarmRaisedTime: now.Format(time.RFC3339)},
		{AlarmEventRecordID: "match", ResourceID: "uuid-1", PerceivedSeverity: "CRITICAL", AlarmRaisedTime: now.Format(time.RFC3339)},
	}}
	evidence, errs := collectAlarmEvidence(context.Background(), lister, "", status, time.Hour, now)
	if len(errs) != 0 || len(evidence) != 1 || evidence[0].Object != "Alarm/match" {
		t.Errorf("alarm evidence = %+v, errs = %+v", evidence, errs)
	}
	if _, errs := collectAlarmEvidence(context.Background(), fakeAlarmLister{err: errors.New("no alarms")}, "v1", status, time.Hour, now); len(errs) != 1 {
		t.Errorf("alarm error = %+v", errs)
	}
}

func TestDiagnoseCollectsLogsByDefault(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clients := kubetest.Clients(nil, provisionedHub()...)
	result, err := Diagnose(context.Background(), clients, prUUID, DiagnoseOptions{
		Profile: p422, Since: time.Hour, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, collectionErr := range result.CollectionErrors {
		if collectionErr.Source == "logs" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected log collection notes, got %+v", result.CollectionErrors)
	}
}

func TestCappedWriterAndLogParsing(t *testing.T) {
	w := &cappedWriter{max: 5}
	n, err := w.Write([]byte("abcdef"))
	if n != 6 || err != nil || w.String() != "abcde" || !w.truncated {
		t.Errorf("write = %d, %v, %q, truncated=%v", n, err, w.String(), w.truncated)
	}
	n, err = w.Write([]byte("z"))
	if n != 1 || err != nil || w.String() != "abcde" {
		t.Errorf("second write = %d, %v, %q", n, err, w.String())
	}
	unlimited := &cappedWriter{}
	if n, err := unlimited.Write([]byte("abc")); n != 3 || err != nil || unlimited.String() != "" {
		t.Errorf("unlimited = %d, %v, %q", n, err, unlimited.String())
	}

	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	evidence := parseLogEvidence("pod-a/manager: first line\npod-b/server: second line\n", now)
	if len(evidence) != 2 || evidence[0].Fields["source"] != "pod-a/manager" || evidence[1].Fields["line"] != "second line" {
		t.Errorf("evidence = %+v", evidence)
	}
	if evidence[0].ObservedAt == nil {
		t.Error("log evidence has no timestamp")
	}
}

func TestEventRelevanceAndTime(t *testing.T) {
	status := &ProvisionStatus{ProvisionSummary: ProvisionSummary{Cluster: "example"}}
	terms := []string{"", "host-a", "cluster-a"}
	cases := []struct {
		name  string
		event *corev1.Event
		want  bool
	}{
		{"object name", &corev1.Event{InvolvedObject: corev1.ObjectReference{Kind: "BareMetalHost", Name: "host-a", Namespace: "pool"}}, true},
		{"message term", &corev1.Event{InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "p"}, Message: "cluster-a failed"}, true},
		{"relevant kind and namespace", &corev1.Event{InvolvedObject: corev1.ObjectReference{Kind: "BareMetalHost", Name: "other", Namespace: "example"}}, true},
		{"unrelated", &corev1.Event{InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "p", Namespace: "kube-system"}}, false},
	}
	for _, tc := range cases {
		if got := eventRelevant(tc.event, status, terms); got != tc.want {
			t.Errorf("%s = %v", tc.name, got)
		}
	}

	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	event := &corev1.Event{}
	if !eventTime(event).IsZero() {
		t.Error("empty event has a timestamp")
	}
	event.CreationTimestamp = metav1.NewTime(now)
	if !eventTime(event).Equal(now) {
		t.Error("creation timestamp not used")
	}
	event.FirstTimestamp = metav1.NewTime(now.Add(time.Minute))
	if !eventTime(event).Equal(now.Add(time.Minute)) {
		t.Error("first timestamp not preferred")
	}
	event.EventTime = metav1.NewMicroTime(now.Add(2 * time.Minute))
	if !eventTime(event).Equal(now.Add(2 * time.Minute)) {
		t.Error("event time not preferred")
	}
	event.LastTimestamp = metav1.NewTime(now.Add(3 * time.Minute))
	if !eventTime(event).Equal(now.Add(3 * time.Minute)) {
		t.Error("last timestamp not preferred")
	}
}

func TestAlarmRelevanceAndText(t *testing.T) {
	status := &ProvisionStatus{
		ProvisionSummary: ProvisionSummary{UUID: "uuid-1", Cluster: "cluster-a"},
		NodeClusterID:    "nc-1",
		Nodes:            []NodeStatus{{Name: "node-a", Hostname: "host-a", BMH: "pool/bmh-a"}},
		Agents:           []AgentStatus{{Name: "agent-a"}},
	}
	ids := alarmCorrelationIDs(status)
	for _, alarm := range []o2.AlarmEventRecord{
		{ResourceID: "nc-1"},
		{ResourceTypeID: "node-a"},
		{Extensions: map[string]any{"message": "cluster-a is degraded"}},
		{Extensions: map[string]any{"message": "uuid-1 is degraded"}},
	} {
		if !alarmRelevant(alarm, status, ids) {
			t.Errorf("alarm should be relevant: %+v", alarm)
		}
	}
	if alarmRelevant(o2.AlarmEventRecord{ResourceID: "other"}, status, ids) {
		t.Error("unrelated alarm matched")
	}

	if got := alarmText(o2.AlarmEventRecord{Extensions: map[string]any{"message": "hello"}}); got != "hello" {
		t.Errorf("text = %q", got)
	}
	if got := alarmText(o2.AlarmEventRecord{ProbableCauseID: "cause"}); got != "cause" {
		t.Errorf("probable cause = %q", got)
	}
	if got := alarmText(o2.AlarmEventRecord{AlarmDefinitionID: "definition"}); got != "definition" {
		t.Errorf("definition = %q", got)
	}
	if got := alarmText(o2.AlarmEventRecord{AlarmEventRecordID: "id"}); got != "id" {
		t.Errorf("id = %q", got)
	}
}

func TestTimelineEdges(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	evidence := []Evidence{
		{Source: "event", Object: "b", Raw: "second", ObservedAt: timePtr(now.Add(-5 * time.Minute))},
		{Source: "alarm", Object: "a", Raw: "first", ObservedAt: timePtr(now.Add(-5 * time.Minute))},
		{Source: "event", Object: "b", Raw: "second", ObservedAt: timePtr(now.Add(-5 * time.Minute))},
		{Source: "event", Object: "old", Raw: "old", ObservedAt: timePtr(now.Add(-2 * time.Hour))},
		{Source: "event", Object: "zero", Raw: "zero"},
		{Source: "event", Object: "msg", Fields: map[string]string{"message": "fallback"}, ObservedAt: timePtr(now.Add(-time.Minute))},
	}
	entries := buildTimeline(evidence, time.Hour, now)
	if len(entries) != 3 {
		t.Fatalf("entries = %d: %+v", len(entries), entries)
	}
	if entries[0].Source != "alarm" || entries[1].Source != "event" || entries[2].Message != "fallback" {
		t.Errorf("order/fallback = %+v", entries)
	}
	if entries[0].Offset != "-5m0s" {
		t.Errorf("offset = %q", entries[0].Offset)
	}
	if formatOffset(0) != "0s" || formatOffset(90*time.Second) != "-1m30s" || formatOffset(-90*time.Second) != "+1m30s" {
		t.Errorf("offset formatting = %q %q %q", formatOffset(0), formatOffset(90*time.Second), formatOffset(-90*time.Second))
	}
	if truncate("short", 10) != "short" || truncate("long value", 4) != "long..." {
		t.Errorf("truncate = %q %q", truncate("short", 10), truncate("long value", 4))
	}
}

func TestDedupeAndTemplateEdges(t *testing.T) {
	var in []Evidence
	for i := 0; i < 20; i++ {
		in = append(in, Evidence{Source: "s", Object: fmt.Sprintf("%d", i), Raw: "x"})
	}
	if got := len(dedupeEvidence(in)); got != 12 {
		t.Errorf("dedupe cap = %d", got)
	}
	if got := len(dedupeEvidence([]Evidence{in[0], in[0]})); got != 1 {
		t.Errorf("dedupe duplicate = %d", got)
	}
	if got := renderTemplate("", Evidence{}); got != "" {
		t.Errorf("empty template = %q", got)
	}
	if got := renderTemplate("{{object}}", Evidence{Object: "obj"}); got != "obj" {
		t.Errorf("object template = %q", got)
	}
	if got := renderTemplate("{{missing}}", Evidence{Fields: map[string]string{}}); got != "" {
		t.Errorf("missing field = %q", got)
	}
	var diagnosis *Diagnosis
	if diagnosis.HasTerminalBlocker() {
		t.Error("nil diagnosis has a blocker")
	}
}

func TestBmhObservedTime(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	inspecting := kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "pool", "host-a", map[string]any{
		"status": map[string]any{
			"operationHistory": map[string]any{
				"inspect": map[string]any{"start": now.Add(-5 * time.Minute).Format(time.RFC3339)},
			},
		},
	})
	if got := bmhObservedTime(inspecting, "inspecting"); !got.Equal(now.Add(-5 * time.Minute)) {
		t.Errorf("inspect time = %v", got)
	}
	withConditions := kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "pool", "host-a", map[string]any{
		"status": map[string]any{"conditions": []any{
			map[string]any{"type": "Ready", "status": "False", "lastTransitionTime": now.Add(-3 * time.Minute).Format(time.RFC3339)},
			map[string]any{"type": "Provisioned", "status": "True", "lastTransitionTime": now.Add(-2 * time.Minute).Format(time.RFC3339)},
		}},
	})
	if got := bmhObservedTime(withConditions, "ready"); !got.Equal(now.Add(-2 * time.Minute)) {
		t.Errorf("condition time = %v", got)
	}
	if got := bmhObservedTime(kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "pool", "host-a", nil), "ready"); !got.IsZero() {
		t.Errorf("empty time = %v", got)
	}
}

func TestDiagnoseStatusWarning(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clients := kubetest.Clients(nil, provisionedHub()...)
	fake := clients.Dyn.(*dynfake.FakeDynamicClient)
	fake.PrependReactor("get", "clusterinstances", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("denied")
	})
	result, err := Diagnose(context.Background(), clients, prUUID, DiagnoseOptions{
		Profile: p422, Since: time.Hour, NoLogs: true, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, collectionErr := range result.CollectionErrors {
		if collectionErr.Source == "status" && strings.Contains(collectionErr.Message, "clusterinstances") {
			found = true
		}
	}
	if !found {
		t.Errorf("collection errors = %+v", result.CollectionErrors)
	}
}

func TestEventCollectionSinceFilter(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	old := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "old", Namespace: "example"},
		InvolvedObject: corev1.ObjectReference{Kind: "BareMetalHost", Namespace: "pool", Name: "host-a"},
		Reason:         "Old",
		Message:        "old event",
		LastTimestamp:  metav1.NewTime(now.Add(-2 * time.Hour)),
	}
	clients := kubetest.Clients([]runtime.Object{old}, provisionedHub()...)
	status := &ProvisionStatus{
		ProvisionSummary: ProvisionSummary{UUID: prUUID, Cluster: "example"},
		Nodes:            []NodeStatus{{Name: "node-a", BMH: "pool/host-a"}},
	}
	evidence, errs := collectEventEvidence(context.Background(), clients, status, time.Hour, now)
	if len(errs) != 0 || len(evidence) != 0 {
		t.Errorf("evidence = %+v, errs = %+v", evidence, errs)
	}
}

func TestBMHReadError(t *testing.T) {
	clients := kubetest.Clients(nil, provisionedHub()...)
	fake := clients.Dyn.(*dynfake.FakeDynamicClient)
	fake.PrependReactor("get", "baremetalhosts", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("denied")
	})
	status := &ProvisionStatus{Nodes: []NodeStatus{{Name: "node-a", BMH: "pool/host-a"}}}
	evidence, errs := collectBMHEvidence(context.Background(), clients, status)
	if len(evidence) != 0 || len(errs) != 1 || !strings.Contains(errs[0].Message, "denied") {
		t.Errorf("evidence = %+v, errs = %+v", evidence, errs)
	}
}

func TestPolicyAndEventCollectionEdges(t *testing.T) {
	ctx := context.Background()
	if evidence, errs := collectPolicyEvidence(ctx, kubetest.Clients(nil), &ProvisionStatus{}); evidence != nil || errs != nil {
		t.Errorf("empty cluster: %+v %+v", evidence, errs)
	}
	policy := kubetest.Obj("policy.open-cluster-management.io/v1", "Policy", "example", "policy-1", map[string]any{
		"spec": map[string]any{"disabled": true},
		"status": map[string]any{
			"status": []any{map[string]any{
				"clustername": "example", "clusternamespace": "example",
				"compliant": "NonCompliant", "message": "missing",
			}},
		},
	})
	clients := kubetest.Clients(nil, policy)
	evidence, errs := collectPolicyEvidence(ctx, clients, &ProvisionStatus{ProvisionSummary: ProvisionSummary{Cluster: "example"}})
	if len(errs) != 0 || len(evidence) != 1 || evidence[0].Fields["compliant"] != "NonCompliant" || evidence[0].Fields["disabled"] != "true" {
		t.Errorf("policy evidence = %+v, errs = %+v", evidence, errs)
	}
	noStatus := kubetest.Obj("policy.open-cluster-management.io/v1", "Policy", "example", "policy-2", nil)
	clients = kubetest.Clients(nil, noStatus)
	evidence, errs = collectPolicyEvidence(ctx, clients, &ProvisionStatus{ProvisionSummary: ProvisionSummary{Cluster: "example"}})
	if len(errs) != 0 || len(evidence) != 0 {
		t.Errorf("policy without compliance = %+v, errs = %+v", evidence, errs)
	}

	status := &ProvisionStatus{ProvisionSummary: ProvisionSummary{Cluster: "example"}}
	if evidence, errs := collectEventEvidence(ctx, &kube.Clients{}, status, time.Hour, time.Now()); evidence != nil || errs != nil {
		t.Errorf("nil kube client: %+v %+v", evidence, errs)
	}
	clients = kubetest.Clients(nil)
	fake := clients.Kube.(*kfake.Clientset)
	fake.PrependReactor("list", "events", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("forbidden")
	})
	if _, errs := collectEventEvidence(ctx, clients, status, time.Hour, time.Now()); len(errs) != 1 {
		t.Errorf("event errors = %+v", errs)
	}
}
