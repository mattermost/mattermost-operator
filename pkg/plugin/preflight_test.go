// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

func TestValidateDigestPinned(t *testing.T) {
	validDigest := "mattermost/plugin-weave@sha256:" + strings.Repeat("a", 64)

	p := samplePlugin("com.mattermost.weave")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	p.Spec.Image = "mattermost/plugin-weave:v2.0.0"
	assert.Error(t, ValidateDigestPinned(p))

	p.Spec.AllowUnpinnedImage = true
	assert.NoError(t, ValidateDigestPinned(p))

	p.Spec.AllowUnpinnedImage = false
	p.Spec.Image = validDigest
	assert.NoError(t, ValidateDigestPinned(p))

	// Mode 2 runner does not require @sha256: pinning.
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeRunner
	p.Spec.Image = "mattermost/plugin-runner:v10.0.0"
	assert.NoError(t, ValidateDigestPinned(p))

	// Neither image nor bundle must be rejected.
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	p.Spec.Image = ""
	p.Spec.Bundle = nil
	assert.Error(t, ValidateDigestPinned(p))

	// Valid spec.bundle satisfies Mode 4 source pinning without spec.image.
	p.Spec.Bundle = &mmv2alpha1.PluginBundleSource{
		BundleURL:    "https://mm-core-gateway.mattermost.svc:8444/v2/operator/bundles/demo",
		BundleSHA256: strings.Repeat("a", 64),
	}
	assert.NoError(t, ValidateDigestPinned(p))

	// Invalid bundle SHA256 or empty URL must be rejected.
	p.Spec.Bundle.BundleSHA256 = "not-a-sha256"
	assert.Error(t, ValidateDigestPinned(p))

	p.Spec.Bundle.BundleSHA256 = strings.Repeat("a", 64)
	p.Spec.Bundle.BundleURL = ""
	assert.Error(t, ValidateDigestPinned(p))
}

func TestValidateConsent(t *testing.T) {
	validHash := strings.Repeat("b", 64)

	// Mode 2 default runner with tier: none requires no extra consent.
	p := samplePlugin("github")
	assert.Empty(t, ValidateConsent(p))

	// Mode 4 GitOps requires permissionsSha256.
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	assert.Contains(t, ValidateConsent(p), "permissionsSha256")

	p.Spec.PermissionsSHA256 = "not-a-hash"
	assert.Contains(t, ValidateConsent(p), "64-character lowercase hex")

	p.Spec.PermissionsSHA256 = validHash
	assert.Empty(t, ValidateConsent(p))

	// Critical DB tiers require explicit acknowledgement.
	p.Spec.Database.Tier = mmv2alpha1.PluginDatabaseTierAllTables
	assert.Contains(t, ValidateConsent(p), CapabilityDBAllTables)

	p.Spec.AcknowledgedCapabilities = []string{CapabilityDBAllTables}
	assert.Empty(t, ValidateConsent(p))

	// Discouraged shared-role fallback requires db:shared_role acknowledgement.
	p.Spec.Database.Tier = mmv2alpha1.PluginDatabaseTierOwnTables
	p.Spec.Database.SharedRoleOptIn = true
	assert.Contains(t, ValidateConsent(p), CapabilityDBSharedRole)

	p.Spec.AcknowledgedCapabilities = []string{CapabilityDBSharedRole}
	assert.Empty(t, ValidateConsent(p))
}
