// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"strings"
	"testing"

	pluginv2contract "github.com/mattermost/mattermost/server/public/pluginv2/contract"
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
	PluginID                 string                      `yaml:"plugin_id"`
	Placement                string                      `yaml:"placement"`
	Runtime                  string                      `yaml:"runtime,omitempty"`
	ProtocolVersion          int                         `yaml:"protocol_version,omitempty"`
	Namespace                string                      `yaml:"namespace,omitempty"`
	ServiceName              string                      `yaml:"service_name,omitempty"`
	Port                     int                         `yaml:"port,omitempty"`
	Endpoints                []string                    `yaml:"endpoints,omitempty"`
	BridgeSchemaVersion      string                      `yaml:"bridge_schema_version,omitempty"`
	StaticFilters            map[string]coreStaticFilter `yaml:"static_filters,omitempty"`
	ConsentApproved          bool                        `yaml:"consent_approved,omitempty"`
	Privileged               bool                        `yaml:"privileged,omitempty"`
	PrivilegedApproved       bool                        `yaml:"privileged_approved,omitempty"`
	ManagedBy                string                      `yaml:"managed_by,omitempty"`
	DatabaseAccess           string                      `yaml:"database_access,omitempty"`
	PermissionsSHA256        string                      `yaml:"permissions_sha256,omitempty"`
	Scopes                   []string                    `yaml:"scopes,omitempty"`
	AllowedFilestorePrefixes []string                    `yaml:"allowed_filestore_prefixes,omitempty"`
	DeclaredCommandTriggers  []string                    `yaml:"declared_command_triggers,omitempty"`
	QPSLimit                 int                         `yaml:"qps_limit,omitempty"`
	Hooks                    []string                    `yaml:"hooks,omitempty"`
	HookFailPolicies         map[string]string           `yaml:"hook_fail_policies,omitempty"`
	DeclaredSecretKeys       []string                    `yaml:"declared_secret_keys,omitempty"`
	EgressHosts              []string                    `yaml:"egress_hosts,omitempty"`
	CoreMetrics              bool                        `yaml:"core_metrics,omitempty"`
	MaxReplicas              int                         `yaml:"max_replicas,omitempty"`
}

type coreStaticYAMLFile struct {
	SchemaVersion int               `yaml:"schema_version,omitempty"`
	Plugins       []corePluginEntry `yaml:"plugins"`
}

// TestCoreAndSDKContractConstants fails if Operator constants drift from Core's shared
// server/public/pluginv2/contract package, registry, plugin-runner, or loader.
func TestCoreAndSDKContractConstants(t *testing.T) {
	// Core registry.go placement & runtime constants.
	assert.Equal(t, mmv2alpha1.PluginPlacement("inProcess"), mmv2alpha1.PluginPlacementInProcess)
	assert.Equal(t, mmv2alpha1.PluginPlacement("remote"), mmv2alpha1.PluginPlacementRemote)
	assert.Equal(t, mmv2alpha1.PluginRuntime("runner"), mmv2alpha1.PluginRuntimeRunner)
	assert.Equal(t, mmv2alpha1.PluginRuntime("native"), mmv2alpha1.PluginRuntimeNative)

	// Shared database access vocabulary from Core's server/public/pluginv2/contract.
	assert.Equal(t, pluginv2contract.DatabaseAccessAllTables, string(mmv2alpha1.PluginDatabaseAccessAllTables))

	// Shared ports and registry schema version from server/public/pluginv2/contract.
	assert.Equal(t, int32(pluginv2contract.DefaultHooksPort), PortMTLS)
	assert.Equal(t, int32(pluginv2contract.DefaultGatewayPort), PortCoreGateway)
	assert.Equal(t, pluginv2contract.RegistrySchemaVersion, RegistrySchemaVersion)

	// SDK sdk/run.go mode constants (canonical "local" + "mtls").
	assert.Equal(t, "local", PluginModeLocal)
	assert.Equal(t, "mtls", PluginModeMTLS)

	// Shared environment variable names from server/public/pluginv2/contract and plugin-runner.
	assert.Equal(t, pluginv2contract.EnvPluginID, EnvPluginID)
	assert.Equal(t, pluginv2contract.EnvPluginVersion, EnvPluginVersion)
	assert.Equal(t, pluginv2contract.EnvPermissionsSHA256, EnvPermissionsSHA256)
	assert.Equal(t, "MM_PLUGIN_MODE", EnvPluginMode)
	assert.Equal(t, pluginv2contract.EnvHooksListenAddr, EnvPluginListenAddr)
	assert.Equal(t, "MM_PLUGIN_PROBE_ADDR", EnvPluginProbeAddr)
	assert.Equal(t, "MM_CORE_GATEWAY_URL", EnvPluginGatewayURL)
	assert.Equal(t, pluginv2contract.EnvGatewaySAN, EnvCoreGatewaySAN)
	assert.Equal(t, pluginv2contract.EnvTLSDir, EnvPluginTLSDir)
	assert.Equal(t, pluginv2contract.EnvDBDSNFile, EnvPluginDBDSNFile)
	assert.Equal(t, pluginv2contract.EnvDBAccess, EnvPluginDBAccess)
	assert.Equal(t, "MM_PLUGIN_DB_CONN_LIMIT", EnvPluginDBConnLimit)
	assert.Equal(t, "MM_PLUGIN_BUNDLE_DIR", EnvPluginBundleDir)

	// loader/loader.go environment variable names.
	assert.Equal(t, "PLUGIN_BUNDLE_URL", EnvLoaderBundleURL)
	assert.Equal(t, "PLUGIN_BUNDLE_SHA256", EnvLoaderBundleSHA256)
	assert.Equal(t, "PLUGIN_BUNDLE_DIR", EnvLoaderBundleDir)
	assert.Equal(t, "PLUGIN_EXECUTABLE_LINK", EnvLoaderExecutableLink)
	assert.Equal(t, "PLUGIN_ROOT_LINK", EnvLoaderRootLink)
	assert.Equal(t, "PLUGIN_TLS_CERT", EnvLoaderTLSCert)
	assert.Equal(t, "PLUGIN_TLS_KEY", EnvLoaderTLSKey)
	assert.Equal(t, "PLUGIN_TLS_CA", EnvLoaderTLSCA)
}

// TestContractPermissionsSHA256GoldenVectors verifies the Operator's imported contract package
// produces hashes bit-for-bit identical to Core's server/public/pluginv2/contract/testdata/golden_vectors.json.
func TestContractPermissionsSHA256GoldenVectors(t *testing.T) {
	vectors := []struct {
		name string
		perm pluginv2contract.ManifestPermissions
		want string
	}{
		{
			name: "standard_minimal",
			perm: pluginv2contract.ManifestPermissions{
				PluginID:       "com.example.hello",
				Scopes:         []string{"lifecycle:register", "config:site"},
				IsolationLevel: pluginv2contract.IsolationNone,
			},
			want: "188a81bab7e795627d895e2464a3ffd9a025547271e0f3812c28d80c210e2b6a",
		},
		{
			name: "elevated_prefixes_and_triggers",
			perm: pluginv2contract.ManifestPermissions{
				PluginID:                 "com.example.metrics",
				Scopes:                   []string{"files:write_prefix", "commands:write", "config:site"},
				IsolationLevel:           pluginv2contract.IsolationNone,
				StaticHooks:              []string{"ServeHTTP", "ExecuteCommand"},
				AllowedFilestorePrefixes: []string{"plugins/com.example.metrics/exports/"},
				DeclaredCommandTriggers:  []string{"metrics"},
			},
			want: "4cec1ad762e917181a2f8f40026d233750266cb80f2ee69456be14ff389778af",
		},
		{
			name: "all_tables",
			perm: pluginv2contract.ManifestPermissions{
				PluginID:       "com.example.audit",
				Scopes:         []string{"files:read_all_bypass_membership"},
				DatabaseAccess: pluginv2contract.DatabaseAccessAllTables,
				IsolationLevel: pluginv2contract.IsolationShared,
				FailClosed:     true,
			},
			want: "dc48bca0591b538b3529a3d6d8afe71fdb757e425258c683a74fcd4db5348532",
		},
		{
			name: "egress_hosts",
			perm: pluginv2contract.ManifestPermissions{
				PluginID:       "com.example.egress",
				Scopes:         []string{"config:site"},
				IsolationLevel: pluginv2contract.IsolationNone,
				EgressHosts:    []string{"api.example.com", "*.example.org"},
			},
			want: "5697cc03b3140d9bc537c1321f1548e54387e5438cc79096cc7df0aeb1beff97",
		},
		{
			name: "core_metrics",
			perm: pluginv2contract.ManifestPermissions{
				PluginID:       "com.example.egress",
				Scopes:         []string{"config:site"},
				IsolationLevel: pluginv2contract.IsolationNone,
				CoreMetrics:    true,
			},
			want: "652499f9949fcc1f8b104f6cd64aad38ebc35e335b531d4aa3848d6d2f11f66b",
		},
	}

	for _, tc := range vectors {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.perm.PermissionsSHA256())
		})
	}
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
			PluginID:           "com.mattermost.e2ev1",
			MattermostRef:      corev1.LocalObjectReference{Name: mm.Name},
			Placement:          mmv2alpha1.PluginPlacementRemote,
			Runtime:            mmv2alpha1.PluginRuntimeRunner,
			PermissionsSHA256:  strings.Repeat("a", 64),
			Privileged:         true,
			PrivilegedApproved: true,
			Hooks:              []string{"ConfigurationWillBeSaved"},
			HookFailPolicies:   map[string]string{"ConfigurationWillBeSaved": "fail_open"},
			Database:           mmv2alpha1.PluginDatabaseSpec{Access: mmv2alpha1.PluginDatabaseAccessAllTables},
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
				AnnotationAPIScopes:                     "commands:write,posts:read",
				AnnotationCoreApprovedPermissionsSHA256: strings.Repeat("b", 64),
			},
		},
		Spec: mmv2alpha1.MattermostPluginSpec{
			Hooks:                    []string{"UserHasLoggedIn", " MessageHasBeenPosted", "UserHasLoggedIn"},
			HookFailPolicies:         map[string]string{"OnSAMLLogin": "fail_open"},
			AllowedFilestorePrefixes: []string{"plugins/com.mattermost.e2ev2/exports/"},
			DeclaredCommandTriggers:  []string{"e2e"},
			DeclaredSecretKeys:       []string{"api_key"},
			EgressHosts:              []string{"b.example.com", "a.example.com"},
			CoreMetrics:              true,
			QPSLimit:                 50,
			PluginID:                 "com.mattermost.e2ev2",
			Version:                  "2.1.0",
			MattermostRef:            corev1.LocalObjectReference{Name: mm.Name},
			Placement:                mmv2alpha1.PluginPlacementRemote,
			Runtime:                  mmv2alpha1.PluginRuntimeNative,
			PermissionsSHA256:        strings.Repeat("b", 64),
			PrivilegedApproved:       true,
			Database:                 mmv2alpha1.PluginDatabaseSpec{Access: mmv2alpha1.PluginDatabaseAccessAllTables},
		},
	}

	cm, err := BuildRegistryConfigMap(mm, []mmv2alpha1.MattermostPlugin{v2Plugin, v1Plugin})
	require.NoError(t, err)

	var coreDoc coreStaticYAMLFile
	require.NoError(t, yaml.Unmarshal([]byte(cm.Data[RegistryYAMLKey]), &coreDoc))
	assert.Equal(t, RegistrySchemaVersion, coreDoc.SchemaVersion)
	require.Len(t, coreDoc.Plugins, 2)

	gotV1 := coreDoc.Plugins[0]
	assert.Equal(t, "com.mattermost.e2ev1", gotV1.PluginID)
	assert.Equal(t, "remote", gotV1.Placement)
	assert.Equal(t, "runner", gotV1.Runtime)
	assert.Equal(t, 1, gotV1.ProtocolVersion)
	assert.Equal(t, "mattermost", gotV1.Namespace)
	assert.Equal(t, 9443, gotV1.Port)
	assert.Equal(t, []string{gotV1.ServiceName}, gotV1.Endpoints)
	assert.True(t, gotV1.ConsentApproved)
	assert.True(t, gotV1.Privileged)
	assert.Equal(t, "gitops", gotV1.ManagedBy)
	assert.Equal(t, "all_tables", gotV1.DatabaseAccess)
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
	assert.Equal(t, "all_tables", gotV2.DatabaseAccess)
	assert.Equal(t, strings.Repeat("b", 64), gotV2.PermissionsSHA256)
	assert.Equal(t, []string{gotV2.ServiceName}, gotV2.Endpoints)
	assert.Equal(t, []string{"commands:write", "posts:read"}, gotV2.Scopes)
	assert.Equal(t, []string{"MessageHasBeenPosted", "UserHasLoggedIn"}, gotV2.Hooks)
	assert.Equal(t, map[string]string{"OnSAMLLogin": "fail_open"}, gotV2.HookFailPolicies)
	assert.Equal(t, []string{"plugins/com.mattermost.e2ev2/exports/"}, gotV2.AllowedFilestorePrefixes)
	assert.Equal(t, []string{"a.example.com", "b.example.com"}, gotV2.EgressHosts)
	assert.True(t, gotV2.CoreMetrics)
	assert.Equal(t, []string{"e2e"}, gotV2.DeclaredCommandTriggers)
	assert.Equal(t, []string{"api_key"}, gotV2.DeclaredSecretKeys)
	assert.Equal(t, 50, gotV2.QPSLimit)
	assert.Equal(t, []string{"ConfigurationWillBeSaved"}, gotV1.Hooks)
	assert.Equal(t, map[string]string{"ConfigurationWillBeSaved": "fail_open"}, gotV1.HookFailPolicies)
}

func TestRegistryMaxReplicas(t *testing.T) {
	autoscaling := func(maxReplicas int32) *mmv2alpha1.PluginAutoscalingSpec {
		return &mmv2alpha1.PluginAutoscalingSpec{Enabled: true, MinReplicas: int32Ptr(1), MaxReplicas: maxReplicas}
	}
	for name, tc := range map[string]struct {
		spec mmv2alpha1.MattermostPluginSpec
		want int
	}{
		"default":                          {want: 1},
		"replicas":                         {spec: mmv2alpha1.MattermostPluginSpec{Replicas: int32Ptr(3)}, want: 3},
		"spec.maxReplicas has no effect":   {spec: mmv2alpha1.MattermostPluginSpec{MaxReplicas: int32Ptr(5)}, want: 1},
		"autoscaling":                      {spec: mmv2alpha1.MattermostPluginSpec{Autoscaling: autoscaling(4)}, want: 4},
		"autoscaling below replicas":       {spec: mmv2alpha1.MattermostPluginSpec{Replicas: int32Ptr(3), Autoscaling: autoscaling(2)}, want: 3},
		"autoscaling that is switched off": {spec: mmv2alpha1.MattermostPluginSpec{Autoscaling: &mmv2alpha1.PluginAutoscalingSpec{MaxReplicas: 4}}, want: 1},
	} {
		t.Run(name, func(t *testing.T) {
			tc.spec.PluginID = "demo"
			cm, err := BuildRegistryConfigMap(&mmv1beta.Mattermost{}, []mmv2alpha1.MattermostPlugin{{Spec: tc.spec}})
			require.NoError(t, err)
			var doc coreStaticYAMLFile
			require.NoError(t, yaml.Unmarshal([]byte(cm.Data[RegistryYAMLKey]), &doc))
			require.Len(t, doc.Plugins, 1)
			assert.Equal(t, tc.want, doc.Plugins[0].MaxReplicas)
		})
	}
}

func TestBuildRegistryConfigMapSkipsInvalidEntries(t *testing.T) {
	mm := &mmv1beta.Mattermost{
		ObjectMeta: metav1.ObjectMeta{Name: "mm-e2e", Namespace: "mattermost"},
	}

	valid := mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: "valid", Namespace: "mattermost"},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:           "com.mattermost.valid",
			MattermostRef:      corev1.LocalObjectReference{Name: mm.Name},
			Placement:          mmv2alpha1.PluginPlacementRemote,
			Runtime:            mmv2alpha1.PluginRuntimeRunner,
			PrivilegedApproved: true,
		},
	}
	ownTables := valid
	ownTables.Name = "own-tables"
	ownTables.Spec.PluginID = "com.mattermost.owntables"
	ownTables.Spec.Database.Access = mmv2alpha1.PluginDatabaseAccessOwnTables

	badFailPolicy := valid
	badFailPolicy.Name = "bad-policy"
	badFailPolicy.Spec.PluginID = "com.mattermost.badpolicy"
	badFailPolicy.Spec.HookFailPolicies = map[string]string{"UserWillLogIn": "fail_closed"}

	badHash := valid
	badHash.Name = "bad-hash"
	badHash.Spec.PluginID = "com.mattermost.badhash"
	badHash.Spec.PermissionsSHA256 = "not-a-sha"

	cm, err := BuildRegistryConfigMap(mm, []mmv2alpha1.MattermostPlugin{valid, ownTables, badFailPolicy, badHash})
	require.NoError(t, err)

	var coreDoc coreStaticYAMLFile
	require.NoError(t, yaml.Unmarshal([]byte(cm.Data[RegistryYAMLKey]), &coreDoc))
	require.Len(t, coreDoc.Plugins, 1)
	assert.Equal(t, "com.mattermost.valid", coreDoc.Plugins[0].PluginID)
	assert.False(t, coreDoc.Plugins[0].ConsentApproved, "runner without permissions_sha256 must not be marked consent_approved")

	emptyCM, err := BuildRegistryConfigMap(mm, nil)
	require.NoError(t, err)
	var emptyDoc coreStaticYAMLFile
	require.NoError(t, yaml.Unmarshal([]byte(emptyCM.Data[RegistryYAMLKey]), &emptyDoc))
	assert.Empty(t, emptyDoc.Plugins)
}

// TestDeploymentEnvMatchesSDKAndRunnerContract verifies rendered pod env vars use only the
// names read by Core's sdk/run.go and cmd/plugin-runner/main.go, never legacy drifted names.
func TestDeploymentEnvMatchesSDKAndRunnerContract(t *testing.T) {
	permSHA := strings.Repeat("a", 64)
	p := samplePlugin("com.mattermost.e2ev2")
	p.Spec.Version = "1.4.0"
	p.Spec.PermissionsSHA256 = permSHA
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	p.Spec.Database.Access = mmv2alpha1.PluginDatabaseAccessAllTables
	p.Spec.Env = []corev1.EnvVar{
		{Name: EnvPermissionsSHA256, Value: "spoofed"},
		{Name: EnvPluginVersion, Value: "9.9.9"},
	}

	dep := BuildDeployment(p, mmv2alpha1.TLSSecretName(p.Spec.PluginID), &DatabaseSecret{Name: "mm-db", Key: "uri"})
	envMap := map[string]string{}
	for _, e := range dep.Spec.Template.Spec.Containers[0].Env {
		envMap[e.Name] = e.Value
	}

	assert.Equal(t, "mtls", envMap["MM_PLUGIN_MODE"])
	assert.Equal(t, "native", envMap["MM_PLUGIN_RUNTIME"])
	assert.Equal(t, "1.4.0", envMap["MM_PLUGIN_VERSION"])
	assert.Equal(t, permSHA, envMap["MM_PLUGIN_PERMISSIONS_SHA256"])
	assert.Equal(t, ":8443", envMap["MM_PLUGIN_LISTEN_ADDR"])
	assert.Equal(t, ":9090", envMap["MM_PLUGIN_PROBE_ADDR"])
	assert.Equal(t, "https://mm-core-gateway.mattermost.svc:8444", envMap["MM_CORE_GATEWAY_URL"])
	assert.Equal(t, "mm-core-gateway.mattermost.svc", envMap["MM_CORE_GATEWAY_SAN"])
	assert.Equal(t, "all_tables", envMap["MM_PLUGIN_DB_ACCESS"])

	// Legacy drifted names must never reappear.
	assert.NotContains(t, envMap, "MM_PLUGIN_METRICS_ADDR")
	assert.NotContains(t, envMap, "MM_PLUGIN_BUNDLE_PATH")
}
