// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

// BuildHeadlessService constructs the headless Service (ClusterIP: None) for Core's
// EndpointSlice watcher and DNS fallback.
func BuildHeadlessService(p *mmv2alpha1.MattermostPlugin) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      mmv2alpha1.ResourceName(p.Spec.PluginID),
			Namespace: p.Namespace,
			Labels:    ResourceLabels(p),
		},
		Spec: corev1.ServiceSpec{
			ClusterIP:                corev1.ClusterIPNone,
			PublishNotReadyAddresses: false,
			Selector:                 SelectorLabels(p),
			Ports: []corev1.ServicePort{
				{
					Name:       "mtls",
					Port:       PortMTLS,
					TargetPort: intstr.FromInt32(PortMTLS),
					Protocol:   corev1.ProtocolTCP,
				},
				{
					Name:       "metrics",
					Port:       PortMetrics,
					TargetPort: intstr.FromInt32(PortMetrics),
					Protocol:   corev1.ProtocolTCP,
				},
			},
		},
	}
}

// BuildCoreGatewayService constructs the internal headless Service (mm-core-gateway)
// targeting the parent Mattermost installation's Core pods on port 8444.
func BuildCoreGatewayService(mm *mmv1beta.Mattermost) *corev1.Service {
	labels := mmv1beta.MattermostResourceLabels(mm.Name)
	labels[LabelAppComponent] = "core-gateway"
	labels[LabelAppManagedBy] = "mattermost-operator"

	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      mmv2alpha1.CoreGatewayServiceName,
			Namespace: mm.Namespace,
			Labels:    labels,
		},
		Spec: corev1.ServiceSpec{
			ClusterIP:                corev1.ClusterIPNone,
			PublishNotReadyAddresses: false,
			Selector:                 mmv1beta.MattermostSelectorLabels(mm.Name),
			Ports: []corev1.ServicePort{
				{
					Name:       "gateway",
					Port:       PortCoreGateway,
					TargetPort: intstr.FromInt32(PortCoreGateway),
					Protocol:   corev1.ProtocolTCP,
				},
			},
		},
	}
}
