// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	pluginv2contract "github.com/mattermost/mattermost/server/public/pluginv2/contract"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

const (
	// PortMTLS is the single Core-facing mTLS port (Connect-go RPC + ServeHTTP/SSE/WS).
	PortMTLS int32 = pluginv2contract.DefaultHooksPort
	// PortMetrics is the plaintext pod-local operational port (/livez, /readyz, /metrics).
	PortMetrics int32 = 9090
	// PortCoreGateway is the default Core Connect API Gateway mTLS port.
	PortCoreGateway int32 = pluginv2contract.DefaultGatewayPort
	// RegistrySchemaVersion is the schema_version emitted into rendered registry.yaml ConfigMaps.
	RegistrySchemaVersion       = pluginv2contract.RegistrySchemaVersion
	PortPostgres          int32 = 5432
	// PortValkey is the default Valkey/Redis port (never permitted in plugin egress).
	PortValkey int32 = 6379
	PortDNS    int32 = 53

	// Runtime mount paths fixed by the Plugin v2 contract.
	MountPathTLS            = "/var/run/secrets/mattermost/tls"
	MountPathDB             = "/var/run/secrets/mattermost/db"
	MountPathPluginSecrets  = "/var/run/secrets/mattermost/plugin-secrets"
	MountPathTmp            = "/tmp"
	MountPathBundle         = "/var/run/mattermost/bundle"
	MountPathPluginBundle   = "/run/plugin-bundle"
	MountPathPluginRegistry = "/var/run/mattermost/plugin-registry"

	PluginBundleVolumeName   = "plugin-bundle"
	PluginRegistryVolumeName = "plugin-v2-registry"
	// CoreGatewayTLSVolumeName and MountPathCoreGatewayTLS hold the gateway certificate in Core pods.
	CoreGatewayTLSVolumeName = "plugin-v2-gateway-tls"
	MountPathCoreGatewayTLS  = "/var/run/secrets/mattermost/plugin-gateway-tls"
	LoaderInitContainerName  = "plugin-v2-loader"

	EnvLoaderBundleURL    = "PLUGIN_BUNDLE_URL"
	EnvLoaderBundleSHA256 = "PLUGIN_BUNDLE_SHA256"
	EnvLoaderBundleDir    = "PLUGIN_BUNDLE_DIR"
	EnvLoaderTLSCert      = "PLUGIN_TLS_CERT"
	EnvLoaderTLSKey       = "PLUGIN_TLS_KEY"
	EnvLoaderTLSCA        = "PLUGIN_TLS_CA"

	PrimaryDSNFile = MountPathDB + "/primary.dsn"
	ReplicaDSNFile = MountPathDB + "/replica.dsn"
	SessionDSNFile = MountPathDB + "/session.dsn"

	// Environment variable names shared with the Core SDK and plugin-runner.
	EnvPluginMode                = "MM_PLUGIN_MODE"
	EnvPluginListenAddr          = pluginv2contract.EnvHooksListenAddr
	EnvPluginProbeAddr           = "MM_PLUGIN_PROBE_ADDR"
	EnvPluginGatewayURL          = "MM_CORE_GATEWAY_URL"
	EnvCoreGatewaySAN            = pluginv2contract.EnvGatewaySAN
	EnvPluginTLSDir              = pluginv2contract.EnvTLSDir
	EnvPluginDBDSNFile           = pluginv2contract.EnvDBDSNFile
	EnvPluginDBReplicaDSNFile    = "MM_PLUGIN_DB_REPLICA_DSN_FILE"
	EnvPluginDBSessionDSNFile    = "MM_PLUGIN_DB_SESSION_DSN_FILE"
	EnvPluginDBAccess            = pluginv2contract.EnvDBAccess
	EnvPluginDBIsolation         = pluginv2contract.EnvDBIsolation
	EnvPluginLegacySharedDBOptIn = "MM_PLUGIN_LEGACY_SHARED_DB_OPT_IN"
	EnvPluginSecretsDir          = "MM_PLUGIN_SECRETS_DIR"
	EnvPluginPoolDivisor         = "MM_PLUGIN_POOL_DIVISOR"
	EnvPluginDBPoolerMode        = "MM_PLUGIN_DB_POOLER_MODE"
	EnvPluginID                  = pluginv2contract.EnvPluginID
	EnvPluginVersion             = pluginv2contract.EnvPluginVersion
	EnvPermissionsSHA256         = pluginv2contract.EnvPermissionsSHA256
	EnvPluginRuntime             = "MM_PLUGIN_RUNTIME"
	EnvPluginBundleDir           = "MM_PLUGIN_BUNDLE_DIR"
	EnvPluginV1Supervise         = "MM_PLUGIN_V1_SUPERVISE"

	// MM_PLUGIN_MODE values matching the Core SDK's sdk.ModeLocal and sdk.ModeMTLS.
	PluginModeLocal = "local"
	PluginModeMTLS  = "mtls"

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
