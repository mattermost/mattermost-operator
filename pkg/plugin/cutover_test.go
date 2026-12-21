// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

func TestValidateClosedGuardReplicas(t *testing.T) {
	p := samplePlugin("com.mattermost.boardsv2")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	p.Spec.HasClosedGuard = true
	p.Spec.Replicas = int32Ptr(1)
	assert.ErrorContains(t, ValidateClosedGuardReplicas(p), "replicas >= 2")

	p.Spec.Replicas = int32Ptr(2)
	assert.NoError(t, ValidateClosedGuardReplicas(p))
}

func TestEvaluateCutover(t *testing.T) {
	p := samplePlugin("com.mattermost.boardsv2")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	p.Spec.Replicas = int32Ptr(2)
	p.Spec.Cutover = &mmv2alpha1.PluginCutoverSpec{Enabled: true}

	// 1. Predeploying while remote replicas are not yet ready: keeps inProcess + SkipDeactivate.
	s1 := EvaluateCutover(p, 1)
	require.NotNil(t, s1)
	assert.Equal(t, mmv2alpha1.CutoverPhasePredeploying, s1.Phase)
	assert.Equal(t, mmv2alpha1.PluginPlacementInProcess, s1.ActivePlacement)
	assert.True(t, s1.SkipDeactivateOnPlacementMigration)

	// 2. Once 2/2 remote replicas are ready: flips ActivePlacement to remote.
	s2 := EvaluateCutover(p, 2)
	assert.Equal(t, mmv2alpha1.CutoverPhaseActive, s2.Phase)
	assert.Equal(t, mmv2alpha1.PluginPlacementRemote, s2.ActivePlacement)
	assert.False(t, s2.SkipDeactivateOnPlacementMigration)

	// 3. Rollback flips immediately back to inProcess.
	p.Spec.Cutover.Rollback = true
	s3 := EvaluateCutover(p, 2)
	assert.Equal(t, mmv2alpha1.CutoverPhaseRollingBack, s3.Phase)
	assert.Equal(t, mmv2alpha1.PluginPlacementInProcess, s3.ActivePlacement)
	assert.True(t, s3.SkipDeactivateOnPlacementMigration)
}
