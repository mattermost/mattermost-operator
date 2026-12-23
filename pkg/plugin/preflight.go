// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

const (
	// CapabilityLegacySharedDB is the Privileged capability required for Mode 2 legacySharedOptIn.
	CapabilityLegacySharedDB = "db:legacy_shared"
)

// privilegedScopes are the API scopes that Core's risk registry puts in the Privileged tier.
var privilegedScopes = []string{"db:privileged", "db:shared_role", "files:read_all_bypass_membership"}

// privilegedHooks are the hooks that Core's risk registry puts in the Privileged tier.
var privilegedHooks = []string{"UserWillLogIn", "OnSAMLLogin", "ConfigurationWillBeSaved"}

// AnnotationCoreApprovedPermissionsSHA256 is the permissions hash that Core approved. The syncer
// sets it on console-managed plugins and removes it when Core revokes the approval.
const AnnotationCoreApprovedPermissionsSHA256 = "installation.mattermost.com/core-approved-permissions-sha256"

// Reasons for a missing approval.
const (
	ReasonPrivilegedApprovalRequired = "PrivilegedApprovalRequired"
	ReasonConsentRequired            = "ConsentRequired"
	ReasonNotApprovedByCore          = "NotApprovedByCore"
	ReasonPermissionsHashMismatch    = "PermissionsHashMismatch"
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

// ValidateDatabaseAccess refuses own_tables for v1 plugins, whose tables are always in Core's schema.
func ValidateDatabaseAccess(p *mmv2alpha1.MattermostPlugin) error {
	if p.EffectiveRuntime() == mmv2alpha1.PluginRuntimeRunner && p.Spec.Database.Access == mmv2alpha1.PluginDatabaseAccessOwnTables {
		return fmt.Errorf("database.access own_tables requires runtime native; a v1 plugin (runtime runner) needs all_tables or no database access")
	}
	return nil
}

// PrivilegedReason returns why Core puts the plugin in the Privileged risk tier, or "" if nothing
// in the CR does. Filestore prefixes can also make a plugin Privileged, but a CR does not carry
// them, so only Core enforces those.
func PrivilegedReason(p *mmv2alpha1.MattermostPlugin) string {
	switch p.DatabaseAccess() {
	case "", mmv2alpha1.PluginDatabaseAccessOwnTables:
	default:
		return "it can do everything Core's database role can do (all_tables)"
	}
	if p.EffectivePlacement() == mmv2alpha1.PluginPlacementRemote && p.EffectiveRuntime() == mmv2alpha1.PluginRuntimeRunner {
		return "a v1 plugin (runtime runner) can use the whole plugin API"
	}
	for _, scope := range parseAPIScopes(p) {
		if slices.Contains(privilegedScopes, scope) {
			return fmt.Sprintf("it has the API scope %s", scope)
		}
	}
	if p.EffectiveRuntime() == mmv2alpha1.PluginRuntimeNative {
		for _, hook := range sortedUnique(p.Spec.Hooks) {
			if slices.Contains(privilegedHooks, hook) {
				return fmt.Sprintf("it has the hook %s", hook)
			}
		}
	}
	return ""
}

// ValidateConsent checks GitOps approval requirements.
// Returns a non-empty reason string when rollout must be blocked with State=ApprovalRequired.
func ValidateConsent(p *mmv2alpha1.MattermostPlugin) string {
	ack := p.Spec.AcknowledgedCapabilities
	var missing []string
	if p.EffectiveRuntime() == mmv2alpha1.PluginRuntimeRunner && p.Spec.Database.LegacySharedOptIn && !slices.Contains(ack, CapabilityLegacySharedDB) {
		missing = append(missing, CapabilityLegacySharedDB)
	}

	if len(missing) > 0 {
		return fmt.Sprintf("missing required acknowledgedCapabilities: %s", strings.Join(missing, ", "))
	}

	if p.EffectiveRuntime() == mmv2alpha1.PluginRuntimeNative {
		if p.Spec.PermissionsSHA256 == "" {
			return "Mode 4 plugin requires spec.permissionsSha256"
		}
		if !sha256HexRe.MatchString(p.Spec.PermissionsSHA256) {
			return fmt.Sprintf("spec.permissionsSha256 %q must be a 64-character lowercase hex SHA-256 digest", p.Spec.PermissionsSHA256)
		}
	}

	return ""
}

// MissingApproval returns why the plugin may not run without a further approval, or "" if nothing is missing.
func MissingApproval(p *mmv2alpha1.MattermostPlugin) (reason, message string) {
	if why := PrivilegedReason(p); why != "" && !p.Spec.PrivilegedApproved {
		return ReasonPrivilegedApprovalRequired, fmt.Sprintf(
			"Plugin is in the Privileged risk tier: %s; set spec.privilegedApproved=true after explicit admin approval to deploy", why)
	}
	if message = ValidateConsent(p); message != "" {
		return ReasonConsentRequired, message
	}

	coreHash := strings.TrimSpace(p.Annotations[AnnotationCoreApprovedPermissionsSHA256])
	crHash := strings.TrimSpace(p.Spec.PermissionsSHA256)
	switch {
	case coreHash == "" && p.IsConsoleManaged():
		return ReasonNotApprovedByCore, "An admin has not approved the plugin's permissions in Mattermost"
	case coreHash != "" && !strings.EqualFold(coreHash, crHash):
		return ReasonPermissionsHashMismatch, fmt.Sprintf("spec.permissionsSha256 (%q) does not match Core-approved permissions hash (%q)", crHash, coreHash)
	}
	return "", ""
}

// HasRecordedApproval reports whether the CR carries an approval that Core may rely on: the
// approved permissions hash of a v2 plugin, or privilegedApproved for a v1 plugin.
func HasRecordedApproval(p *mmv2alpha1.MattermostPlugin) bool {
	if reason, _ := MissingApproval(p); reason != "" {
		return false
	}
	return p.EffectiveRuntime() == mmv2alpha1.PluginRuntimeNative || p.Spec.PrivilegedApproved
}
