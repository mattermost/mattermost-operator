// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"fmt"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

// ValidateClosedGuardReplicas enforces Plugin v2 §4.2 preflight: closed Mode 4 guards
// require replicas >= 2 so a single pod restart never fail-closes guarded channels.
func ValidateClosedGuardReplicas(p *mmv2alpha1.MattermostPlugin) error {
	if p.EffectiveRuntime() == mmv2alpha1.PluginRuntimeNative && p.Spec.HasClosedGuard && p.EffectiveReplicas() < 2 {
		return fmt.Errorf("closed Mode 4 guard plugin requires replicas >= 2 (got %d)", p.EffectiveReplicas())
	}
	return nil
}

// EvaluateCutover runs the live Mode 1 -> Mode 2/4 cutover & rollback state machine (§4.2):
//   - Rollback=true -> immediately flips ActivePlacement to inProcess (phase=rolling_back).
//   - Enabled=true & remote replicas not yet ready -> predeploying (keeps ActivePlacement=inProcess
//     and sets SkipDeactivateOnPlacementMigration=true so Core suppresses Mode 1 OnDeactivate).
//   - Enabled=true & remote replicas ready -> active (flips ActivePlacement=remote).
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
