// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"slices"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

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
	if egressCfg != nil {
		if egressCfg.CoreGatewayPort > 0 {
			gatewayPortNum = egressCfg.CoreGatewayPort
		}
		if egressCfg.DatabasePort > 0 {
			dbPortNum = egressCfg.DatabasePort
		}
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
	if p.IsRunner() {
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

	if egressCfg != nil && egressCfg.CoreMetrics {
		coreMetricsPort := intstr.FromInt32(PortCoreMetrics)
		egressRules = append(egressRules, networkingv1.NetworkPolicyEgressRule{
			To:    []networkingv1.NetworkPolicyPeer{{PodSelector: corePodSelector}},
			Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: &coreMetricsPort}},
		})
	}

	if p.RequiresDatabase() {
		rule := networkingv1.NetworkPolicyEgressRule{
			Ports: []networkingv1.NetworkPolicyPort{{Protocol: &tcp, Port: &dbPort}},
		}
		// A NetworkPolicy can't name a host, so without CIDRs only the port limits this route.
		if egressCfg != nil {
			rule.To = ipBlockPeers(egressCfg.DatabaseCIDRs, egressCfg.CoreValkeyCIDRs)
		}
		egressRules = append(egressRules, rule)
	}

	// External egress is limited to HTTP(S) and never reaches Core's Postgres or Valkey.
	if egressCfg != nil && len(egressCfg.AdditionalCIDRs) > 0 {
		except := slices.Concat(egressCfg.CorePostgresCIDRs, egressCfg.CoreValkeyCIDRs)
		if egressCfg.BlockPrivateDefault == nil || *egressCfg.BlockPrivateDefault {
			except = append(except,
				"10.0.0.0/8",
				"172.16.0.0/12",
				"192.168.0.0/16",
				"169.254.0.0/16",
			)
		}

		if peers := ipBlockPeers(egressCfg.AdditionalCIDRs, except); len(peers) > 0 {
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

func ipBlockPeers(cidrs, except []string) []networkingv1.NetworkPolicyPeer {
	var peers []networkingv1.NetworkPolicyPeer
	for _, cidr := range cidrs {
		if cidr == "" {
			continue
		}
		peers = append(peers, networkingv1.NetworkPolicyPeer{
			IPBlock: &networkingv1.IPBlock{
				CIDR:   cidr,
				Except: append([]string(nil), except...),
			},
		})
	}
	return peers
}
