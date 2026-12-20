// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

// BuildNetworkPolicy constructs the Layer 3 allow-only NetworkPolicy for a plugin pod.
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
	mtlsPort := intstr.FromInt32(PortMTLS)
	metricsPort := intstr.FromInt32(PortMetrics)
	dnsPort := intstr.FromInt32(PortDNS)

	gatewayPortNum := PortCoreGateway
	dbPortNum := PortPostgres
	var egressCfg *mmv2alpha1.PluginEgressSpec
	if p.Spec.NetworkPolicy.Egress != nil {
		egressCfg = p.Spec.NetworkPolicy.Egress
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
			// Only Mattermost Core pods can reach the plugin's mTLS port (:8443).
			From: []networkingv1.NetworkPolicyPeer{
				{PodSelector: corePodSelector},
			},
			Ports: []networkingv1.NetworkPolicyPort{
				{Protocol: &tcp, Port: &mtlsPort},
			},
		},
		{
			// Plaintext pod-local operational port (:9090) for Kubelet probes and Prometheus scrapes.
			Ports: []networkingv1.NetworkPolicyPort{
				{Protocol: &tcp, Port: &metricsPort},
			},
		},
	}

	egressRules := []networkingv1.NetworkPolicyEgressRule{
		{
			// Core Connect API Gateway (:8444).
			To: []networkingv1.NetworkPolicyPeer{
				{PodSelector: corePodSelector},
			},
			Ports: []networkingv1.NetworkPolicyPort{
				{Protocol: &tcp, Port: &gatewayPort},
			},
		},
		{
			// Cluster DNS (:53 UDP/TCP).
			Ports: []networkingv1.NetworkPolicyPort{
				{Protocol: &udp, Port: &dnsPort},
				{Protocol: &tcp, Port: &dnsPort},
			},
		},
	}

	// Database egress (:5432) is permitted ONLY when database access is enabled (never for tier: none).
	if p.RequiresDatabase() && egressCfg != nil && len(egressCfg.DatabaseCIDRs) > 0 {
		dbPeers := make([]networkingv1.NetworkPolicyPeer, 0, len(egressCfg.DatabaseCIDRs))
		for _, cidr := range egressCfg.DatabaseCIDRs {
			if cidr == "" {
				continue
			}
			dbPeers = append(dbPeers, networkingv1.NetworkPolicyPeer{
				IPBlock: &networkingv1.IPBlock{
					CIDR:   cidr,
					Except: append([]string(nil), egressCfg.CoreValkeyCIDRs...),
				},
			})
		}
		if len(dbPeers) > 0 {
			egressRules = append(egressRules, networkingv1.NetworkPolicyEgressRule{
				To: dbPeers,
				Ports: []networkingv1.NetworkPolicyPort{
					{Protocol: &tcp, Port: &dbPort},
				},
			})
		}
	}

	// Optional external egress CIDRs (strictly HTTP/HTTPS ports, never all-ports,
	// always excluding Core Postgres and Valkey endpoints via ipBlock.except).
	if egressCfg != nil && len(egressCfg.AdditionalCIDRs) > 0 {
		var except []string
		except = append(except, egressCfg.CorePostgresCIDRs...)
		except = append(except, egressCfg.CoreValkeyCIDRs...)

		blockPrivate := true
		if egressCfg.BlockPrivateDefault != nil {
			blockPrivate = *egressCfg.BlockPrivateDefault
		}
		if blockPrivate {
			except = append(except,
				"10.0.0.0/8",
				"172.16.0.0/12",
				"192.168.0.0/16",
				"169.254.0.0/16",
			)
		}

		extPeers := make([]networkingv1.NetworkPolicyPeer, 0, len(egressCfg.AdditionalCIDRs))
		for _, cidr := range egressCfg.AdditionalCIDRs {
			if cidr == "" {
				continue
			}
			extPeers = append(extPeers, networkingv1.NetworkPolicyPeer{
				IPBlock: &networkingv1.IPBlock{
					CIDR:   cidr,
					Except: append([]string(nil), except...),
				},
			})
		}
		if len(extPeers) > 0 {
			httpPort := intstr.FromInt32(80)
			httpsPort := intstr.FromInt32(443)
			egressRules = append(egressRules, networkingv1.NetworkPolicyEgressRule{
				To: extPeers,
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
