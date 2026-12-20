// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

// BuildPodDisruptionBudget creates a PDB with minAvailable: 1 ONLY when replicas >= 2.
// Per Plugin v2 §4.2, PDB is omitted at 1 replica so voluntary drains are never deadlocked.
func BuildPodDisruptionBudget(p *mmv2alpha1.MattermostPlugin) *policyv1.PodDisruptionBudget {
	if p.EffectiveReplicas() < 2 {
		return nil
	}

	minAvailable := intstr.FromInt32(1)
	return &policyv1.PodDisruptionBudget{
		ObjectMeta: metav1.ObjectMeta{
			Name:      mmv2alpha1.ResourceName(p.Spec.PluginID),
			Namespace: p.Namespace,
			Labels:    ResourceLabels(p),
		},
		Spec: policyv1.PodDisruptionBudgetSpec{
			MinAvailable: &minAvailable,
			Selector: &metav1.LabelSelector{
				MatchLabels: SelectorLabels(p),
			},
		},
	}
}
