package ocloud

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/trace"
)

// observabilityNamespace holds ACM's query proxy.
const observabilityNamespace = "open-cluster-management-observability"

// Thanos queries ACM Observability through its rbac-query-proxy route.
type Thanos struct {
	Endpoint string
	Token    string
	HTTP     *http.Client
}

// MetricsEndpoint finds the rbac-query-proxy route host.
func MetricsEndpoint(ctx context.Context, c *kube.Clients) (string, error) {
	route, err := c.Dyn.Resource(kube.GVRRoute).Namespace(observabilityNamespace).Get(ctx, "rbac-query-proxy", metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("reading route %s/rbac-query-proxy: %w (is ACM Observability enabled?)", observabilityNamespace, err)
	}
	host := str(route, "spec", "host")
	if host == "" {
		return "", fmt.Errorf("route %s/rbac-query-proxy has no host", observabilityNamespace)
	}
	return "https://" + host, nil
}

// Query runs an instant PromQL query and returns the first sample's value.
func (t *Thanos) Query(ctx context.Context, query string) (float64, error) {
	u := strings.TrimSuffix(t.Endpoint, "/") + "/api/v1/query?" + url.Values{"query": {query}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+t.Token)
	resp, err := t.client().Do(req)
	if err != nil {
		return 0, fmt.Errorf("querying %s: %w", t.Endpoint, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, err
	}
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("querying %s: %s: %s", t.Endpoint, resp.Status, strings.TrimSpace(string(body)))
	}
	var out struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Value []any `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return 0, fmt.Errorf("decoding the query result: %w", err)
	}
	if out.Status != "success" {
		return 0, fmt.Errorf("the query failed: %s", strings.TrimSpace(string(body)))
	}
	if len(out.Data.Result) == 0 || len(out.Data.Result[0].Value) < 2 {
		return 0, nil
	}
	s, _ := out.Data.Result[0].Value[1].(string)
	var v float64
	if _, err := fmt.Sscanf(s, "%g", &v); err != nil {
		return 0, fmt.Errorf("decoding the sample %q: %w", s, err)
	}
	return v, nil
}

func (t *Thanos) client() *http.Client {
	if t.HTTP != nil {
		return t.HTTP
	}
	return &http.Client{Timeout: 30 * time.Second, Transport: trace.HTTP(http.DefaultTransport)}
}

// VerifyMetrics checks that ACM Observability has series for the cluster,
// and (when asked) hardware sensor series for its servers.
func VerifyMetrics(ctx context.Context, c *kube.Clients, cluster string, baremetal bool, t *Thanos) []Check {
	var checks []Check
	endpoint, err := func() (string, error) {
		if t.Endpoint != "" {
			return t.Endpoint, nil
		}
		return MetricsEndpoint(ctx, c)
	}()
	if err != nil {
		return []Check{fail("observability", err.Error())}
	}
	t.Endpoint = endpoint

	n, err := t.Query(ctx, fmt.Sprintf(`count(up{cluster=%q})`, cluster))
	switch {
	case err != nil:
		checks = append(checks, fail("cluster series", err.Error()))
	case n == 0:
		checks = append(checks, fail("cluster series", fmt.Sprintf("no series with cluster=%q; check the allowlist", cluster)))
	default:
		checks = append(checks, ok("cluster series", fmt.Sprintf("%.0f targets with cluster=%q", n, cluster)))
	}
	if !baremetal {
		return checks
	}
	n, err = t.Query(ctx, fmt.Sprintf(`count(baremetal_*{cluster=%q})`, cluster))
	switch {
	case err != nil:
		checks = append(checks, fail("hardware sensors", err.Error()))
	case n == 0:
		checks = append(checks, warn("hardware sensors", "no baremetal_* series; a host is probably detached"))
	default:
		checks = append(checks, ok("hardware sensors", fmt.Sprintf("%.0f baremetal_* series", n)))
	}
	return checks
}
