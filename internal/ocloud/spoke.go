package ocloud

import (
	"context"
	"fmt"
	"net"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
)

// SpokeKubeconfig reads a spoke's admin kubeconfig, which the hub keeps in
// the cluster's namespace.
func SpokeKubeconfig(ctx context.Context, k kubernetes.Interface, cluster string) ([]byte, error) {
	name := cluster + "-admin-kubeconfig"
	secret, err := k.CoreV1().Secrets(cluster).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("reading Secret %s/%s: %w", cluster, name, err)
	}
	data, ok := secret.Data["kubeconfig"]
	if !ok || len(data) == 0 {
		return nil, fmt.Errorf("secret %s/%s has no kubeconfig key", cluster, name)
	}
	return data, nil
}

// RewriteServer points a kubeconfig at one node's IP instead of the API DNS
// name, keeping tls-server-name set to the DNS name. The certificate is
// still checked against that name, so a stale VIP cannot pass for the new
// cluster.
func RewriteServer(data []byte, ip string) ([]byte, error) {
	if net.ParseIP(ip) == nil {
		return nil, fmt.Errorf("%q is not an IP address", ip)
	}
	cfg, err := clientcmd.Load(data)
	if err != nil {
		return nil, fmt.Errorf("parsing kubeconfig: %w", err)
	}
	rewritten := 0
	for _, cluster := range cfg.Clusters {
		if cluster.Server == "" {
			continue
		}
		if cluster.TLSServerName == "" {
			cluster.TLSServerName = serverHost(cluster.Server)
		}
		cluster.Server = "https://" + net.JoinHostPort(ip, "6443")
		rewritten++
	}
	if rewritten == 0 {
		return nil, fmt.Errorf("the kubeconfig has no server to rewrite")
	}
	return clientcmd.Write(*cfg)
}

// serverHost returns the host of an https:// server URL.
func serverHost(server string) string {
	h := strings.TrimPrefix(server, "https://")
	h = strings.TrimPrefix(h, "http://")
	if i := strings.Index(h, "/"); i >= 0 {
		h = h[:i]
	}
	if host, _, err := net.SplitHostPort(h); err == nil {
		return host
	}
	return h
}
