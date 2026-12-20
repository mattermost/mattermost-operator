// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

const (
	FQDNEngineNone   = "none"
	FQDNEngineCilium = "cilium"
)

// CiliumNetworkPolicyGVK is the GroupVersionKind for cilium.io/v2 CiliumNetworkPolicy.
var CiliumNetworkPolicyGVK = schema.GroupVersionKind{
	Group:   "cilium.io",
	Version: "v2",
	Kind:    "CiliumNetworkPolicy",
}

// BuildCiliumFQDNPolicy constructs an allow-only cilium.io/v2 CiliumNetworkPolicy enforcing
// FQDN egress for spec.networkPolicy.egress.additionalHosts (restricted to ports 443/80 + DNS).
// Returns nil when fqdnEngine != "cilium", existingPolicy is set, or additionalHosts is empty.
func BuildCiliumFQDNPolicy(p *mmv2alpha1.MattermostPlugin) *unstructured.Unstructured {
	if p.Spec.NetworkPolicy.ExistingPolicy != "" {
		return nil
	}
	egress := p.Spec.NetworkPolicy.Egress
	if egress == nil || egress.FQDNEngine != FQDNEngineCilium || len(egress.AdditionalHosts) == 0 {
		return nil
	}

	toFQDNs := make([]interface{}, 0, len(egress.AdditionalHosts))
	for _, host := range egress.AdditionalHosts {
		h := strings.TrimSpace(host)
		if h == "" {
			continue
		}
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

	resName := mmv2alpha1.ResourceName(p.Spec.PluginID) + "-fqdn"
	pol := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "cilium.io/v2",
			"kind":       "CiliumNetworkPolicy",
			"metadata": map[string]interface{}{
				"name":      resName,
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
