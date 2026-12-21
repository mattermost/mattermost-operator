// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

// coreStaticFilter mirrors server/platform/services/pluginv2/registry/filter.go:StaticFilter.
type coreStaticFilter struct {
	ChannelIDs      []string `yaml:"channel_ids,omitempty"`
	TeamIDs         []string `yaml:"team_ids,omitempty"`
	ChannelTypes    []string `yaml:"channel_types,omitempty"`
	PostTypes       []string `yaml:"post_types,omitempty"`
	MessageContains []string `yaml:"message_contains,omitempty"`
}

// corePluginEntry mirrors server/platform/services/pluginv2/registry/registry.go:PluginEntry.
type corePluginEntry struct {
	PluginID            string                      `yaml:"plugin_id"`
	Placement           string                      `yaml:"placement"`
	Runtime             string                      `yaml:"runtime,omitempty"`
	ProtocolVersion     int                         `yaml:"protocol_version,omitempty"`
	Namespace           string                      `yaml:"namespace,omitempty"`
	ServiceName         string                      `yaml:"service_name,omitempty"`
	Port                int                         `yaml:"port,omitempty"`
	Endpoints           []string                    `yaml:"endpoints,omitempty"`
	BridgeSchemaVersion string                      `yaml:"bridge_schema_version,omitempty"`
	StaticFilters       map[string]coreStaticFilter `yaml:"static_filters,omitempty"`
	ConsentApproved     bool                        `yaml:"consent_approved,omitempty"`
	LegacySharedDBOptIn bool                        `yaml:"legacy_shared_db_opt_in,omitempty"`
	Privileged          bool                        `yaml:"privileged,omitempty"`
	PrivilegedApproved       bool                        `yaml:"privileged_approved,omitempty"`
	ManagedBy                string                      `yaml:"managed_by,omitempty"`
	Scopes                   []string                    `yaml:"scopes,omitempty"`
	AllowedFilestorePrefixes []string                    `yaml:"allowed_filestore_prefixes,omitempty"`
	QPSLimit                 int                         `yaml:"qps_limit,omitempty"`
	Hooks                    []string                    `yaml:"hooks,omitempty"`
	DeclaredSecretKeys       []string                    `yaml:"declared_secret_keys,omitempty"`
}

type coreStaticYAMLFile struct {
	Plugins []corePluginEntry `yaml:"plugins"`
}

// TestCoreAndSDKContractConstants fails if Operator constants drift from Core's registry,
// SDK (sdk/run.go), plugin-runner (cmd/plugin-runner/main.go), or loader (loader/loader.go).
func TestCoreAndSDKContractConstants(t *testing.T) {
	// Core registry.go placement & runtime constants.
	assert.Equal(t, mmv2alpha1.PluginPlacement("inProcess"), mmv2alpha1.PluginPlacementInProcess)
	assert.Equal(t, mmv2alpha1.PluginPlacement("remote"), mmv2alpha1.PluginPlacementRemote)
	assert.Equal(t, mmv2alpha1.PluginRuntime("runner"), mmv2alpha1.PluginRuntimeRunner)
	assert.Equal(t, mmv2alpha1.PluginRuntime("native"), mmv2alpha1.PluginRuntimeNative)

	// SDK sdk/run.go mode constants (canonical "local" + "mtls").
	assert.Equal(t, "local", PluginModeLocal)
	assert.Equal(t, "local", PluginModeUDS)
	assert.Equal(t, "mtls", PluginModeMTLS)

	// SDK sdk/run.go and cmd/plugin-runner/main.go environment variable names.
	assert.Equal(t, "MM_PLUGIN_ID", EnvPluginID)
	assert.Equal(t, "MM_PLUGIN_MODE", EnvPluginMode)
	assert.Equal(t, "MM_PLUGIN_LISTEN_ADDR", EnvPluginListenAddr)
	assert.Equal(t, "MM_PLUGIN_PROBE_ADDR", EnvPluginProbeAddr)
	assert.Equal(t, "MM_CORE_GATEWAY_URL", EnvPluginGatewayURL)
	assert.Equal(t, "MM_CORE_GATEWAY_SAN", EnvCoreGatewaySAN)
	assert.Equal(t, "MM_PLUGIN_TLS_DIR", EnvPluginTLSDir)
	assert.Equal(t, "MM_PLUGIN_DB_DSN_FILE", EnvPluginDBDSNFile)
	assert.Equal(t, "MM_PLUGIN_DB_TIER", EnvPluginDBTier)
	assert.Equal(t, "MM_PLUGIN_LEGACY_SHARED_DB_OPT_IN", EnvPluginLegacySharedDBOptIn)
	assert.Equal(t, "MM_PLUGIN_BUNDLE_DIR", EnvPluginBundleDir)

	// loader/loader.go environment variable names.
	assert.Equal(t, "PLUGIN_BUNDLE_URL", EnvLoaderBundleURL)
	assert.Equal(t, "PLUGIN_BUNDLE_SHA256", EnvLoaderBundleSHA256)
	assert.Equal(t, "PLUGIN_BUNDLE_DIR", EnvLoaderBundleDir)
	assert.Equal(t, "PLUGIN_TLS_CERT", EnvLoaderTLSCert)
	assert.Equal(t, "PLUGIN_TLS_KEY", EnvLoaderTLSKey)
	assert.Equal(t, "PLUGIN_TLS_CA", EnvLoaderTLSCA)
}

// TestRegistryYAMLMatchesCorePluginEntry verifies Operator-rendered registry.yaml unmarshals
// cleanly into Core's registry.PluginEntry with every Core-read field populated accurately.
func TestRegistryYAMLMatchesCorePluginEntry(t *testing.T) {
	mm := &mmv1beta.Mattermost{
		ObjectMeta: metav1.ObjectMeta{Name: "mm-e2e", Namespace: "mattermost"},
	}

	v1Plugin := mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "e2ev1",
			Namespace: "mattermost",
			Labels:    map[string]string{mmv2alpha1.LabelManagedBy: mmv2alpha1.ManagedByGitOps},
		},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:            "com.mattermost.e2ev1",
			MattermostRef:       corev1.LocalObjectReference{Name: mm.Name},
			Placement:           mmv2alpha1.PluginPlacementRemote,
			Runtime:             mmv2alpha1.PluginRuntimeRunner,
			BridgeSchemaVersion: "1",
			Database:            mmv2alpha1.PluginDatabaseSpec{LegacySharedOptIn: true},
			StaticFilters: map[string]mmv2alpha1.PluginStaticFilter{
				"MessageWillBePosted": {
					ChannelTypes:    []string{"O", "P"},
					MessageContains: []string{"[TAG]"},
				},
			},
		},
	}

	v2Plugin := mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "e2ev2",
			Namespace: "mattermost",
			Labels:    map[string]string{mmv2alpha1.LabelManagedBy: mmv2alpha1.ManagedByConsole},
			Annotations: map[string]string{
				AnnotationAPIScopes: "commands:write,posts:read",
			},
		},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:           "com.mattermost.e2ev2",
			MattermostRef:      corev1.LocalObjectReference{Name: mm.Name},
			Placement:          mmv2alpha1.PluginPlacementRemote,
			Runtime:            mmv2alpha1.PluginRuntimeNative,
			PrivilegedApproved: true,
			Database:           mmv2alpha1.PluginDatabaseSpec{Tier: mmv2alpha1.DatabaseTierPrivileged},
		},
	}

	cm, err := BuildRegistryConfigMap(mm, []mmv2alpha1.MattermostPlugin{v2Plugin, v1Plugin})
	require.NoError(t, err)

	var coreDoc coreStaticYAMLFile
	require.NoError(t, yaml.Unmarshal([]byte(cm.Data[RegistryYAMLKey]), &coreDoc))
	require.Len(t, coreDoc.Plugins, 2)

	gotV1 := coreDoc.Plugins[0]
	assert.Equal(t, "com.mattermost.e2ev1", gotV1.PluginID)
	assert.Equal(t, "remote", gotV1.Placement)
	assert.Equal(t, "runner", gotV1.Runtime)
	assert.Equal(t, 1, gotV1.ProtocolVersion)
	assert.Equal(t, "mattermost", gotV1.Namespace)
	assert.Equal(t, 8443, gotV1.Port)
	assert.Equal(t, []string{gotV1.ServiceName}, gotV1.Endpoints)
	assert.Equal(t, "1", gotV1.BridgeSchemaVersion)
	assert.True(t, gotV1.ConsentApproved)
	assert.True(t, gotV1.LegacySharedDBOptIn)
	assert.False(t, gotV1.Privileged)
	assert.Equal(t, "gitops", gotV1.ManagedBy)
	assert.Equal(t, []string{"[TAG]"}, gotV1.StaticFilters["MessageWillBePosted"].MessageContains)
	assert.Equal(t, []string{"O", "P"}, gotV1.StaticFilters["MessageWillBePosted"].ChannelTypes)

	gotV2 := coreDoc.Plugins[1]
	assert.Equal(t, "com.mattermost.e2ev2", gotV2.PluginID)
	assert.Equal(t, "remote", gotV2.Placement)
	assert.Equal(t, "native", gotV2.Runtime)
	assert.Equal(t, 2, gotV2.ProtocolVersion)
	assert.True(t, gotV2.ConsentApproved)
	assert.True(t, gotV2.Privileged)
	assert.True(t, gotV2.PrivilegedApproved)
	assert.Equal(t, "console", gotV2.ManagedBy)
	assert.Equal(t, []string{gotV2.ServiceName}, gotV2.Endpoints)
	assert.Equal(t, []string{"commands:write", "posts:read"}, gotV2.Scopes)
}

// TestDeploymentEnvMatchesSDKAndRunnerContract verifies rendered pod env vars use only the
// names read by Core's sdk/run.go and cmd/plugin-runner/main.go, never legacy drifted names.
func TestDeploymentEnvMatchesSDKAndRunnerContract(t *testing.T) {
	p := samplePlugin("com.mattermost.e2ev2")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	p.Spec.Database.Tier = mmv2alpha1.PluginDatabaseTierOwnTables

	dep := BuildDeployment(p, mmv2alpha1.TLSSecretName(p.Spec.PluginID), mmv2alpha1.DBSecretName(p.Spec.PluginID))
	envMap := map[string]string{}
	for _, e := range dep.Spec.Template.Spec.Containers[0].Env {
		envMap[e.Name] = e.Value
	}

	assert.Equal(t, "mtls", envMap["MM_PLUGIN_MODE"])
	assert.Equal(t, "native", envMap["MM_PLUGIN_RUNTIME"])
	assert.Equal(t, ":8443", envMap["MM_PLUGIN_LISTEN_ADDR"])
	assert.Equal(t, ":9090", envMap["MM_PLUGIN_PROBE_ADDR"])
	assert.Equal(t, "https://mm-core-gateway.mattermost.svc:8444", envMap["MM_CORE_GATEWAY_URL"])
	assert.Equal(t, "mm-core-gateway.mattermost.svc", envMap["MM_CORE_GATEWAY_SAN"])
	assert.Equal(t, "own_tables", envMap["MM_PLUGIN_DB_TIER"])

	// Legacy drifted names must never reappear.
	assert.NotContains(t, envMap, "MM_PLUGIN_METRICS_ADDR")
	assert.NotContains(t, envMap, "MM_PLUGIN_BUNDLE_PATH")
}
