// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"fmt"
	"regexp"
	"strings"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

const (
	// CapabilityDBSharedRole is the Critical capability required for the discouraged shared-role fallback.
	CapabilityDBSharedRole = "db:shared_role"
	// CapabilityDBAllTables is the Critical capability required for Tier 2b all_tables access.
	CapabilityDBAllTables = "db:all_tables"
	// CapabilityDBComplianceViews is the Critical capability required for Tier 2a compliance_views access.
	CapabilityDBComplianceViews = "db:compliance_views"
	// CapabilityLegacySharedDB is the Critical capability required for Mode 2 legacySharedOptIn.
	CapabilityLegacySharedDB = "db:legacy_shared"

	// AnnotationSharedDBSecretVersion annotates the PodTemplate when mirroring Core's DB Secret
	// to remote shared-role pods so Core secret rotations trigger a clean rolling restart.
	AnnotationSharedDBSecretVersion = "mattermost.com/shared-db-secret-version"
)

var (
	sha256DigestRe = regexp.MustCompile(`@sha256:[a-f0-9]{64}$`)
	sha256HexRe    = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

// ValidateDigestPinned enforces @sha256: digest pinning on Mode 4 (runtime: native) OCI images
// per Plugin v2 §3.4 & §4.2, unless spec.allowUnpinnedImage is explicitly set for dev.
// When spec.bundle is configured, it validates BundleURL and 64-hex BundleSHA256 instead.
func ValidateDigestPinned(p *mmv2alpha1.MattermostPlugin) error {
	if p.Spec.Bundle != nil {
		if strings.TrimSpace(p.Spec.Bundle.BundleURL) == "" {
			return fmt.Errorf("spec.bundle.bundleURL must not be empty")
		}
		if !sha256HexRe.MatchString(p.Spec.Bundle.BundleSHA256) {
			return fmt.Errorf("spec.bundle.bundleSHA256 %q must be a 64-character lowercase hex SHA-256 digest", p.Spec.Bundle.BundleSHA256)
		}
		if p.Spec.Image != "" && p.EffectiveRuntime() == mmv2alpha1.PluginRuntimeNative && !p.Spec.AllowUnpinnedImage {
			if !sha256DigestRe.MatchString(p.Spec.Image) {
				return fmt.Errorf("mode 4 (runtime: native) image %q must be digest-pinned with @sha256:<64-hex>", p.Spec.Image)
			}
		}
		return nil
	}

	if strings.TrimSpace(p.Spec.Image) == "" {
		return fmt.Errorf("either spec.image or spec.bundle must be specified")
	}
	if p.EffectiveRuntime() != mmv2alpha1.PluginRuntimeNative || p.Spec.AllowUnpinnedImage {
		return nil
	}
	if !sha256DigestRe.MatchString(p.Spec.Image) {
		return fmt.Errorf("mode 4 (runtime: native) image %q must be digest-pinned with @sha256:<64-hex>", p.Spec.Image)
	}
	return nil
}

// ValidateConsent checks GitOps approval requirements per Plugin v2 §2.5.
// Returns a non-empty reason string when rollout must be blocked with State=ApprovalRequired.
func ValidateConsent(p *mmv2alpha1.MattermostPlugin) string {
	ack := make(map[string]struct{}, len(p.Spec.AcknowledgedCapabilities))
	for _, capName := range p.Spec.AcknowledgedCapabilities {
		ack[capName] = struct{}{}
	}

	var missing []string
	if p.Spec.Database.SharedRoleOptIn {
		if _, ok := ack[CapabilityDBSharedRole]; !ok {
			missing = append(missing, CapabilityDBSharedRole)
		}
	}
	if p.EffectiveRuntime() == mmv2alpha1.PluginRuntimeRunner && p.Spec.Database.LegacySharedOptIn {
		if _, ok := ack[CapabilityLegacySharedDB]; !ok {
			missing = append(missing, CapabilityLegacySharedDB)
		}
	}
	switch p.EffectiveDatabaseTier() {
	case mmv2alpha1.PluginDatabaseTierAllTables:
		if _, ok := ack[CapabilityDBAllTables]; !ok {
			missing = append(missing, CapabilityDBAllTables)
		}
	case mmv2alpha1.PluginDatabaseTierComplianceViews:
		if _, ok := ack[CapabilityDBComplianceViews]; !ok {
			missing = append(missing, CapabilityDBComplianceViews)
		}
	}

	if len(missing) > 0 {
		return fmt.Sprintf("missing required acknowledgedCapabilities: %s", strings.Join(missing, ", "))
	}

	// GitOps Mode 4 plugins must specify a valid 64-char sha256 permissions hash.
	configSource := p.Spec.ConfigSource
	if configSource == "" {
		configSource = mmv2alpha1.PluginConfigSourceCR
	}
	if p.EffectiveRuntime() == mmv2alpha1.PluginRuntimeNative && configSource == mmv2alpha1.PluginConfigSourceCR {
		if p.Spec.PermissionsSHA256 == "" {
			return "GitOps Mode 4 plugin requires spec.permissionsSha256"
		}
		if !sha256HexRe.MatchString(p.Spec.PermissionsSHA256) {
			return fmt.Sprintf("spec.permissionsSha256 %q must be a 64-character lowercase hex SHA-256 digest", p.Spec.PermissionsSHA256)
		}
	}

	return ""
}
