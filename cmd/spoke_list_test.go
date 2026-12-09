package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
)

// spokeMC is one ManagedCluster; template is empty for a cluster that was
// only imported.
func spokeMC(name, template string) *unstructured.Unstructured {
	mc := kubetest.Obj("cluster.open-cluster-management.io/v1", "ManagedCluster", "", name, map[string]any{
		"status": map[string]any{"conditions": []any{
			condTrue("ManagedClusterConditionAvailable"),
			condTrue("ManagedClusterJoined"),
		}},
	})
	if template != "" {
		mc.SetLabels(map[string]string{version.LabelTemplateID: template})
	}
	return mc
}

func TestSpokeListTable(t *testing.T) {
	useClients(t, kubetest.Clients(nil, spokeMC("imported", ""), spokeMC("example", "tmpl-1")))
	out := mustRun(t, "spoke", "list")
	for _, want := range []string{
		"NAME", "TEMPLATE", "AVAILABLE", "JOINED",
		"Spokes  2  ·  1 via O-Cloud Manager",
		"example", "tmpl-1",
		"imported",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	// The managed cluster sorts first, so the imported one gets the last row.
	if strings.Index(out, "example") > strings.Index(out, "imported") {
		t.Errorf("managed spoke does not sort first:\n%s", out)
	}
}

func TestSpokeListJSON(t *testing.T) {
	useClients(t, kubetest.Clients(nil, spokeMC("imported", ""), spokeMC("example", "tmpl-1")))
	out := mustRun(t, "spoke", "list", "-o", "json")

	var spokes []ocloud.SpokeSummary
	if err := json.Unmarshal([]byte(out), &spokes); err != nil {
		t.Fatalf("decoding json: %v", err)
	}
	if len(spokes) != 2 || spokes[0].Name != "example" || spokes[0].Template != "tmpl-1" ||
		spokes[0].Available != "True" || spokes[0].Joined != "True" {
		t.Errorf("spokes = %+v", spokes)
	}
	if spokes[1].Name != "imported" || spokes[1].Template != "" {
		t.Errorf("imported = %+v", spokes[1])
	}
}

func TestSpokeListYAML(t *testing.T) {
	useClients(t, kubetest.ServeOCloudGroups(kubetest.Clients(nil, spokeMC("example", "tmpl-1"))))
	out := mustRun(t, "spoke", "list", "-o", "yaml")
	if !strings.Contains(out, "name: example") || !strings.Contains(out, "template: tmpl-1") {
		t.Errorf("yaml =\n%s", out)
	}
}

func TestSpokeListEmpty(t *testing.T) {
	useClients(t, kubetest.Clients(nil))
	if out := mustRun(t, "spoke", "list"); !strings.Contains(out, "Spokes  none") {
		t.Errorf("empty list =\n%s", out)
	}
	// An empty JSON array, not null.
	if out := strings.TrimSpace(mustRun(t, "spoke", "list", "-o", "json")); out != "[]" {
		t.Errorf("empty json = %q", out)
	}
}

func TestSpokeListError(t *testing.T) {
	c := kubetest.Clients(nil)
	d, ok := c.Dyn.(*dynfake.FakeDynamicClient)
	if !ok {
		t.Fatal("unexpected dynamic client")
	}
	d.PrependReactor("list", "managedclusters", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("forbidden")
	})
	useClients(t, c)
	if _, err := run(t, "spoke", "list"); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Errorf("err = %v", err)
	}
}

func TestHubInfoIncludesSpokes(t *testing.T) {
	useClients(t, kubetest.ServeOCloudGroups(kubetest.Clients(nil, spokeMC("example", "tmpl-1"))))
	out := mustRun(t, "hub", "info")
	if !strings.Contains(out, "Spokes  1  ·  all via O-Cloud Manager") || !strings.Contains(out, "tmpl-1") {
		t.Errorf("hub info has no spoke section:\n%s", out)
	}
}

func TestPrintSpokesImportedOnly(t *testing.T) {
	// A hub with spokes but none O-Cloud Manager provisioned gets no suffix.
	var b bytes.Buffer
	spokes := []ocloud.SpokeSummary{{Name: "imported", Available: "True", Joined: "True"}}
	if err := printSpokes(&b, spokes); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	if !strings.Contains(out, "Spokes  1\n") || strings.Contains(out, "O-Cloud Manager") {
		t.Errorf("summary =\n%s", out)
	}
	var row []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "imported") {
			row = strings.Fields(line)
		}
	}
	if len(row) != 4 || row[1] != "-" {
		t.Errorf("imported row = %v in:\n%s", row, out)
	}
}

func TestPrintSpokesWriteErrors(t *testing.T) {
	spokes := []ocloud.SpokeSummary{{Name: "example", Template: "tmpl-1", Available: "True", Joined: "True"}}
	if err := printSpokes(&failingWriter{}, spokes); err == nil {
		t.Error("summary: expected an error")
	}
	if err := printSpokes(&failingWriter{}, nil); err == nil {
		t.Error("empty: expected an error")
	}
}

func TestSpokeListClientError(t *testing.T) {
	prev := newClients
	newClients = func(_, _, _ string) (*kube.Clients, error) { return nil, errors.New("no kubeconfig") }
	t.Cleanup(func() { newClients = prev })

	if _, err := run(t, "spoke", "list"); err == nil || !strings.Contains(err.Error(), "no kubeconfig") {
		t.Errorf("err = %v", err)
	}
}
