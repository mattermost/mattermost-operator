// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

const (
	FQDNEngineCilium = "cilium"
	// AnyPublicHost in spec.egressHosts stands for every public address.
	AnyPublicHost = "*"
)

// CiliumNetworkPolicyGVK is the GroupVersionKind for cilium.io/v2 CiliumNetworkPolicy.
var CiliumNetworkPolicyGVK = schema.GroupVersionKind{
	Group:   "cilium.io",
	Version: "v2",
	Kind:    "CiliumNetworkPolicy",
}

// CiliumFQDNPolicyName returns the name of the policy that BuildCiliumFQDNPolicy builds.
func CiliumFQDNPolicyName(p *mmv2alpha1.MattermostPlugin) string {
	return mmv2alpha1.ResourceName(p.Spec.PluginID) + "-fqdn"
}

// BuildCiliumFQDNPolicy constructs an allow-only cilium.io/v2 CiliumNetworkPolicy enforcing
// FQDN egress for spec.egressHosts and spec.networkPolicy.egress.additionalHosts (restricted to
// ports 443/80 + DNS). Returns nil when fqdnEngine != "cilium", existingPolicy is set, there are no
// hosts, or the plugin is a v1 plugin, whose egress is not restricted.
func BuildCiliumFQDNPolicy(p *mmv2alpha1.MattermostPlugin) *unstructured.Unstructured {
	if p.IsRunner() || p.Spec.NetworkPolicy.ExistingPolicy != "" {
		return nil
	}
	egress := p.Spec.NetworkPolicy.Egress
	if egress == nil || egress.FQDNEngine != FQDNEngineCilium {
		return nil
	}

	var approved []string
	for _, h := range p.Spec.EgressHosts {
		h = strings.TrimSpace(h)
		if h == AnyPublicHost {
			continue // BuildNetworkPolicy opens it.
		}
		// "*." stands for every level below the domain. In Cilium that is "**.".
		if strings.HasPrefix(h, "*.") {
			h = "*" + h
		}
		approved = append(approved, h)
	}
	hosts := sortedUnique(slices.Concat(approved, egress.AdditionalHosts))
	toFQDNs := make([]interface{}, 0, len(hosts))
	for _, h := range hosts {
		if strings.Contains(h, "*") {
			toFQDNs = append(toFQDNs, map[string]interface{}{"matchPattern": h})
		} else {
			toFQDNs = append(toFQDNs, map[string]interface{}{"matchName": h})
		}
	}
	if len(toFQDNs) == 0 {
		return nil
	}

	matchLabels := make(map[string]interface{})
	for k, v := range SelectorLabels(p) {
		matchLabels[k] = v
	}

	pol := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"metadata": map[string]interface{}{
				"name":      CiliumFQDNPolicyName(p),
				"namespace": p.Namespace,
			},
			"spec": map[string]interface{}{
				"endpointSelector": map[string]interface{}{
					"matchLabels": matchLabels,
				},
				"egress": []interface{}{
					map[string]interface{}{
						"toEndpoints": []interface{}{
							map[string]interface{}{
								"matchLabels": map[string]interface{}{
									"k8s:io.kubernetes.pod.namespace": "kube-system",
									"k8s-app":                         "kube-dns",
								},
							},
						},
						"toPorts": []interface{}{
							map[string]interface{}{
								"ports": []interface{}{
									map[string]interface{}{"port": "53", "protocol": "UDP"},
									map[string]interface{}{"port": "53", "protocol": "TCP"},
								},
								"rules": map[string]interface{}{
									"dns": []interface{}{
										map[string]interface{}{"matchPattern": "*"},
									},
								},
							},
						},
					},
					map[string]interface{}{
						"toFQDNs": toFQDNs,
						"toPorts": []interface{}{
							map[string]interface{}{
								"ports": []interface{}{
									map[string]interface{}{"port": "443", "protocol": "TCP"},
									map[string]interface{}{"port": "80", "protocol": "TCP"},
								},
							},
						},
					},
				},
			},
		},
	}
	pol.SetGroupVersionKind(CiliumNetworkPolicyGVK)
	return pol
}
