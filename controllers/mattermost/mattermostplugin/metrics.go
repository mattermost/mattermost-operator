// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package mattermostplugin

import (
	"github.com/prometheus/client_golang/prometheus"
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
		pluginReadyReplicasGauge,
	)
}

func recordPluginMetrics(p *mmv2alpha1.MattermostPlugin) {
	labels := prometheus.Labels{
		"namespace": p.Namespace,
		"plugin_id": p.Spec.PluginID,
	}

	approvalPending := 0.0
	if p.Status.State == mmv2alpha1.PluginStateApprovalRequired {
		approvalPending = 1
	}
	pluginApprovalPendingGauge.With(labels).Set(approvalPending)
	pluginReadyReplicasGauge.With(labels).Set(float64(p.Status.ReadyReplicas))
}
