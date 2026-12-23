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
	// PluginResourcePrefix prefixes Kubernetes Service, Deployment, and Secret names.
	PluginResourcePrefix = "mm-plugin-"
	// CoreGatewayServiceName is the headless Service name for Core's mTLS Connect API Gateway.
	CoreGatewayServiceName = "mm-core-gateway"
)

// DNSSlug derives the deterministic <= 33-char Kubernetes DNS slug:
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
