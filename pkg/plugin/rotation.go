// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

const (
	// DefaultMaxConnCeiling is 32 so that Weave's budget of 24 passes.
	DefaultMaxConnCeiling int32 = 32

	// RotationGraceWindow is how long a rotation may stay overlapping before it is marked stalled.
	RotationGraceWindow = 20 * time.Minute

	ProvisionerActionEnsure  = "ensure"
	ProvisionerActionRotate  = "rotate"
	ProvisionerActionDisable = "disable"
)

// ValidateDatabaseBudget checks the connection budget and DSN source before rollout.
// Budgets above the ceiling are rejected rather than clamped.
func ValidateDatabaseBudget(p *mmv2alpha1.MattermostPlugin) error {
	if !p.RequiresDatabase() {
		return nil
	}

	if p.Spec.Database.ExistingSecret != "" && p.Spec.Database.RotationGeneration > 0 {
		return fmt.Errorf("database rotation is refused for pre-provisioned existingSecret %q (Opt-Out Path 1)", p.Spec.Database.ExistingSecret)
	}

	if p.Spec.Database.ExternalDsnSecret != "" && p.EffectiveDatabaseTier() != mmv2alpha1.PluginDatabaseTierOwnTables {
		return fmt.Errorf("database.externalDsnSecret is only permitted when database.tier is own_tables")
	}

	budget := p.Spec.Database.MaxOpenConns
	if budget <= 0 {
		return nil
	}

	ceiling := p.Spec.Database.MaxConnCeiling
	if ceiling <= 0 {
		ceiling = DefaultMaxConnCeiling
	}
	if budget > ceiling {
		return fmt.Errorf("database.maxOpenConns (%d) exceeds ceiling (%d); budgets above ceiling are rejected, not clamped", budget, ceiling)
	}

	maxRep := p.EffectiveMaxReplicas()
	if maxRep > budget/2 {
		return fmt.Errorf("maxReplicas (%d) exceeds database.maxOpenConns/2 (%d); each replica requires at least 2 connections", maxRep, budget/2)
	}
	return nil
}

// NextSlot alternates between paired login slots "a" and "b".
func NextSlot(activeSlot string) string {
	if activeSlot == "b" {
		return "a"
	}
	return "b"
}

// RotationDecision captures the next state and Job action produced by EvaluateRotation.
type RotationDecision struct {
	NextStatus mmv2alpha1.PluginDatabaseStatus
	JobAction  string // "", "rotate", or "disable"
	JobSlot    string
	JobGen     int64
	Stalled    bool
	StallMsg   string
}

// EvaluateRotation runs the paired-role rotation state machine
// (idle -> overlapping -> converged -> idle) kept in CR status.
func EvaluateRotation(
	p *mmv2alpha1.MattermostPlugin,
	cur mmv2alpha1.PluginDatabaseStatus,
	rotateJobSucceeded bool,
	disableJobSucceeded bool,
	replicasConverged bool,
	now time.Time,
) RotationDecision {
	next := cur
	if next.ActiveSlot == "" {
		next.ActiveSlot = "a"
	}
	if next.DSNGeneration <= 0 {
		next.DSNGeneration = 1
	}
	if next.RotationState == "" {
		next.RotationState = mmv2alpha1.RotationStateIdle
	}

	targetGen := p.Spec.Database.RotationGeneration

	switch next.RotationState {
	case mmv2alpha1.RotationStateIdle:
		if targetGen > next.DSNGeneration && !p.Spec.Database.RotationAbort {
			inactive := NextSlot(next.ActiveSlot)
			started := metav1.NewTime(now)
			next.RotationState = mmv2alpha1.RotationStateOverlapping
			next.InactiveSlot = inactive
			next.RotationStartedAt = &started
			next.DisableJobName = ""
			return RotationDecision{
				NextStatus: next,
				JobAction:  ProvisionerActionRotate,
				JobSlot:    inactive,
				JobGen:     targetGen,
			}
		}
		return RotationDecision{NextStatus: next}

	case mmv2alpha1.RotationStateOverlapping:
		inactive := next.InactiveSlot
		if inactive == "" {
			inactive = NextSlot(next.ActiveSlot)
			next.InactiveSlot = inactive
		}
		if targetGen <= next.DSNGeneration {
			targetGen = next.DSNGeneration + 1
		}

		if p.Spec.Database.RotationAbort {
			next.RotationState = mmv2alpha1.RotationStateIdle
			next.InactiveSlot = ""
			next.RotationStartedAt = nil
			return RotationDecision{
				NextStatus: next,
				JobAction:  ProvisionerActionDisable,
				JobSlot:    inactive,
				JobGen:     targetGen,
			}
		}

		if rotateJobSucceeded && (replicasConverged || p.Spec.Database.RotationEmergency) {
			next.RotationState = mmv2alpha1.RotationStateConverged
			return RotationDecision{
				NextStatus: next,
				JobAction:  ProvisionerActionDisable,
				JobSlot:    next.ActiveSlot,
				JobGen:     targetGen,
			}
		}

		decision := RotationDecision{
			NextStatus: next,
			JobAction:  ProvisionerActionRotate,
			JobSlot:    inactive,
			JobGen:     targetGen,
		}
		// A stalled rotation only alerts: the old slot is never dropped early.
		if next.RotationStartedAt != nil && now.Sub(next.RotationStartedAt.Time) > RotationGraceWindow {
			decision.Stalled = true
			decision.StallMsg = fmt.Sprintf("paired-role rotation exceeded %s grace window in overlapping state; old slot %q kept active",
				RotationGraceWindow, next.ActiveSlot)
		}
		return decision

	case mmv2alpha1.RotationStateConverged:
		if targetGen <= next.DSNGeneration {
			targetGen = next.DSNGeneration + 1
		}
		if disableJobSucceeded {
			if next.InactiveSlot != "" {
				next.ActiveSlot = next.InactiveSlot
			} else {
				next.ActiveSlot = NextSlot(next.ActiveSlot)
			}
			next.InactiveSlot = ""
			next.DSNGeneration = targetGen
			next.RotationStartedAt = nil
			next.RotationState = mmv2alpha1.RotationStateIdle
			return RotationDecision{NextStatus: next}
		}
		return RotationDecision{
			NextStatus: next,
			JobAction:  ProvisionerActionDisable,
			JobSlot:    next.ActiveSlot,
			JobGen:     targetGen,
		}
	}

	return RotationDecision{NextStatus: next}
}
