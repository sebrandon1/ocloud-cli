package ocloud

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/sebrandon1/ocloud-cli/internal/kube"
	"github.com/sebrandon1/ocloud-cli/internal/ocloud/version"
	"github.com/sebrandon1/ocloud-cli/internal/render"
)

// TemplateCheckOptions configures CheckTemplate.
type TemplateCheckOptions struct {
	// NodeIP is the node's address, checked against the machine network.
	NodeIP string
	// FromDNS resolves the names of Cluster, or of the values name.
	FromDNS bool
	Cluster string
	// OCMVersion is the release the render is meant for, when stated.
	OCMVersion string
	// Clients reads the hub; nil checks the values alone.
	Clients *kube.Clients
	// Images asks the registry for the release image; nil skips that.
	Images ImageChecker
}

// CheckTemplate is the preflight of a values file: what `template validate`
// would only report once the objects exist. It writes nothing, and no detail
// carries the pull secret.
func CheckTemplate(ctx context.Context, v *render.Values, opts TemplateCheckOptions) []Check {
	checks := []Check{checkValues(v), checkPullSecret(v.PullSecret), checkSSHKey(v.SSHPublicKey), checkBaseDomain(v.BaseDomain)}
	if len(v.ExtraIPs) > 0 {
		checks = append(checks, checkExtraIPs(v))
	}
	if opts.NodeIP != "" {
		checks = append(checks, checkNodeIP(v.MachineNetwork, opts.NodeIP))
	}
	if opts.FromDNS {
		checks = append(checks, checkNames(v, opts.Cluster, opts.NodeIP)...)
	}
	if opts.Clients != nil {
		checks = append(checks, checkValuesImageSet(ctx, v, opts.Clients, opts.Images)...)
		checks = append(checks, checkLayout(ctx, opts.Clients, opts.OCMVersion))
	}
	return checks
}

func checkValues(v *render.Values) Check {
	if err := v.Validate(); err != nil {
		return fail("values", err.Error())
	}
	return ok("values", fmt.Sprintf("%s %s, %s", v.Name, v.Version, v.Topology))
}

func checkPullSecret(secret string) Check {
	const name = "pull secret"
	var parsed struct {
		Auths map[string]any `json:"auths"`
	}
	// The decoding error is not reported: it can quote the secret.
	if json.Unmarshal([]byte(secret), &parsed) != nil {
		return fail(name, "not JSON; download it again from console.redhat.com")
	}
	if len(parsed.Auths) == 0 {
		return fail(name, `no "auths" entries; use a dockerconfigjson pull secret`)
	}
	return ok(name, fmt.Sprintf("registries: %d", len(parsed.Auths)))
}

// sshKeyTypes are the public key types RHCOS accepts.
var sshKeyTypes = []string{
	"ssh-ed25519", "ssh-rsa",
	"ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521",
	"sk-ssh-ed25519@openssh.com", "sk-ecdsa-sha2-nistp256@openssh.com",
}

func checkSSHKey(key string) Check {
	const name = "ssh public key"
	if key == "" {
		return warn(name, "none: the nodes will not be reachable over SSH; set sshPublicKeyFile")
	}
	fields := strings.Fields(key)
	if len(fields) < 2 || !slices.Contains(sshKeyTypes, fields[0]) {
		return fail(name, "not a supported public key; sshPublicKeyFile must name a .pub file, such as an ed25519 key")
	}
	// The encoded key starts with its own length-prefixed type name.
	blob, err := base64.StdEncoding.DecodeString(fields[1])
	if err != nil || len(blob) < 4+len(fields[0]) ||
		int(binary.BigEndian.Uint32(blob)) != len(fields[0]) || string(blob[4:4+len(fields[0])]) != fields[0] {
		return fail(name, "the "+fields[0]+" key data is damaged; copy the .pub file again")
	}
	return ok(name, fields[0])
}

func checkBaseDomain(domain string) Check {
	const name = "base domain"
	if errs := validation.IsDNS1123Subdomain(domain); len(errs) > 0 {
		return fail(name, fmt.Sprintf("%q is not a domain name: %s", domain, errs[0]))
	}
	return ok(name, domain)
}

// inNetwork reports whether ip is in the CIDR. It is true when the CIDR does
// not parse, which the values check reports.
func inNetwork(cidr string, ip net.IP) bool {
	_, network, err := net.ParseCIDR(cidr)
	return err != nil || network.Contains(ip)
}

func checkExtraIPs(v *render.Values) Check {
	const name = "extra IPs"
	var outside []string
	for _, raw := range v.ExtraIPs {
		ip := net.ParseIP(strings.TrimSpace(raw))
		if ip == nil {
			return fail(name, fmt.Sprintf("%q is not an IP address", raw))
		}
		if !inNetwork(v.MachineNetwork, ip) {
			outside = append(outside, raw)
		}
	}
	if len(outside) > 0 {
		return warn(name, fmt.Sprintf("%s outside machineNetwork %s", strings.Join(outside, ", "), v.MachineNetwork))
	}
	return ok(name, strings.Join(v.ExtraIPs, ", "))
}

func checkNodeIP(cidr, nodeIP string) Check {
	const name = "node address"
	ip := net.ParseIP(nodeIP)
	switch {
	case ip == nil:
		return fail(name, fmt.Sprintf("%q is not an IP address", nodeIP))
	case !inNetwork(cidr, ip):
		return fail(name, fmt.Sprintf("%s is outside machineNetwork %s; fix machineNetwork", nodeIP, cidr))
	}
	return ok(name, nodeIP+" is in "+cidr)
}

// checkNames resolves the cluster's names. A single node must answer every
// address they give, itself or as an extra IP.
func checkNames(v *render.Values, cluster, nodeIP string) []Check {
	if cluster == "" {
		cluster = v.Name
	}
	sno := v.Topology == string(render.SNO)
	answers := map[string]bool{}
	for _, ip := range append([]string{nodeIP}, v.ExtraIPs...) {
		if parsed := net.ParseIP(strings.TrimSpace(ip)); parsed != nil {
			answers[parsed.String()] = true
		}
	}
	if sno && nodeIP == "" {
		return []Check{fail("dns", "pass --node-ip: a single node's names are compared with it")}
	}
	var checks []Check
	for _, host := range ClusterNames(cluster, v.BaseDomain) {
		name := "dns " + host
		addrs, err := LookupHost(host)
		if err != nil {
			checks = append(checks, fail(name, "does not resolve; add the DNS record"))
			continue
		}
		var strays []string
		for _, addr := range addrs {
			if parsed := net.ParseIP(addr); sno && parsed != nil && !answers[parsed.String()] {
				strays = append(strays, addr)
			}
		}
		if len(strays) > 0 {
			checks = append(checks, fail(name, strings.Join(strays, ", ")+" is neither the node nor in extraIPs; fix DNS or scaffold with --from-dns"))
			continue
		}
		checks = append(checks, ok(name, strings.Join(addrs, ", ")))
	}
	return checks
}

func checkValuesImageSet(ctx context.Context, v *render.Values, c *kube.Clients, images ImageChecker) []Check {
	const name = "image set"
	sets, err := ImageSets(ctx, c, ImageSetOptions{})
	if err != nil {
		return []Check{fail(name, err.Error())}
	}
	i := slices.IndexFunc(sets, func(s ImageSet) bool { return s.Name == v.ImageSet })
	if i < 0 {
		return []Check{fail(name, fmt.Sprintf("no ClusterImageSet %q; see `ocloud hub images`", v.ImageSet))}
	}
	set := sets[i]
	checks := []Check{ok(name, set.Name)}

	release, _, _ := strings.Cut(v.Release, "-")
	switch {
	case set.Version == "":
		checks = append(checks, warn("release", "the image set's name and tag carry no version to compare"))
	case set.Version != release && !strings.HasPrefix(release, set.Version+"."):
		checks = append(checks, fail("release", fmt.Sprintf("release %s but the image set is %s; they must match", v.Release, set.Version)))
	default:
		checks = append(checks, ok("release", v.Release))
	}

	if images != nil {
		if err := images(ctx, set.ReleaseImage, []byte(v.PullSecret)); err != nil {
			checks = append(checks, fail("release image", fmt.Sprintf("not pullable with this pull secret: %v", err)))
		} else {
			checks = append(checks, ok("release image", set.ReleaseImage))
		}
	}
	return checks
}

func checkLayout(ctx context.Context, c *kube.Clients, stated string) Check {
	const name = "O-Cloud Manager"
	comp, _ := DetectOCM(ctx, c.Dyn)
	if comp.Version == "" {
		return warn(name, "no version found on the hub")
	}
	hub, err := version.RequireProfile(comp.Version)
	if err != nil {
		return fail(name, err.Error())
	}
	if stated != "" {
		if want, found := version.ProfileFor(stated); !found || want.Release != hub.Release {
			return fail(name, fmt.Sprintf("the hub runs %s but %s was asked for; change ocmVersion or --ocm-version", hub.Release, stated))
		}
	}
	return ok(name, comp.Version)
}
