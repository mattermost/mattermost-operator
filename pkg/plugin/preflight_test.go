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

	// Mode 2 default runner requires no extra consent.
	p := samplePlugin("github")
	assert.Empty(t, ValidateConsent(p))

	// Mode 4 GitOps requires permissionsSha256.
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	assert.Contains(t, ValidateConsent(p), "permissionsSha256")

	p.Spec.PermissionsSHA256 = "not-a-hash"
	assert.Contains(t, ValidateConsent(p), "64-character lowercase hex")

	p.Spec.PermissionsSHA256 = validHash
	assert.Empty(t, ValidateConsent(p))

	// spec.privilegedApproved gates all_tables in the reconciler.
	p.Spec.Database.Access = mmv2alpha1.PluginDatabaseAccessAllTables
	assert.Empty(t, ValidateConsent(p))
}

func TestValidateDatabaseAccess(t *testing.T) {
	p := samplePlugin("github")
	assert.NoError(t, ValidateDatabaseAccess(p))
	p.Spec.Database.Access = mmv2alpha1.PluginDatabaseAccessAllTables
	assert.NoError(t, ValidateDatabaseAccess(p))
	p.Spec.Database.Access = mmv2alpha1.PluginDatabaseAccessOwnTables
	assert.ErrorContains(t, ValidateDatabaseAccess(p), "requires runtime native")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	assert.NoError(t, ValidateDatabaseAccess(p))
}

func TestPrivilegedReason(t *testing.T) {
	const native, runner = mmv2alpha1.PluginRuntimeNative, mmv2alpha1.PluginRuntimeRunner
	for name, tc := range map[string]struct {
		runtime    mmv2alpha1.PluginRuntime
		access     mmv2alpha1.PluginDatabaseAccess
		placement  mmv2alpha1.PluginPlacement
		scopes     string
		hooks      []string
		privileged bool
	}{
		"native":                 {runtime: native, scopes: "posts:read"},
		"native own_tables":      {runtime: native, access: mmv2alpha1.PluginDatabaseAccessOwnTables},
		"native all_tables":      {runtime: native, access: mmv2alpha1.PluginDatabaseAccessAllTables, privileged: true},
		"native bypass scope":    {runtime: native, scopes: "posts:read,files:read_all_bypass_membership", privileged: true},
		"native db scope":        {runtime: native, scopes: `["db:privileged"]`, privileged: true},
		"native login hook":      {runtime: native, hooks: []string{"UserHasLoggedIn", "UserWillLogIn"}, privileged: true},
		"native other hook":      {runtime: native, hooks: []string{"UserHasLoggedIn"}},
		"runner":                 {runtime: runner, privileged: true},
		"default runtime":        {privileged: true},
		"in process has no pods": {placement: mmv2alpha1.PluginPlacementInProcess},
	} {
		t.Run(name, func(t *testing.T) {
			p := samplePlugin("com.example.demo")
			p.Spec.Runtime = tc.runtime
			p.Spec.Placement = tc.placement
			p.Spec.Database.Access = tc.access
			p.Spec.Hooks = tc.hooks
			p.Annotations = map[string]string{AnnotationAPIScopes: tc.scopes}
			assert.Equal(t, tc.privileged, PrivilegedReason(p) != "")
		})
	}
}

func TestApproval(t *testing.T) {
	hash, otherHash := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for name, tc := range map[string]struct {
		console          bool
		configSource     mmv2alpha1.PluginConfigSource
		runner           bool
		inProcess        bool
		privilegedAck    bool
		hash, coreHash   string
		missing          string
		recordedApproval bool
	}{
		"gitops native":                        {hash: hash, recordedApproval: true},
		"gitops native without hash":           {missing: ReasonConsentRequired},
		"gitops native, console config source": {configSource: mmv2alpha1.PluginConfigSourceConsole, missing: ReasonConsentRequired},
		"gitops runner":                        {runner: true, privilegedAck: true, recordedApproval: true},
		"gitops runner without acknowledgment": {runner: true, missing: ReasonPrivilegedApprovalRequired},
		"in-process runner not acknowledged":   {runner: true, inProcess: true},
		"console native":                       {console: true, hash: hash, coreHash: hash, recordedApproval: true},
		"console native not approved":          {console: true, hash: hash, missing: ReasonNotApprovedByCore},
		"console native, other hash approved":  {console: true, hash: hash, coreHash: otherHash, missing: ReasonPermissionsHashMismatch},
		"console runner":                       {console: true, runner: true, privilegedAck: true, hash: hash, coreHash: hash, recordedApproval: true},
		"console runner not approved":          {console: true, runner: true, privilegedAck: true, hash: hash, missing: ReasonNotApprovedByCore},
	} {
		t.Run(name, func(t *testing.T) {
			p := samplePlugin("com.example.demo")
			p.Spec.PrivilegedApproved = tc.privilegedAck
			p.Spec.PermissionsSHA256 = tc.hash
			p.Spec.ConfigSource = tc.configSource
			if !tc.runner {
				p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
			}
			if tc.inProcess {
				p.Spec.Placement = mmv2alpha1.PluginPlacementInProcess
			}
			if tc.console {
				p.Spec.ConfigSource = mmv2alpha1.PluginConfigSourceConsole
				p.Labels = map[string]string{mmv2alpha1.LabelManagedBy: mmv2alpha1.ManagedByConsole}
			}
			if tc.coreHash != "" {
				p.Annotations = map[string]string{AnnotationCoreApprovedPermissionsSHA256: tc.coreHash}
			}

			reason, _ := MissingApproval(p)
			assert.Equal(t, tc.missing, reason)
			assert.Equal(t, tc.recordedApproval, HasRecordedApproval(p))
		})
	}
}

func TestParseAPIScopes(t *testing.T) {
	for raw, want := range map[string][]string{
		"":                   nil,
		"[]":                 nil,
		`["posts:read"]`:     {"posts:read"},
		"posts:read, kv:own": {"kv:own", "posts:read"},
		`["b", "a", "a"]`:    {"a", "b"},
	} {
		p := samplePlugin("com.example.demo")
		p.Annotations = map[string]string{AnnotationAPIScopes: raw}
		assert.Equal(t, want, parseAPIScopes(p), raw)
	}
}
