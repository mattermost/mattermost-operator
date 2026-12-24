// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

func int32Ptr(v int32) *int32 { return &v }
func boolPtr(v bool) *bool    { return &v }

func samplePlugin(id string) *mmv2alpha1.MattermostPlugin {
	return &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "plugin-" + id,
			Namespace: "mattermost",
		},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:      id,
			MattermostRef: corev1.LocalObjectReference{Name: "mm-prod"},
			Placement:     mmv2alpha1.PluginPlacementRemote,
			Runtime:       mmv2alpha1.PluginRuntimeRunner,
			Image:         "mattermost/plugin-runner:v10.0.0",
			Replicas:      int32Ptr(2),
			MaxReplicas:   int32Ptr(4),
			StaticFilters: map[string]mmv2alpha1.PluginStaticFilter{
				"MessageWillBePosted": {
					MessageContains: []string{"github.com/"},
				},
			},
		},
	}
}

func TestBuildDeploymentNoDSNByDefault(t *testing.T) {
	p := samplePlugin("github")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	dep := BuildDeployment(p, mmv2alpha1.TLSSecretName("github"), nil)

	require.Len(t, dep.Spec.Template.Spec.Containers, 1)
	c := dep.Spec.Template.Spec.Containers[0]

	assert.Equal(t, int32(0), dep.Spec.Strategy.RollingUpdate.MaxUnavailable.IntVal)
	assert.Equal(t, int32(1), dep.Spec.Strategy.RollingUpdate.MaxSurge.IntVal)

	require.NotNil(t, dep.Spec.Template.Spec.AutomountServiceAccountToken)
	assert.False(t, *dep.Spec.Template.Spec.AutomountServiceAccountToken)
	assert.True(t, *c.SecurityContext.RunAsNonRoot)
	assert.True(t, *c.SecurityContext.ReadOnlyRootFilesystem)
	assert.False(t, *c.SecurityContext.AllowPrivilegeEscalation)
	assert.Equal(t, []corev1.Capability{"ALL"}, c.SecurityContext.Capabilities.Drop)

	assert.Equal(t, "/livez", c.LivenessProbe.HTTPGet.Path)
	assert.Equal(t, PortMetrics, c.LivenessProbe.HTTPGet.Port.IntVal)
	assert.Equal(t, "/readyz", c.ReadinessProbe.HTTPGet.Path)
	assert.Equal(t, PortMetrics, c.ReadinessProbe.HTTPGet.Port.IntVal)

	require.NotNil(t, c.Lifecycle.PreStop.Sleep)
	assert.Equal(t, int64(10), c.Lifecycle.PreStop.Sleep.Seconds)

	envMap := map[string]string{}
	for _, e := range c.Env {
		envMap[e.Name] = e.Value
	}
	assert.Equal(t, "mtls", envMap[EnvPluginMode])
	assert.Equal(t, ":8443", envMap[EnvPluginListenAddr])
	assert.Equal(t, ":9090", envMap[EnvPluginProbeAddr])
	assert.Equal(t, "https://mm-core-gateway.mattermost.svc:8444", envMap[EnvPluginGatewayURL])
	assert.Equal(t, MountPathTLS, envMap[EnvPluginTLSDir])
	assert.NotContains(t, envMap, "MM_PLUGIN_POOL_DIVISOR")
	assert.NotContains(t, envMap, EnvPluginDBDSNFile, "a native plugin without database access must not get the DSN")

	for _, m := range c.VolumeMounts {
		assert.NotEqual(t, MountPathDB, m.MountPath)
		if m.MountPath == MountPathTLS {
			assert.Empty(t, m.SubPath, "TLS secret must never use subPath")
		}
	}
}

func TestBuildDeploymentWithDBAndSecretRefs(t *testing.T) {
	p := samplePlugin("com.mattermost.weave")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	p.Spec.Database.Access = mmv2alpha1.PluginDatabaseAccessAllTables
	p.Spec.Env = []corev1.EnvVar{
		{Name: EnvPluginDBAccess, Value: "own_tables"},
		{Name: EnvPluginDBDSNFile, Value: "/tmp/other"},
	}
	p.Spec.SecretRefs = []corev1.LocalObjectReference{{Name: "weave-encryption-key"}}
	p.Spec.Proxy = &mmv2alpha1.PluginProxySpec{
		HTTPSProxy: "http://proxy.corp:8080",
		NoProxy:    ".svc,.cluster.local",
	}

	dep := BuildDeployment(p, mmv2alpha1.TLSSecretName(p.Spec.PluginID), &DatabaseSecret{Name: "mm-db", Key: "uri", Version: "7"})
	c := dep.Spec.Template.Spec.Containers[0]

	envMap := map[string]string{}
	for _, e := range c.Env {
		envMap[e.Name] = e.Value
	}
	assert.Equal(t, "/var/run/secrets/mattermost/db/primary.dsn", envMap["MM_PLUGIN_DB_DSN_FILE"])
	assert.Equal(t, "all_tables", envMap["MM_PLUGIN_DB_ACCESS"])
	assert.Equal(t, "7", dep.Spec.Template.Annotations[AnnotationDatabaseSecretVersion])
	mode := int32(0400)
	assert.Contains(t, dep.Spec.Template.Spec.Volumes, corev1.Volume{
		Name: "db-dsn",
		VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
			SecretName:  "mm-db",
			Items:       []corev1.KeyToPath{{Key: "uri", Path: "primary.dsn"}},
			DefaultMode: &mode,
		}},
	}, "only the DSN's key may reach the pod")
	assert.Contains(t, c.VolumeMounts, corev1.VolumeMount{Name: "db-dsn", MountPath: "/var/run/secrets/mattermost/db", ReadOnly: true})
	assert.Equal(t, MountPathPluginSecrets, envMap[EnvPluginSecretsDir])
	assert.Equal(t, "http://proxy.corp:8080", envMap["HTTPS_PROXY"])
	assert.Equal(t, ".svc,.cluster.local", envMap["NO_PROXY"])
}

func TestBuildNetworkPolicyModesAndExclusions(t *testing.T) {
	// 1. Default Tier 0 plugin: blocks :5432 and :6379, excludes Core PG/Valkey via ipBlock.except.
	p := samplePlugin("github")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	p.Spec.NetworkPolicy.Egress = &mmv2alpha1.PluginEgressSpec{
		AdditionalCIDRs:     []string{"0.0.0.0/0"},
		BlockPrivateDefault: boolPtr(false),
		CorePostgresCIDRs:   []string{"10.10.1.5/32"},
		CoreValkeyCIDRs:     []string{"10.10.2.8/32"},
		DatabaseCIDRs:       []string{"10.10.1.5/32"}, // Must be ignored without database access!
	}
	np := BuildNetworkPolicy(p)
	require.NotNil(t, np)
	assert.Equal(t, []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress}, np.Spec.PolicyTypes)

	foundExceptPG := false
	foundExceptValkey := false
	for _, rule := range np.Spec.Egress {
		for _, port := range rule.Ports {
			assert.NotEqual(t, PortPostgres, port.Port.IntVal, "Tier 0 must never allow :5432 egress")
			assert.NotEqual(t, PortValkey, port.Port.IntVal, "Plugin must never allow :6379 egress")
		}
		for _, peer := range rule.To {
			if peer.IPBlock != nil {
				for _, ex := range peer.IPBlock.Except {
					if ex == "10.10.1.5/32" {
						foundExceptPG = true
					}
					if ex == "10.10.2.8/32" {
						foundExceptValkey = true
					}
				}
			}
		}
	}
	assert.True(t, foundExceptPG, "Core Postgres CIDR must be in ipBlock.except even when blockPrivateDefault=false")
	assert.True(t, foundExceptValkey, "Core Valkey CIDR must be in ipBlock.except even when blockPrivateDefault=false")

	// 2. all_tables: the database port, on DatabaseCIDRs if there are any, and still never :6379.
	p.Spec.Database.Access = mmv2alpha1.PluginDatabaseAccessAllTables
	databaseRules := func() []networkingv1.NetworkPolicyEgressRule {
		var rules []networkingv1.NetworkPolicyEgressRule
		for _, rule := range BuildNetworkPolicy(p).Spec.Egress {
			for _, port := range rule.Ports {
				assert.NotEqual(t, PortValkey, port.Port.IntVal)
				if port.Port.IntVal == PortPostgres {
					rules = append(rules, rule)
				}
			}
		}
		return rules
	}
	rules := databaseRules()
	require.Len(t, rules, 1)
	require.Len(t, rules[0].To, 1)
	assert.Equal(t, "10.10.1.5/32", rules[0].To[0].IPBlock.CIDR)

	p.Spec.NetworkPolicy.Egress = nil
	rules = databaseRules()
	require.Len(t, rules, 1)
	assert.Empty(t, rules[0].To)

	p.Spec.Database.Access = mmv2alpha1.PluginDatabaseAccessOwnTables
	assert.Empty(t, databaseRules())

	// 3. ExistingPolicy: Operator skips generating a NetworkPolicy.
	p.Spec.NetworkPolicy.ExistingPolicy = "corp-plugin-netpol"
	assert.Nil(t, BuildNetworkPolicy(p))
}

func TestCoreMetricsEgressIsOptIn(t *testing.T) {
	p := samplePlugin("com.mattermost.mattermost-plugin-metrics")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	metricsRules := func() []networkingv1.NetworkPolicyEgressRule {
		var rules []networkingv1.NetworkPolicyEgressRule
		for _, rule := range BuildNetworkPolicy(p).Spec.Egress {
			if rule.Ports[0].Port.IntVal == 8067 {
				rules = append(rules, rule)
			}
		}
		return rules
	}
	assert.Empty(t, metricsRules())
	p.Spec.NetworkPolicy.Egress = &mmv2alpha1.PluginEgressSpec{}
	assert.Empty(t, metricsRules())

	p.Spec.NetworkPolicy.Egress.CoreMetrics = true
	rules := metricsRules()
	require.Len(t, rules, 1)
	require.Len(t, rules[0].To, 1)
	assert.Equal(t, mmv1beta.MattermostSelectorLabels(p.Spec.MattermostRef.Name), rules[0].To[0].PodSelector.MatchLabels)
}

func TestRunnerEgressIsNotRestricted(t *testing.T) {
	p := samplePlugin("com.mattermost.calls")
	p.Spec.NetworkPolicy.Egress = &mmv2alpha1.PluginEgressSpec{AdditionalCIDRs: []string{"192.0.2.0/24"}}
	np := BuildNetworkPolicy(p)
	assert.Equal(t, []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}, np.Spec.PolicyTypes)
	assert.Empty(t, np.Spec.Egress)

	require.Len(t, np.Spec.Ingress, 2)
	hooks := np.Spec.Ingress[0]
	require.Len(t, hooks.From, 1)
	assert.Equal(t, mmv1beta.MattermostSelectorLabels(p.Spec.MattermostRef.Name), hooks.From[0].PodSelector.MatchLabels)
}

func TestHooksPortAndDatabaseAccessByRuntime(t *testing.T) {
	for runtime, want := range map[mmv2alpha1.PluginRuntime]int32{
		mmv2alpha1.PluginRuntimeRunner: 9443, // Calls listens on 8443.
		mmv2alpha1.PluginRuntimeNative: 8443,
	} {
		p := samplePlugin("com.mattermost.calls")
		p.Spec.Runtime = runtime

		c := BuildDeployment(p, "tls", nil).Spec.Template.Spec.Containers[0]
		assert.Contains(t, c.Env, corev1.EnvVar{Name: "MM_PLUGIN_LISTEN_ADDR", Value: fmt.Sprintf(":%d", want)})
		assert.Equal(t, want, c.Ports[0].ContainerPort)
		svcPort := BuildHeadlessService(p).Spec.Ports[0]
		assert.Equal(t, want, svcPort.Port)
		assert.Equal(t, want, svcPort.TargetPort.IntVal)
		assert.Equal(t, want, BuildNetworkPolicy(p).Spec.Ingress[0].Ports[0].Port.IntVal)

		cm, err := BuildRegistryConfigMap(&mmv1beta.Mattermost{}, []mmv2alpha1.MattermostPlugin{*p})
		require.NoError(t, err)
		var doc RegistryDocument
		require.NoError(t, yaml.Unmarshal([]byte(cm.Data[RegistryYAMLKey]), &doc))
		assert.Equal(t, want, doc.Plugins[0].Port)
		isRunner := runtime == mmv2alpha1.PluginRuntimeRunner
		assert.Equal(t, isRunner, doc.Plugins[0].DatabaseAccess == "all_tables")
		assert.Equal(t, isRunner, doc.Plugins[0].Privileged)
	}
}

func TestRunnerInheritsMattermostEnv(t *testing.T) {
	authKey := secretEnv("MM_CALLS_RTCD_AUTH_KEY", "calls", "auth-key")
	coreEnv := []corev1.EnvVar{
		authKey,
		{Name: "MM_CALLS_RTCD_URL", Value: "ws://rtcd:8045"},
		{Name: "MM_CLOUD_INSTALLATION_ID", Value: "from-mattermost"},
		{Name: "MM_CONFIG", Value: "postgres://mm:pw@db/mm"},
		{Name: "MM_SQLSETTINGS_DATASOURCE", Value: "postgres://mm:pw@db/mm"},
		{Name: "MM_CACHESETTINGS_REDISPASSWORD", Value: "pw"},
		{Name: EnvPluginID, Value: "other"},
	}
	p := samplePlugin("com.mattermost.calls")
	p.Spec.Env = []corev1.EnvVar{{Name: "MM_CLOUD_INSTALLATION_ID", Value: "from-plugin"}}
	env := func() map[string]corev1.EnvVar {
		got := map[string]corev1.EnvVar{}
		for _, e := range BuildDeploymentWithImages(p, "tls", nil, coreEnv, "", "").Spec.Template.Spec.Containers[0].Env {
			assert.NotContains(t, got, e.Name, "duplicate variable")
			got[e.Name] = e
		}
		return got
	}

	got := env()
	assert.Equal(t, authKey, got["MM_CALLS_RTCD_AUTH_KEY"], "a Secret reference must stay a reference")
	assert.Equal(t, "ws://rtcd:8045", got["MM_CALLS_RTCD_URL"].Value)
	assert.Equal(t, "from-plugin", got["MM_CLOUD_INSTALLATION_ID"].Value)
	assert.Equal(t, "com.mattermost.calls", got[EnvPluginID].Value)
	for _, name := range []string{"MM_CONFIG", "MM_SQLSETTINGS_DATASOURCE", "MM_CACHESETTINGS_REDISPASSWORD"} {
		assert.NotContains(t, got, name)
	}

	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	assert.NotContains(t, env(), "MM_CALLS_RTCD_URL")
}

func TestBuildPodDisruptionBudget(t *testing.T) {
	p := samplePlugin("jira")
	p.Spec.Replicas = int32Ptr(1)
	assert.Nil(t, BuildPodDisruptionBudget(p), "PDB must be omitted at 1 replica")

	p.Spec.Replicas = int32Ptr(2)
	pdb := BuildPodDisruptionBudget(p)
	require.NotNil(t, pdb)
	assert.Equal(t, int32(1), pdb.Spec.MinAvailable.IntVal)
	require.NotNil(t, pdb.Spec.UnhealthyPodEvictionPolicy)
	assert.Equal(t, policyv1.AlwaysAllow, *pdb.Spec.UnhealthyPodEvictionPolicy, "a waiting runner must not block a drain")

	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	assert.Nil(t, BuildPodDisruptionBudget(p).Spec.UnhealthyPodEvictionPolicy)
}

func TestWaitingRunnerIsNotAFailedRollout(t *testing.T) {
	p := samplePlugin("com.mattermost.calls")
	dep := BuildDeployment(p, "tls", nil)
	require.NotNil(t, dep.Spec.ProgressDeadlineSeconds)
	assert.Equal(t, int32(math.MaxInt32), *dep.Spec.ProgressDeadlineSeconds)
	assert.Nil(t, dep.Spec.Template.Spec.Containers[0].StartupProbe)

	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	assert.Nil(t, BuildDeployment(p, "tls", nil).Spec.ProgressDeadlineSeconds)
}

func TestBuildRegistryConfigMap(t *testing.T) {
	mm := &mmv1beta.Mattermost{
		ObjectMeta: metav1.ObjectMeta{Name: "mm-prod", Namespace: "mattermost"},
	}
	p1 := *samplePlugin("jira")
	p2 := *samplePlugin("github")
	cm, err := BuildRegistryConfigMap(mm, []mmv2alpha1.MattermostPlugin{p1, p2})
	require.NoError(t, err)
	assert.Equal(t, "mm-plugin-registry-mm-prod", cm.Name)

	var doc RegistryDocument
	require.NoError(t, yaml.Unmarshal([]byte(cm.Data[RegistryYAMLKey]), &doc))
	require.Len(t, doc.Plugins, 2)
	// Deterministically sorted by pluginID and aligned with Core's snake_case registry.yaml schema.
	assert.Contains(t, cm.Data[RegistryYAMLKey], "plugin_id: github")
	assert.Contains(t, cm.Data[RegistryYAMLKey], "namespace: mattermost")
	assert.Contains(t, cm.Data[RegistryYAMLKey], "service_name: ")
	assert.Contains(t, cm.Data[RegistryYAMLKey], "static_filters:")
	assert.Contains(t, cm.Data[RegistryYAMLKey], "message_contains:")
	assert.Equal(t, "github", doc.Plugins[0].PluginID)
	assert.Equal(t, "mattermost", doc.Plugins[0].Namespace)
	assert.Equal(t, []string{doc.Plugins[0].ServiceName}, doc.Plugins[0].Endpoints)
	assert.Equal(t, []string{"github.com/"}, doc.Plugins[0].StaticFilters["MessageWillBePosted"].MessageContains)
	assert.Equal(t, "jira", doc.Plugins[1].PluginID)
	assert.Equal(t, []string{doc.Plugins[1].ServiceName}, doc.Plugins[1].Endpoints)
}

func TestBuildRegistryConfigMapEndpointsAndScopes(t *testing.T) {
	mm := &mmv1beta.Mattermost{
		ObjectMeta: metav1.ObjectMeta{Name: "mm-prod", Namespace: "mattermost"},
	}

	remoteComma := *samplePlugin("com.example.mode2")
	remoteComma.Annotations = map[string]string{
		AnnotationAPIScopes: " posts:write , commands:write, posts:write , config:own ",
	}

	remoteJSON := *samplePlugin("com.example.mode4")
	remoteJSON.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	remoteJSON.Annotations = map[string]string{
		AnnotationAPIScopes: `["kv:own", "commands:write", "kv:own"]`,
	}

	inProc := *samplePlugin("com.example.local")
	inProc.Spec.Placement = mmv2alpha1.PluginPlacementInProcess

	cm, err := BuildRegistryConfigMap(mm, []mmv2alpha1.MattermostPlugin{remoteJSON, inProc, remoteComma})
	require.NoError(t, err)

	var doc RegistryDocument
	require.NoError(t, yaml.Unmarshal([]byte(cm.Data[RegistryYAMLKey]), &doc))
	require.Len(t, doc.Plugins, 3)

	// Sorted deterministically: local, mode2, mode4.
	assert.Equal(t, "com.example.local", doc.Plugins[0].PluginID)
	assert.Equal(t, mmv2alpha1.PluginPlacementInProcess, doc.Plugins[0].Placement)
	assert.Empty(t, doc.Plugins[0].Endpoints, "inProcess plugin must not populate remote endpoints")
	assert.Empty(t, doc.Plugins[0].Scopes)

	assert.Equal(t, "com.example.mode2", doc.Plugins[1].PluginID)
	assert.Equal(t, []string{doc.Plugins[1].ServiceName}, doc.Plugins[1].Endpoints)
	assert.Equal(t, []string{"commands:write", "config:own", "posts:write"}, doc.Plugins[1].Scopes)

	assert.Equal(t, "com.example.mode4", doc.Plugins[2].PluginID)
	assert.Equal(t, []string{doc.Plugins[2].ServiceName}, doc.Plugins[2].Endpoints)
	assert.Equal(t, []string{"commands:write", "kv:own"}, doc.Plugins[2].Scopes)
}

func TestBuildPluginDeploymentWithBundleLoader(t *testing.T) {
	bundleSHA := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	bundleURL := "https://mm-core-gateway.mattermost.svc:8444/v2/operator/bundles/com.mattermost.demo"

	p := samplePlugin("com.mattermost.demo")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	p.Spec.Image = ""
	p.Spec.Bundle = &mmv2alpha1.PluginBundleSource{
		BundleURL:    bundleURL,
		BundleSHA256: bundleSHA,
	}

	tlsSecret := mmv2alpha1.TLSSecretName(p.Spec.PluginID)
	dep := BuildDeploymentWithImages(p, tlsSecret, nil, nil, "registry.example.com/plugin-v2-loader:v2.1.0", "")

	podSpec := dep.Spec.Template.Spec
	require.NotNil(t, podSpec.AutomountServiceAccountToken)
	assert.False(t, *podSpec.AutomountServiceAccountToken)
	require.NotNil(t, podSpec.SecurityContext)
	assert.True(t, *podSpec.SecurityContext.RunAsNonRoot)
	assert.Equal(t, corev1.SeccompProfileTypeRuntimeDefault, podSpec.SecurityContext.SeccompProfile.Type)

	require.Len(t, podSpec.InitContainers, 1)
	initC := podSpec.InitContainers[0]
	assert.Equal(t, LoaderInitContainerName, initC.Name)
	assert.Equal(t, "registry.example.com/plugin-v2-loader:v2.1.0", initC.Image)

	initEnv := map[string]string{}
	for _, e := range initC.Env {
		initEnv[e.Name] = e.Value
	}
	assert.Equal(t, map[string]string{
		"PLUGIN_BUNDLE_URL":             bundleURL,
		"PLUGIN_BUNDLE_SHA256":          bundleSHA,
		"PLUGIN_BUNDLE_DIR":             MountPathPluginBundle,
		"PLUGIN_EXECUTABLE_LINK":        "/run/plugin-bundle/.executable",
		"PLUGIN_ROOT_LINK":              "/run/plugin-bundle/.root",
		"PLUGIN_TLS_CERT":               MountPathTLS + "/tls.crt",
		"PLUGIN_TLS_KEY":                MountPathTLS + "/tls.key",
		"PLUGIN_TLS_CA":                 MountPathTLS + "/ca.crt",
		"PLUGIN_MAX_COMPRESSED_BYTES":   "268435456",
		"PLUGIN_MAX_UNCOMPRESSED_BYTES": "1073741824",
	}, initEnv)

	require.NotNil(t, initC.SecurityContext)
	assert.True(t, *initC.SecurityContext.RunAsNonRoot)
	assert.True(t, *initC.SecurityContext.ReadOnlyRootFilesystem)
	assert.False(t, *initC.SecurityContext.AllowPrivilegeEscalation)
	assert.Equal(t, []corev1.Capability{"ALL"}, initC.SecurityContext.Capabilities.Drop)
	assert.Equal(t, corev1.SeccompProfileTypeRuntimeDefault, initC.SecurityContext.SeccompProfile.Type)

	initMounts := map[string]corev1.VolumeMount{}
	for _, m := range initC.VolumeMounts {
		initMounts[m.Name] = m
	}
	require.Contains(t, initMounts, "tls")
	assert.Equal(t, MountPathTLS, initMounts["tls"].MountPath)
	assert.True(t, initMounts["tls"].ReadOnly)
	require.Contains(t, initMounts, PluginBundleVolumeName)
	assert.Equal(t, MountPathPluginBundle, initMounts[PluginBundleVolumeName].MountPath)
	assert.False(t, initMounts[PluginBundleVolumeName].ReadOnly)

	foundBundleVol := false
	for _, v := range podSpec.Volumes {
		if v.Name == PluginBundleVolumeName && v.EmptyDir != nil {
			foundBundleVol = true
			require.NotNil(t, v.EmptyDir.SizeLimit)
			assert.Equal(t, int64(256<<20+1<<30), v.EmptyDir.SizeLimit.Value(),
				"the volume needs room for the largest archive and its extracted files at once")
		}
	}
	assert.True(t, foundBundleVol, "Deployment must declare plugin-bundle emptyDir volume")

	// Without spec.image, a native bundle plugin runs the extracted binary on the loader base image.
	require.Len(t, podSpec.Containers, 1)
	mainC := podSpec.Containers[0]
	assert.Equal(t, "registry.example.com/plugin-v2-loader:v2.1.0", mainC.Image)
	assert.Equal(t, []string{"/run/plugin-bundle/.executable"}, mainC.Command)
	assert.True(t, *mainC.SecurityContext.ReadOnlyRootFilesystem)
	foundMainBundleMount := false
	for _, m := range mainC.VolumeMounts {
		if m.Name == PluginBundleVolumeName && m.MountPath == MountPathPluginBundle && m.ReadOnly {
			foundMainBundleMount = true
		}
	}
	assert.True(t, foundMainBundleMount, "Main container must mount /run/plugin-bundle read-only")

	// The CR's loaderImage wins over the configured default.
	p.Spec.Bundle.LoaderImage = "custom.registry.io/my-loader:v9"
	depOverride := BuildDeploymentWithImages(p, tlsSecret, nil, nil, "registry.example.com/plugin-v2-loader:v2.1.0", "")
	assert.Equal(t, "custom.registry.io/my-loader:v9", depOverride.Spec.Template.Spec.InitContainers[0].Image)

	// With spec.image set, the main container uses the image's own entrypoint.
	p.Spec.Image = "registry.example.com/demo@sha256:" + strings.Repeat("c", 64)
	depWithImage := BuildDeploymentWithImages(p, tlsSecret, nil, nil, "registry.example.com/plugin-v2-loader:v2.1.0", "")
	assert.Equal(t, p.Spec.Image, depWithImage.Spec.Template.Spec.Containers[0].Image)
	assert.Empty(t, depWithImage.Spec.Template.Spec.Containers[0].Command)
	for _, e := range depWithImage.Spec.Template.Spec.InitContainers[0].Env {
		assert.NotEqual(t, EnvLoaderExecutableLink, e.Name, "the image brings its own executable, so the bundle needs none")
	}

	// Native v2 bundle plugin must NOT set MM_PLUGIN_V1_SUPERVISE.
	mainEnv := map[string]string{}
	for _, e := range mainC.Env {
		mainEnv[e.Name] = e.Value
	}
	assert.NotContains(t, mainEnv, EnvPluginV1Supervise)
	assert.Equal(t, "/run/plugin-bundle/.root", mainEnv[EnvPluginBundleDir])
}

func TestBuildPluginDeploymentV1RunnerBundle(t *testing.T) {
	bundleSHA := "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	bundleURL := "https://mm-core-gateway.mattermost.svc:8444/v2/operator/bundles/com.mattermost.v1-legacy"

	p := samplePlugin("com.mattermost.v1-legacy")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeRunner
	p.Spec.Image = ""
	p.Spec.Bundle = &mmv2alpha1.PluginBundleSource{
		BundleURL:    bundleURL,
		BundleSHA256: bundleSHA,
	}

	tlsSecret := mmv2alpha1.TLSSecretName(p.Spec.PluginID)
	dep := BuildDeploymentWithImages(
		p,
		tlsSecret,
		nil,
		nil,
		"registry.example.com/plugin-v2-loader:v2.1.0",
		"registry.example.com/plugin-runner:v10.5.0",
	)

	podSpec := dep.Spec.Template.Spec
	require.NotNil(t, podSpec.AutomountServiceAccountToken)
	assert.False(t, *podSpec.AutomountServiceAccountToken)
	assert.True(t, *podSpec.SecurityContext.RunAsNonRoot)

	// InitContainer must be plugin-v2-loader with exactly these PLUGIN_* env vars.
	require.Len(t, podSpec.InitContainers, 1)
	initC := podSpec.InitContainers[0]
	assert.Equal(t, LoaderInitContainerName, initC.Name)
	assert.Equal(t, "registry.example.com/plugin-v2-loader:v2.1.0", initC.Image)
	assert.True(t, *initC.SecurityContext.ReadOnlyRootFilesystem)
	assert.True(t, *initC.SecurityContext.RunAsNonRoot)

	initEnv := map[string]string{}
	for _, e := range initC.Env {
		initEnv[e.Name] = e.Value
	}
	assert.Equal(t, map[string]string{
		"PLUGIN_BUNDLE_URL":             bundleURL,
		"PLUGIN_BUNDLE_SHA256":          bundleSHA,
		"PLUGIN_BUNDLE_DIR":             MountPathPluginBundle,
		"PLUGIN_TLS_CERT":               MountPathTLS + "/tls.crt",
		"PLUGIN_TLS_KEY":                MountPathTLS + "/tls.key",
		"PLUGIN_TLS_CA":                 MountPathTLS + "/ca.crt",
		"PLUGIN_MAX_COMPRESSED_BYTES":   "268435456",
		"PLUGIN_MAX_UNCOMPRESSED_BYTES": "1073741824",
	}, initEnv)

	// Main container must run plugin-runner pointed at /run/plugin-bundle with MM_PLUGIN_V1_SUPERVISE=true.
	require.Len(t, podSpec.Containers, 1)
	mainC := podSpec.Containers[0]
	assert.Equal(t, "registry.example.com/plugin-runner:v10.5.0", mainC.Image)
	assert.True(t, *mainC.SecurityContext.ReadOnlyRootFilesystem)
	assert.True(t, *mainC.SecurityContext.RunAsNonRoot)

	mainEnv := map[string]string{}
	for _, e := range mainC.Env {
		mainEnv[e.Name] = e.Value
	}
	assert.Equal(t, "runner", mainEnv[EnvPluginRuntime])
	assert.Equal(t, MountPathPluginBundle, mainEnv[EnvLoaderBundleDir])
	assert.Equal(t, "true", mainEnv[EnvPluginV1Supervise])

	foundMainBundleMount := false
	for _, m := range mainC.VolumeMounts {
		if m.Name == PluginBundleVolumeName && m.MountPath == MountPathPluginBundle && m.ReadOnly {
			foundMainBundleMount = true
		}
	}
	assert.True(t, foundMainBundleMount, "plugin-runner main container must mount /run/plugin-bundle read-only")

	assert.Equal(t, "/var/run/mattermost/work", mainEnv["MM_PLUGIN_WORK_DIR"])
	assert.Contains(t, mainC.VolumeMounts, corev1.VolumeMount{Name: "workdir", MountPath: "/var/run/mattermost/work"})
	assert.Contains(t, mainC.VolumeMounts, corev1.VolumeMount{Name: PluginBundleVolumeName, MountPath: "/var/run/mattermost/work/plugins", ReadOnly: true})
	for _, v := range podSpec.Volumes {
		if v.EmptyDir != nil {
			assert.Nil(t, v.EmptyDir.SizeLimit, v.Name)
		}
	}

	// DefaultRunnerImage is used when no default is configured.
	depDefault := BuildDeploymentWithImages(p, tlsSecret, nil, nil, "registry.example.com/plugin-v2-loader:v2.1.0", "")
	assert.Equal(t, mmv2alpha1.DefaultRunnerImage, depDefault.Spec.Template.Spec.Containers[0].Image)
}
