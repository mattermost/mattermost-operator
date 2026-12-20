// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

const (
	// PortMTLS is the single Core-facing mTLS port (Connect-go RPC + ServeHTTP/SSE/WS).
	PortMTLS int32 = 8443
	// PortMetrics is the plaintext pod-local operational port (/livez, /readyz, /metrics).
	PortMetrics int32 = 9090
	// PortCoreGateway is the default Core Connect API Gateway mTLS port.
	PortCoreGateway int32 = 8444
	// PortPostgres is the default PostgreSQL port.
	PortPostgres int32 = 5432
	// PortValkey is the default Valkey/Redis port (never permitted in plugin egress).
	PortValkey int32 = 6379
	// PortDNS is the DNS port.
	PortDNS int32 = 53

	// Normative runtime mount paths per Plugin v2 §4.3.
	MountPathTLS           = "/var/run/secrets/mattermost/tls"
	MountPathDB            = "/var/run/secrets/mattermost/db"
	MountPathPluginSecrets = "/var/run/secrets/mattermost/plugin-secrets"
	MountPathTmp           = "/tmp"
	MountPathBundle        = "/var/run/mattermost/bundle"
	MountPathPluginBundle  = "/run/plugin-bundle"

	PluginBundleVolumeName  = "plugin-bundle"
	LoaderInitContainerName = "plugin-v2-loader"

	EnvLoaderBundleURL    = "PLUGIN_BUNDLE_URL"
	EnvLoaderBundleSHA256 = "PLUGIN_BUNDLE_SHA256"
	EnvLoaderBundleDir    = "PLUGIN_BUNDLE_DIR"
	EnvLoaderTLSCert      = "PLUGIN_TLS_CERT"
	EnvLoaderTLSKey       = "PLUGIN_TLS_KEY"
	EnvLoaderTLSCA        = "PLUGIN_TLS_CA"

	PrimaryDSNFile = MountPathDB + "/primary.dsn"
	ReplicaDSNFile = MountPathDB + "/replica.dsn"
	SessionDSNFile = MountPathDB + "/session.dsn"

	// Normative MM_PLUGIN_* environment variable names per Plugin v2 §4.3.
	EnvPluginMode             = "MM_PLUGIN_MODE"
	EnvPluginListenAddr       = "MM_PLUGIN_LISTEN_ADDR"
	EnvPluginMetricsAddr      = "MM_PLUGIN_METRICS_ADDR"
	EnvPluginGatewayURL       = "MM_PLUGIN_GATEWAY_URL"
	EnvPluginTLSDir           = "MM_PLUGIN_TLS_DIR"
	EnvPluginDBDSNFile        = "MM_PLUGIN_DB_DSN_FILE"
	EnvPluginDBReplicaDSNFile = "MM_PLUGIN_DB_REPLICA_DSN_FILE"
	EnvPluginDBSessionDSNFile = "MM_PLUGIN_DB_SESSION_DSN_FILE"
	EnvPluginSecretsDir       = "MM_PLUGIN_SECRETS_DIR"
	EnvPluginPoolDivisor      = "MM_PLUGIN_POOL_DIVISOR"
	EnvPluginDBPoolerMode     = "MM_PLUGIN_DB_POOLER_MODE"
	EnvPluginID               = "MM_PLUGIN_ID"
	EnvPluginRuntime          = "MM_PLUGIN_RUNTIME"
	EnvPluginBundleUnpack     = "MM_PLUGIN_BUNDLE_PATH"
	EnvPluginV1Supervise      = "MM_PLUGIN_V1_SUPERVISE"

	// Standard labels for plugin-owned Kubernetes resources.
	LabelAppName      = "app.kubernetes.io/name"
	LabelAppInstance  = "app.kubernetes.io/instance"
	LabelAppComponent = "app.kubernetes.io/component"
	LabelAppManagedBy = "app.kubernetes.io/managed-by"
	LabelPluginID     = "mattermost.com/plugin-dns-slug"
	LabelInstallation = "installation.mattermost.com/installation"
)

// SelectorLabels returns immutable pod selector labels for a MattermostPlugin.
func SelectorLabels(p *mmv2alpha1.MattermostPlugin) map[string]string {
	dnsSlug := mmv2alpha1.DNSSlug(p.Spec.PluginID)
	return map[string]string{
		LabelAppName:      "mattermost-plugin",
		LabelAppInstance:  mmv2alpha1.ResourceName(p.Spec.PluginID),
		LabelPluginID:     dnsSlug,
		LabelInstallation: p.Spec.MattermostRef.Name,
	}
}

// ResourceLabels returns standard labels applied to all resources owned by a MattermostPlugin.
func ResourceLabels(p *mmv2alpha1.MattermostPlugin) map[string]string {
	labels := SelectorLabels(p)
	labels[LabelAppComponent] = string(p.EffectiveRuntime())
	labels[LabelAppManagedBy] = "mattermost-operator"
	return labels
}
