// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package v2alpha1

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

const (
	// MaxDNSSlugLen is the maximum length of the Kubernetes DNS slug (24 prefix + 1 dash + 8 hex).
	MaxDNSSlugLen = 33
	// MaxPGSlugLen is the maximum length of the PostgreSQL slug (11 prefix + 1 underscore + 8 hex).
	MaxPGSlugLen = 20
	// PluginResourcePrefix prefixes Kubernetes Service, Deployment, and Secret names.
	PluginResourcePrefix = "mm-plugin-"
	// CoreGatewayServiceName is the headless Service name for Core's mTLS Connect API Gateway.
	CoreGatewayServiceName = "mm-core-gateway"
)

// DNSSlug derives the deterministic <= 33-char Kubernetes DNS slug per Plugin v2 §3.1:
// truncate(lowercase(replace_non_alnum(plugin_id, "-")), 24) + "-" + hex(sha256(plugin_id)[:4])
func DNSSlug(pluginID string) string {
	sum := sha256.Sum256([]byte(pluginID))
	hashSuffix := hex.EncodeToString(sum[:4])

	var b strings.Builder
	b.Grow(len(pluginID))
	for _, r := range strings.ToLower(pluginID) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}

	prefix := b.String()
	if len(prefix) > 24 {
		prefix = prefix[:24]
	}
	prefix = strings.Trim(prefix, "-")
	if prefix == "" {
		prefix = "p"
	}
	return prefix + "-" + hashSuffix
}

// PGSlug derives the deterministic <= 20-byte PostgreSQL slug per Plugin v2 §3.1:
// last non-empty dot-segment normalized to [a-z0-9_], prefixed with "p_" if its first char
// is not [a-z], truncated to 11 + "_" + 8 hex chars of sha256(plugin_id).
// Guaranteed to match ^[a-z][a-z0-9_]{0,19}$.
func PGSlug(pluginID string) string {
	sum := sha256.Sum256([]byte(pluginID))
	hashSuffix := hex.EncodeToString(sum[:4])

	parts := strings.Split(pluginID, ".")
	seg := ""
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i] != "" {
			seg = parts[i]
			break
		}
	}

	var b strings.Builder
	b.Grow(len(seg))
	for _, r := range strings.ToLower(seg) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}

	norm := b.String()
	if norm == "" || norm[0] < 'a' || norm[0] > 'z' {
		norm = "p_" + norm
	}
	if len(norm) > 11 {
		norm = norm[:11]
	}
	return norm + "_" + hashSuffix
}

// ResourceName returns the Kubernetes resource name (mm-plugin-<dns_slug>, <= 43 chars).
func ResourceName(pluginID string) string {
	return PluginResourcePrefix + DNSSlug(pluginID)
}

// PluginSAN returns the plugin mTLS DNS SAN (mm-plugin-<dns_slug>.<namespace>.svc).
func PluginSAN(pluginID, namespace string) string {
	return fmt.Sprintf("%s.%s.svc", ResourceName(pluginID), namespace)
}

// CoreGatewayHost returns the Core API Gateway DNS SAN (mm-core-gateway.<namespace>.svc).
func CoreGatewayHost(namespace string) string {
	return fmt.Sprintf("%s.%s.svc", CoreGatewayServiceName, namespace)
}

// TLSSecretName returns the TLS Secret name for a plugin (mm-plugin-<dns_slug>-tls).
func TLSSecretName(pluginID string) string {
	return ResourceName(pluginID) + "-tls"
}

// DBSecretName returns the DB Secret name for a plugin (mm-plugin-<dns_slug>-db, <= 46 chars).
func DBSecretName(pluginID string) string {
	return ResourceName(pluginID) + "-db"
}

// CASecretName returns the internal CA Secret name for a Mattermost installation.
func CASecretName(mattermostName string) string {
	return "mm-plugin-ca-" + mattermostName
}

// CoreGatewayTLSSecretName returns the TLS Secret name for Core's mTLS API Gateway.
func CoreGatewayTLSSecretName(mattermostName string) string {
	return "mm-core-gateway-tls-" + mattermostName
}

// RegistryConfigMapName returns the rendered registry.yaml ConfigMap name for an installation.
func RegistryConfigMapName(mattermostName string) string {
	return "mm-plugin-registry-" + mattermostName
}
