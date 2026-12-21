// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"fmt"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

// ValidateClosedGuardReplicas requires 2+ replicas for closed native guards so a single
// pod restart never fail-closes guarded channels.
func ValidateClosedGuardReplicas(p *mmv2alpha1.MattermostPlugin) error {
	if p.EffectiveRuntime() == mmv2alpha1.PluginRuntimeNative && p.Spec.HasClosedGuard && p.EffectiveReplicas() < 2 {
		return fmt.Errorf("closed Mode 4 guard plugin requires replicas >= 2 (got %d)", p.EffectiveReplicas())
	}
	return nil
}

// EvaluateCutover computes the live in-process to remote cutover state. While predeploying
// or rolling back, Core keeps the plugin in-process and must not deactivate it.
func EvaluateCutover(p *mmv2alpha1.MattermostPlugin, readyReplicas int32) *mmv2alpha1.PluginCutoverStatus {
	if p.Spec.Cutover == nil || !p.Spec.Cutover.Enabled {
		return &mmv2alpha1.PluginCutoverStatus{
			Phase:           mmv2alpha1.CutoverPhaseIdle,
			ActivePlacement: p.EffectivePlacement(),
		}
	}

	if p.Spec.Cutover.Rollback {
		return &mmv2alpha1.PluginCutoverStatus{
			Phase:                              mmv2alpha1.CutoverPhaseRollingBack,
			ActivePlacement:                    mmv2alpha1.PluginPlacementInProcess,
			SkipDeactivateOnPlacementMigration: true,
		}
	}

	if readyReplicas >= p.EffectiveReplicas() && readyReplicas > 0 {
		return &mmv2alpha1.PluginCutoverStatus{
			Phase:                              mmv2alpha1.CutoverPhaseActive,
			ActivePlacement:                    mmv2alpha1.PluginPlacementRemote,
			SkipDeactivateOnPlacementMigration: false,
		}
	}

	return &mmv2alpha1.PluginCutoverStatus{
		Phase:                              mmv2alpha1.CutoverPhasePredeploying,
		ActivePlacement:                    mmv2alpha1.PluginPlacementInProcess,
		SkipDeactivateOnPlacementMigration: true,
	}
}
