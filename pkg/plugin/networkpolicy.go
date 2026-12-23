// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"net/netip"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

// BuildNetworkPolicy builds the allow-only NetworkPolicy for a plugin pod.
// Returns nil when spec.networkPolicy.existingPolicy is set (customer-supplied policy).
func BuildNetworkPolicy(p *mmv2alpha1.MattermostPlugin) *networkingv1.NetworkPolicy {
	if p.Spec.NetworkPolicy.ExistingPolicy != "" {
		return nil
	}

	resName := mmv2alpha1.ResourceName(p.Spec.PluginID)
	meta := metav1.ObjectMeta{
		Name:      resName,
		Namespace: p.Namespace,
		Labels:    ResourceLabels(p),
	}

	if p.Spec.NetworkPolicy.CustomPolicy != nil {
		return &networkingv1.NetworkPolicy{
			ObjectMeta: meta,
			Spec:       *p.Spec.NetworkPolicy.CustomPolicy.DeepCopy(),
		}
	}

	tcp := corev1.ProtocolTCP
	udp := corev1.ProtocolUDP
	mtlsPort := intstr.FromInt32(HooksPort(p))
	metricsPort := intstr.FromInt32(PortMetrics)
	dnsPort := intstr.FromInt32(PortDNS)

	gatewayPortNum := PortCoreGateway
	dbPortNum := PortPostgres
	egressCfg := p.Spec.NetworkPolicy.Egress
	if egressCfg == nil {
		egressCfg = &mmv2alpha1.PluginEgressSpec{}
	}
	if egressCfg.CoreGatewayPort > 0 {
		gatewayPortNum = egressCfg.CoreGatewayPort
	}
	if egressCfg.DatabasePort > 0 {
		dbPortNum = egressCfg.DatabasePort
	}
	gatewayPort := intstr.FromInt32(gatewayPortNum)
	dbPort := intstr.FromInt32(dbPortNum)

	corePodSelector := &metav1.LabelSelector{
		MatchLabels: mmv1beta.MattermostSelectorLabels(p.Spec.MattermostRef.Name),
	}

	ingressRules := []networkingv1.NetworkPolicyIngressRule{
		{
			// Only Mattermost Core pods can reach the mTLS port.
			From: []networkingv1.NetworkPolicyPeer{
				{PodSelector: corePodSelector},
			},
			Ports: []networkingv1.NetworkPolicyPort{
				{Protocol: &tcp, Port: &mtlsPort},
			},
		},
		{
			// Open to any peer for kubelet probes and Prometheus scrapes.
			Ports: []networkingv1.NetworkPolicyPort{
				{Protocol: &tcp, Port: &metricsPort},
			},
		},
	}

	// A v1 plugin keeps the network access that it has inside Mattermost.
	if p.IsRunner() || UnrestrictedByDefault(p) {
		return &networkingv1.NetworkPolicy{
			ObjectMeta: meta,
			Spec: networkingv1.NetworkPolicySpec{
				PodSelector: metav1.LabelSelector{MatchLabels: SelectorLabels(p)},
				PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
				Ingress:     ingressRules,
			},
		}
	}

	egressRules := []networkingv1.NetworkPolicyEgressRule{
		{
			To: []networkingv1.NetworkPolicyPeer{
				{PodSelector: corePodSelector},
			},
			Ports: []networkingv1.NetworkPolicyPort{
				{Protocol: &tcp, Port: &gatewayPort},
			},
		},
		{
			Ports: []networkingv1.NetworkPolicyPort{
				{Protocol: &udp, Port: &dnsPort},
				{Protocol: &tcp, Port: &dnsPort},
			},
		},
	}

	if p.Spec.CoreMetrics || egressCfg.CoreMetrics {
		coreMetricsPort := intstr.FromInt32(PortCoreMetrics)
		egressRules = append(egressRules, networkingv1.NetworkPolicyEgressRule{
			To:    []networkingv1.NetworkPolicyPeer{{PodSelector: corePodSelector}},
			Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: &coreMetricsPort}},
		})
	}

	if p.RequiresDatabase() {
		// A NetworkPolicy can't name a host, so without CIDRs only the port limits this route.
		peers := ipBlockPeers(egressCfg.DatabaseCIDRs, egressCfg.CoreValkeyCIDRs)
		// A rule without peers allows every address, so CIDRs that are all excluded must give no rule.
		if len(peers) > 0 || len(egressCfg.DatabaseCIDRs) == 0 {
			egressRules = append(egressRules, networkingv1.NetworkPolicyEgressRule{
				To:    peers,
				Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: &dbPort}},
			})
		}
	}

	// External egress is limited to HTTP(S) and never reaches Core's Postgres or Valkey.
	externalCIDRs := egressCfg.AdditionalCIDRs
	if slices.Contains(sortedUnique(p.Spec.EgressHosts), AnyPublicHost) || len(UnenforcedEgressHosts(p)) > 0 {
		externalCIDRs = append(slices.Clone(externalCIDRs), "0.0.0.0/0")
	}
	if len(externalCIDRs) > 0 {
		except := slices.Concat(egressCfg.CorePostgresCIDRs, egressCfg.CoreValkeyCIDRs)
		if egressCfg.BlockPrivateDefault == nil || *egressCfg.BlockPrivateDefault {
			except = append(except,
				"10.0.0.0/8",
				"172.16.0.0/12",
				"192.168.0.0/16",
				"100.64.0.0/10",
				"169.254.0.0/16",
			)
		}

		if peers := ipBlockPeers(externalCIDRs, except); len(peers) > 0 {
			httpPort := intstr.FromInt32(80)
			httpsPort := intstr.FromInt32(443)
			egressRules = append(egressRules, networkingv1.NetworkPolicyEgressRule{
				To: peers,
				Ports: []networkingv1.NetworkPolicyPort{
					{Protocol: &tcp, Port: &httpsPort},
					{Protocol: &tcp, Port: &httpPort},
				},
			})
		}
	}

	return &networkingv1.NetworkPolicy{
		ObjectMeta: meta,
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{
				MatchLabels: SelectorLabels(p),
			},
			PolicyTypes: []networkingv1.PolicyType{
				networkingv1.PolicyTypeIngress,
				networkingv1.PolicyTypeEgress,
			},
			Ingress: ingressRules,
			Egress:  egressRules,
		},
	}
}

// UnrestrictedByDefault reports whether a native plugin's egress is open because it has approved
// hosts, which a NetworkPolicy can't name, and no cluster admin configured its egress.
func UnrestrictedByDefault(p *mmv2alpha1.MattermostPlugin) bool {
	policy := p.Spec.NetworkPolicy
	return !p.IsRunner() && len(sortedUnique(p.Spec.EgressHosts)) > 0 &&
		policy.ExistingPolicy == "" && policy.CustomPolicy == nil && policy.Egress == nil
}

// UnenforcedEgressHosts returns the approved hosts if a cluster admin configured the egress without
// an FQDN engine, so that the policy opens every public address in their place.
func UnenforcedEgressHosts(p *mmv2alpha1.MattermostPlugin) []string {
	policy := p.Spec.NetworkPolicy
	if p.IsRunner() || UnrestrictedByDefault(p) || policy.ExistingPolicy != "" || policy.CustomPolicy != nil ||
		(policy.Egress != nil && policy.Egress.FQDNEngine == FQDNEngineCilium) {
		return nil
	}
	hosts := sortedUnique(p.Spec.EgressHosts)
	if slices.Contains(hosts, AnyPublicHost) {
		return nil
	}
	return hosts
}

// internalDomains are the endings that Core refuses in egress_hosts.
var internalDomains = []string{".internal", ".local", ".localhost", ".svc"}

func validEgressHost(host string) bool {
	if host == AnyPublicHost {
		return true
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return false
	}
	name := strings.TrimPrefix(host, "*.")
	return strings.Contains(name, ".") && len(validation.IsDNS1123Subdomain(name)) == 0 &&
		!slices.ContainsFunc(internalDomains, func(d string) bool { return strings.HasSuffix(name, d) })
}

// ipBlockPeers leaves out a CIDR that is excluded completely. The API server refuses an exception
// that is not inside its CIDR, so each peer gets only those that are.
func ipBlockPeers(cidrs, except []string) []networkingv1.NetworkPolicyPeer {
	var peers []networkingv1.NetworkPolicyPeer
	for _, cidr := range cidrs {
		if cidr == "" || slices.ContainsFunc(except, func(e string) bool { return containsCIDR(e, cidr) }) {
			continue
		}
		var inside []string
		for _, e := range except {
			if containsCIDR(cidr, e) {
				inside = append(inside, e)
			}
		}
		peers = append(peers, networkingv1.NetworkPolicyPeer{
			IPBlock: &networkingv1.IPBlock{
				CIDR:   cidr,
				Except: inside,
			},
		})
	}
	return peers
}

func containsCIDR(outer, inner string) bool {
	o, outerErr := netip.ParsePrefix(outer)
	i, innerErr := netip.ParsePrefix(inner)
	return outerErr == nil && innerErr == nil && o.Bits() <= i.Bits() && o.Contains(i.Addr())
}
