// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

const (
	// CapabilityDBSharedRole is the Critical capability required for the discouraged shared-role fallback.
	CapabilityDBSharedRole = "db:shared_role"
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

// ValidateDigestPinned validates the bundle URL and digest, and requires native runtime images
// to be pinned by @sha256: unless spec.allowUnpinnedImage is set.
func ValidateDigestPinned(p *mmv2alpha1.MattermostPlugin) error {
	if bundle := p.Spec.Bundle; bundle != nil {
		if strings.TrimSpace(bundle.BundleURL) == "" {
			return fmt.Errorf("spec.bundle.bundleURL must not be empty")
		}
		if !sha256HexRe.MatchString(bundle.BundleSHA256) {
			return fmt.Errorf("spec.bundle.bundleSHA256 %q must be a 64-character lowercase hex SHA-256 digest", bundle.BundleSHA256)
		}
		if p.Spec.Image == "" {
			return nil
		}
	} else if strings.TrimSpace(p.Spec.Image) == "" {
		return fmt.Errorf("either spec.image or spec.bundle must be specified")
	}

	if p.EffectiveRuntime() == mmv2alpha1.PluginRuntimeNative && !p.Spec.AllowUnpinnedImage && !sha256DigestRe.MatchString(p.Spec.Image) {
		return fmt.Errorf("mode 4 (runtime: native) image %q must be digest-pinned with @sha256:<64-hex>", p.Spec.Image)
	}
	return nil
}

// ValidateConsent checks GitOps approval requirements.
// Returns a non-empty reason string when rollout must be blocked with State=ApprovalRequired.
func ValidateConsent(p *mmv2alpha1.MattermostPlugin) string {
	ack := p.Spec.AcknowledgedCapabilities
	var missing []string
	if p.Spec.Database.SharedRoleOptIn && !slices.Contains(ack, CapabilityDBSharedRole) {
		missing = append(missing, CapabilityDBSharedRole)
	}
	if p.EffectiveRuntime() == mmv2alpha1.PluginRuntimeRunner && p.Spec.Database.LegacySharedOptIn && !slices.Contains(ack, CapabilityLegacySharedDB) {
		missing = append(missing, CapabilityLegacySharedDB)
	}

	if len(missing) > 0 {
		return fmt.Sprintf("missing required acknowledgedCapabilities: %s", strings.Join(missing, ", "))
	}

	// GitOps native plugins have no Console consent step, so the CR must carry the approved hash.
	configSource := cmp.Or(p.Spec.ConfigSource, mmv2alpha1.PluginConfigSourceCR)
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
