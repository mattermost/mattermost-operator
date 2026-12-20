// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

const defaultHPACPUUtilization int32 = 75

// BuildHPA constructs an autoscaling/v2 HorizontalPodAutoscaler for the plugin Deployment.
// Returns nil when spec.autoscaling is disabled. Scale-to-zero (minReplicas: 0) is forbidden.
func BuildHPA(p *mmv2alpha1.MattermostPlugin) *autoscalingv2.HorizontalPodAutoscaler {
	if p.Spec.Autoscaling == nil || !p.Spec.Autoscaling.Enabled {
		return nil
	}

	minRep := p.EffectiveReplicas()
	if p.Spec.Autoscaling.MinReplicas != nil && *p.Spec.Autoscaling.MinReplicas >= 1 {
		minRep = *p.Spec.Autoscaling.MinReplicas
	}
	maxRep := p.Spec.Autoscaling.MaxReplicas
	if maxRep < minRep {
		maxRep = minRep
	}

	metrics := p.Spec.Autoscaling.CustomMetrics
	if len(metrics) == 0 {
		targetCPU := defaultHPACPUUtilization
		if p.Spec.Autoscaling.TargetCPUUtilizationPercentage != nil && *p.Spec.Autoscaling.TargetCPUUtilizationPercentage > 0 {
			targetCPU = *p.Spec.Autoscaling.TargetCPUUtilizationPercentage
		}
		metrics = []autoscalingv2.MetricSpec{
			{
				Type: autoscalingv2.ResourceMetricSourceType,
				Resource: &autoscalingv2.ResourceMetricSource{
					Name: corev1.ResourceCPU,
					Target: autoscalingv2.MetricTarget{
						Type:               autoscalingv2.UtilizationMetricType,
						AverageUtilization: &targetCPU,
					},
				},
			},
		}
	}

	resName := mmv2alpha1.ResourceName(p.Spec.PluginID)
	return &autoscalingv2.HorizontalPodAutoscaler{
		ObjectMeta: metav1.ObjectMeta{
			Name:      resName,
			Namespace: p.Namespace,
			Labels:    ResourceLabels(p),
		},
		Spec: autoscalingv2.HorizontalPodAutoscalerSpec{
			ScaleTargetRef: autoscalingv2.CrossVersionObjectReference{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       resName,
			},
			MinReplicas: &minRep,
			MaxReplicas: maxRep,
			Metrics:     metrics,
		},
	}
}
