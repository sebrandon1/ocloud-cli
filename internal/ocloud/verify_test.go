package ocloud

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/sebrandon1/ocloud-cli/internal/kube/kubetest"
)

func verifyMC(label, available string) *unstructured.Unstructured {
	mc := kubetest.Obj("cluster.open-cluster-management.io/v1", "ManagedCluster", "", "spoke", map[string]any{
		"status": map[string]any{"conditions": []any{map[string]any{
			"type": conditionMCAvailable, "status": available, "reason": "ManagedClusterAvailable",
		}}},
	})
	if label != "" {
		mc.SetLabels(map[string]string{p422.TemplateIDLabel: label})
	}
	return mc
}

func verifyBMH(state string, detached bool) *unstructured.Unstructured {
	b := kubetest.Obj("metal3.io/v1alpha1", "BareMetalHost", "spoke", "host-a", map[string]any{
		"status": map[string]any{"provisioning": map[string]any{"state": state}},
	})
	if detached {
		b.SetAnnotations(map[string]string{annotationDetached: ""})
	}
	return b
}

func verifyCI(domain string) *unstructured.Unstructured {
	return kubetest.Obj("siteconfig.open-cluster-management.io/v1alpha1", "ClusterInstance", "spoke", "spoke", map[string]any{
		"spec": map[string]any{"baseDomain": domain},
	})
}

func TestVerifyCluster(t *testing.T) {
	ctx := context.Background()
	c := kubetest.Clients(nil, verifyMC("tmpl-1", "True"), verifyBMH("provisioned", false), verifyCI("example.com"))
	cert := CertInfo{NotBefore: time.Unix(1000, 0), Issuer: "CN=api"}
	opts := VerifyOptions{
		NodeIP: "10.0.0.5",
		Probe: func(_ context.Context, _, _ string) (CertInfo, error) {
			return cert, nil
		},
		Get: func(_ context.Context, url string) (int, error) {
			if url != "https://console-openshift-console.apps.example.com" {
				t.Errorf("console url = %s", url)
			}
			return 200, nil
		},
	}
	checks := VerifyCluster(ctx, c, "spoke", p422, opts)
	if want := "managed cluster=OK,hosts=OK,api certificate=OK,console=OK"; statuses(checks) != want || AnyFailed(checks) {
		t.Errorf("checks = %s", statuses(checks))
	}
	api := checkNamed(checks, "api certificate")
	if api == nil || !strings.Contains(api.Detail, "10.0.0.5") || !strings.Contains(api.Detail, "same certificate") {
		t.Errorf("api detail = %+v", api)
	}
}

func TestVerifyClusterManagedCluster(t *testing.T) {
	ctx := context.Background()
	opts := VerifyOptions{Probe: func(context.Context, string, string) (CertInfo, error) { return CertInfo{}, nil }}
	cases := map[string]struct {
		mc   *unstructured.Unstructured
		want string
	}{
		"no label":  {verifyMC("", "True"), "was not provisioned by O-Cloud Manager"},
		"unhealthy": {verifyMC("t", "False"), "available=False"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			checks := VerifyCluster(ctx, kubetest.Clients(nil, tc.mc), "spoke", p422, opts)
			// A failing ManagedCluster stops the checks that depend on it.
			if len(checks) != 1 || checks[0].Status != CheckFail || !strings.Contains(checks[0].Detail, tc.want) {
				t.Errorf("checks = %+v", checks)
			}
		})
	}
	checks := VerifyCluster(ctx, kubetest.Clients(nil), "spoke", p422, opts)
	if checks[0].Status != CheckFail || !strings.Contains(checks[0].Detail, "reading ManagedCluster") {
		t.Errorf("absent = %+v", checks[0])
	}
}

func TestVerifyClusterHosts(t *testing.T) {
	ctx := context.Background()
	cases := map[string]struct {
		objs []runtime.Object
		want string
	}{
		"none":        {nil, "no BareMetalHosts"},
		"detached":    {[]runtime.Object{verifyBMH("provisioned", true)}, "marked detached"},
		"wrong":       {[]runtime.Object{verifyBMH("registering", false)}, "want provisioned"},
		"empty state": {[]runtime.Object{verifyBMH("", false)}, "(empty)"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			objs := append([]runtime.Object{verifyMC("t", "True")}, tc.objs...)
			checks := checkHosts(ctx, kubetest.Clients(nil, objs...), "spoke")
			if len(checks) != 1 || checks[0].Status != CheckFail || !strings.Contains(checks[0].Detail, tc.want) {
				t.Errorf("checks = %+v", checks)
			}
		})
	}
	listFails := kubetest.Clients(nil, verifyMC("t", "True"))
	breakList(t, listFails, "baremetalhosts")
	if checks := checkHosts(ctx, listFails, "spoke"); len(checks) != 1 || checks[0].Status != CheckFail {
		t.Errorf("list error = %+v", checks)
	}
}

func TestVerifyClusterAPI(t *testing.T) {
	ctx := context.Background()
	mc := verifyMC("t", "True")
	newCert := CertInfo{NotBefore: time.Unix(2000, 0), Issuer: "CN=new"}
	oldCert := CertInfo{NotBefore: time.Unix(1000, 0), Issuer: "CN=old"}

	// A stale VIP serves the old certificate.
	c := kubetest.Clients(nil, mc, verifyCI("example.com"))
	checks := VerifyCluster(ctx, c, "spoke", p422, VerifyOptions{
		NodeIP: "10.0.0.5",
		Probe: func(_ context.Context, addr, _ string) (CertInfo, error) {
			if strings.HasPrefix(addr, "10.") {
				return newCert, nil
			}
			return oldCert, nil
		},
		Get: func(context.Context, string) (int, error) { return 200, nil },
	})
	api := checkNamed(checks, "api certificate")
	if api == nil || api.Status != CheckFail || !strings.Contains(api.Detail, "likely points at another cluster") || !strings.Contains(api.Detail, "CN=old") {
		t.Errorf("api = %+v", api)
	}

	// Without --node-ip the DNS name alone is reported.
	checks = VerifyCluster(ctx, c, "spoke", p422, VerifyOptions{
		Probe: func(context.Context, string, string) (CertInfo, error) { return newCert, nil },
		Get:   func(context.Context, string) (int, error) { return 200, nil },
	})
	if api := checkNamed(checks, "api reachable"); api == nil || api.Status != CheckOK {
		t.Errorf("no node ip = %+v", api)
	}

	// Probe failures on either side.
	probeErr := func(address string) TLSProbe {
		return func(_ context.Context, addr, _ string) (CertInfo, error) {
			if strings.HasPrefix(addr, address) {
				return CertInfo{}, errors.New("refused")
			}
			return newCert, nil
		}
	}
	checks = VerifyCluster(ctx, c, "spoke", p422, VerifyOptions{NodeIP: "10.0.0.5", Probe: probeErr("api."),
		Get: func(context.Context, string) (int, error) { return 200, nil }})
	if api := checkNamed(checks, "api certificate"); !strings.Contains(statuses(checks), "api certificate=FAIL") || api == nil || !strings.Contains(api.Detail, "refused") {
		t.Errorf("dns probe error = %+v", checks)
	}
	checks = VerifyCluster(ctx, c, "spoke", p422, VerifyOptions{NodeIP: "10.0.0.5", Probe: probeErr("10."),
		Get: func(context.Context, string) (int, error) { return 200, nil }})
	if api := checkNamed(checks, "api certificate"); !strings.Contains(statuses(checks), "api certificate=FAIL") || api == nil || !strings.Contains(api.Detail, "10.0.0.5") {
		t.Errorf("ip probe error = %+v", checks)
	}
}

func TestVerifyClusterConsole(t *testing.T) {
	ctx := context.Background()
	probe := func(context.Context, string, string) (CertInfo, error) { return CertInfo{}, nil }
	c := kubetest.Clients(nil, verifyMC("t", "True"), verifyCI(""))

	// No baseDomain and no --console-url.
	checks := VerifyCluster(ctx, c, "spoke", p422, VerifyOptions{Probe: probe})
	if last := checkNamed(checks, "console"); last == nil || !strings.Contains(last.Detail, "--console-url") {
		t.Errorf("console = %+v", last)
	}
	// An explicit URL, a 500 and a transport error.
	for _, tc := range []struct {
		get  HTTPProbe
		want string
	}{
		{func(context.Context, string) (int, error) { return 200, nil }, ""},
		{func(context.Context, string) (int, error) { return 503, nil }, "answered 503"},
		{func(context.Context, string) (int, error) { return 0, errors.New("dns") }, "dns"},
		{func(context.Context, string) (int, error) { return 401, nil }, ""},
	} {
		checks := VerifyCluster(ctx, c, "spoke", p422, VerifyOptions{Probe: probe, Get: tc.get, ConsoleURL: "https://console.example.com"})
		last := checkNamed(checks, "console")
		if last == nil {
			t.Fatalf("no console check in %s", statuses(checks))
		}
		if tc.want == "" {
			if last.Status != CheckOK {
				t.Errorf("console = %+v", last)
			}
		} else if last.Status != CheckFail || !strings.Contains(last.Detail, tc.want) {
			t.Errorf("console = %+v, want %q", last, tc.want)
		}
	}
	// A ClusterInstance that cannot be read.
	if checks := checkConsole(ctx, kubetest.Clients(nil), "spoke", VerifyOptions{Get: func(context.Context, string) (int, error) { return 200, nil }}); checks == nil {
		t.Error("expected an error for a missing ClusterInstance")
	}
}

func TestDefaultProbes(t *testing.T) {
	// Closed port: the default probes fail without hanging.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := DefaultTLSProbe(ctx, "127.0.0.1:1", "localhost"); err == nil {
		t.Error("tls probe: expected an error")
	}
	if _, err := DefaultHTTPProbe(ctx, "http://127.0.0.1:1/"); err == nil {
		t.Error("http probe: expected an error")
	}
}

func checkNamed(checks []Check, name string) *Check {
	for i := range checks {
		if checks[i].Name == name {
			return &checks[i]
		}
	}
	return nil
}

func TestProbeCertificate(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	info, err := probeCertificate(context.Background(), srv.Listener.Addr().String(), "example.com")
	if err != nil {
		t.Fatal(err)
	}
	if info.NotBefore.IsZero() || info.Issuer == "" {
		t.Errorf("info = %+v", info)
	}
	want := certInfo(srv.Certificate())
	if !info.NotBefore.Equal(want.NotBefore) || info.Issuer != want.Issuer {
		t.Errorf("info = %+v, want %+v", info, want)
	}
}

func TestDefaultHTTPProbeBadURL(t *testing.T) {
	if _, err := DefaultHTTPProbe(context.Background(), "http://["); err == nil {
		t.Error("bad url: expected an error")
	}
}

func TestDefaultHTTPProbeServes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	if code, err := DefaultHTTPProbe(context.Background(), srv.URL); err != nil || code != http.StatusNotFound {
		t.Errorf("code = %d, %v", code, err)
	}
}

func TestVerifyClusterDefaultsProbes(t *testing.T) {
	// Only Probe is set: VerifyCluster fills in the HTTP probe, which fails
	// against a closed port, and the console check reports it.
	c := kubetest.Clients(nil, verifyMC("t", "True"), verifyCI("example.com"))
	checks := VerifyCluster(context.Background(), c, "spoke", p422, VerifyOptions{
		Probe:      func(context.Context, string, string) (CertInfo, error) { return CertInfo{}, nil },
		ConsoleURL: "http://127.0.0.1:1/",
	})
	if last := checkNamed(checks, "console"); last == nil || last.Status != CheckFail {
		t.Errorf("console = %+v", last)
	}
}
