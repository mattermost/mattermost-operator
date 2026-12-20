// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package mattermostplugin

import (
	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

var (
	pluginApprovalPendingGauge = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "mm_plugin_approval_pending",
			Help: "1 if the MattermostPlugin rollout is blocked awaiting GitOps permissions/capability approval (Plugin v2 §2.5).",
		},
		[]string{"namespace", "plugin_id"},
	)

	pluginSkewRejectedGauge = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "mm_plugin_skew_rejected",
			Help: "1 if a Mode 2 plugin-runner rollout is rejected due to Core server SHA or bridge schema skew.",
		},
		[]string{"namespace", "plugin_id"},
	)

	pluginRotationStalledGauge = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "mm_plugin_rotation_stalled",
			Help: "1 if a paired-role DB rotation has exceeded the 20-minute convergence grace window.",
		},
		[]string{"namespace", "plugin_id"},
	)

	pluginReadyReplicasGauge = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "mm_plugin_ready_replicas",
			Help: "Number of ready plugin pod replicas observed by the Operator.",
		},
		[]string{"namespace", "plugin_id"},
	)
)

func init() {
	ctrlmetrics.Registry.MustRegister(
		pluginApprovalPendingGauge,
		pluginSkewRejectedGauge,
		pluginRotationStalledGauge,
		pluginReadyReplicasGauge,
	)
}

func recordPluginMetrics(p *mmv2alpha1.MattermostPlugin) {
	labels := prometheus.Labels{
		"namespace": p.Namespace,
		"plugin_id": p.Spec.PluginID,
	}

	approvalVal := 0.0
	if p.Status.State == mmv2alpha1.PluginStateApprovalRequired {
		approvalVal = 1.0
	}
	pluginApprovalPendingGauge.With(labels).Set(approvalVal)

	skewVal := 0.0
	if p.Status.State == mmv2alpha1.PluginStateSkewRejected {
		skewVal = 1.0
	}
	pluginSkewRejectedGauge.With(labels).Set(skewVal)

	stalledVal := 0.0
	if cond := meta.FindStatusCondition(p.Status.Conditions, ConditionRotationStalled); cond != nil && cond.Status == metav1.ConditionTrue {
		stalledVal = 1.0
	}
	pluginRotationStalledGauge.With(labels).Set(stalledVal)

	pluginReadyReplicasGauge.With(labels).Set(float64(p.Status.ReadyReplicas))
}
