// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

// BuildPodDisruptionBudget returns a minAvailable: 1 PDB, or nil below 2 replicas,
// where a PDB would deadlock voluntary drains.
func BuildPodDisruptionBudget(p *mmv2alpha1.MattermostPlugin) *policyv1.PodDisruptionBudget {
	if p.EffectiveReplicas() < 2 {
		return nil
	}

	// Pods that wait for their turn are not ready, and must not block a node drain.
	var unhealthyPods *policyv1.UnhealthyPodEvictionPolicyType
	if p.IsRunner() {
		unhealthyPods = new(policyv1.AlwaysAllow)
	}

	minAvailable := intstr.FromInt32(1)
	return &policyv1.PodDisruptionBudget{
		ObjectMeta: metav1.ObjectMeta{
			Name:      mmv2alpha1.ResourceName(p.Spec.PluginID),
			Namespace: p.Namespace,
			Labels:    ResourceLabels(p),
		},
		Spec: policyv1.PodDisruptionBudgetSpec{
			MinAvailable:               &minAvailable,
			UnhealthyPodEvictionPolicy: unhealthyPods,
			Selector: &metav1.LabelSelector{
				MatchLabels: SelectorLabels(p),
			},
		},
	}
}
