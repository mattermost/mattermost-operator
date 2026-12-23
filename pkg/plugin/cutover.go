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
