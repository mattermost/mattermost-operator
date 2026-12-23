// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"testing"

	"github.com/stretchr/testify/assert"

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
