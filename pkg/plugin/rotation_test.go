// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

func TestValidateDatabaseBudget(t *testing.T) {
	p := samplePlugin("com.mattermost.weave")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	p.Spec.Database.Access = mmv2alpha1.PluginDatabaseAccessOwnTables
	p.Spec.Replicas = int32Ptr(2)
	p.Spec.MaxReplicas = int32Ptr(4)

	// Weave's 24 passes default ceiling 32 and maxReplicas (4) <= 24/2 (12).
	p.Spec.Database.MaxOpenConns = 24
	assert.NoError(t, ValidateDatabaseBudget(p))

	// Over ceiling (33 > 32) is rejected explicitly, never silently clamped.
	p.Spec.Database.MaxOpenConns = 33
	assert.ErrorContains(t, ValidateDatabaseBudget(p), "exceeds ceiling")

	// maxReplicas > maxOpenConns/2 is rejected.
	p.Spec.Database.MaxOpenConns = 6
	p.Spec.MaxReplicas = int32Ptr(4)
	assert.ErrorContains(t, ValidateDatabaseBudget(p), "exceeds database.maxOpenConns/2")

	// Rotation on pre-provisioned existingSecret is refused.
	p.Spec.Database.MaxOpenConns = 20
	p.Spec.Database.ExistingSecret = "dba-weave-secret"
	p.Spec.Database.RotationGeneration = 2
	assert.ErrorContains(t, ValidateDatabaseBudget(p), "refused for pre-provisioned existingSecret")
}

func TestRotationStateMachine(t *testing.T) {
	t0 := time.Now().UTC().Truncate(time.Second)
	p := samplePlugin("com.mattermost.weave")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	p.Spec.Database.Access = mmv2alpha1.PluginDatabaseAccessOwnTables
	p.Spec.Database.RotationGeneration = 2

	cur := mmv2alpha1.PluginDatabaseStatus{
		RotationState: mmv2alpha1.RotationStateIdle,
		ActiveSlot:    "a",
		DSNGeneration: 1,
	}

	// 1. idle -> overlapping (triggers rotate job on inactive slot "b").
	d := EvaluateRotation(p, cur, false, false, false, t0)
	assert.Equal(t, mmv2alpha1.RotationStateOverlapping, d.NextStatus.RotationState)
	assert.Equal(t, "b", d.NextStatus.InactiveSlot)
	assert.Equal(t, ProvisionerActionRotate, d.JobAction)
	assert.Equal(t, "b", d.JobSlot)
	assert.False(t, d.Stalled)

	// 2. Exceeding 20m grace window without convergence stays in overlapping and flags Stalled.
	dStall := EvaluateRotation(p, d.NextStatus, true, false, false, t0.Add(21*time.Minute))
	assert.Equal(t, mmv2alpha1.RotationStateOverlapping, dStall.NextStatus.RotationState)
	assert.True(t, dStall.Stalled)
	assert.Contains(t, dStall.StallMsg, "20m0s")

	// 3. Replicas converge -> overlapping -> converged (triggers disable job on old slot "a").
	dConv := EvaluateRotation(p, d.NextStatus, true, false, true, t0.Add(5*time.Minute))
	assert.Equal(t, mmv2alpha1.RotationStateConverged, dConv.NextStatus.RotationState)
	assert.Equal(t, ProvisionerActionDisable, dConv.JobAction)
	assert.Equal(t, "a", dConv.JobSlot)

	// 4. Disable job succeeds -> converged -> idle, activeSlot flips to "b", dsnGeneration=2.
	dDone := EvaluateRotation(p, dConv.NextStatus, true, true, true, t0.Add(6*time.Minute))
	assert.Equal(t, mmv2alpha1.RotationStateIdle, dDone.NextStatus.RotationState)
	assert.Equal(t, "b", dDone.NextStatus.ActiveSlot)
	assert.Empty(t, dDone.NextStatus.InactiveSlot)
	assert.Equal(t, int64(2), dDone.NextStatus.DSNGeneration)

	// 5. --abort reverts overlapping back to idle and disables inactive slot.
	pAbort := p.DeepCopy()
	pAbort.Spec.Database.RotationAbort = true
	dAbort := EvaluateRotation(pAbort, d.NextStatus, false, false, false, t0.Add(2*time.Minute))
	assert.Equal(t, mmv2alpha1.RotationStateIdle, dAbort.NextStatus.RotationState)
	assert.Equal(t, "a", dAbort.NextStatus.ActiveSlot)
	assert.Equal(t, ProvisionerActionDisable, dAbort.JobAction)
	assert.Equal(t, "b", dAbort.JobSlot)

	// 6. --emergency advances overlapping -> converged without waiting for convergence.
	pEmerg := p.DeepCopy()
	pEmerg.Spec.Database.RotationEmergency = true
	dEmerg := EvaluateRotation(pEmerg, d.NextStatus, true, false, false, t0.Add(1*time.Minute))
	require.Equal(t, mmv2alpha1.RotationStateConverged, dEmerg.NextStatus.RotationState)
	assert.Equal(t, ProvisionerActionDisable, dEmerg.JobAction)
	assert.Equal(t, "a", dEmerg.JobSlot)
}
