// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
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
	dep := BuildDeployment(p, mmv2alpha1.TLSSecretName("github"), "")

	require.Len(t, dep.Spec.Template.Spec.Containers, 1)
	c := dep.Spec.Template.Spec.Containers[0]

	// RollingUpdate strategy: maxUnavailable=0, maxSurge=1.
	assert.Equal(t, int32(0), dep.Spec.Strategy.RollingUpdate.MaxUnavailable.IntVal)
	assert.Equal(t, int32(1), dep.Spec.Strategy.RollingUpdate.MaxSurge.IntVal)

	// Restricted PodSecurity & zero-RBAC SA token disabled.
	require.NotNil(t, dep.Spec.Template.Spec.AutomountServiceAccountToken)
	assert.False(t, *dep.Spec.Template.Spec.AutomountServiceAccountToken)
	assert.True(t, *c.SecurityContext.RunAsNonRoot)
	assert.True(t, *c.SecurityContext.ReadOnlyRootFilesystem)
	assert.False(t, *c.SecurityContext.AllowPrivilegeEscalation)
	assert.Equal(t, []corev1.Capability{"ALL"}, c.SecurityContext.Capabilities.Drop)

	// Plaintext probes on :9090 (not :8443).
	assert.Equal(t, "/livez", c.LivenessProbe.HTTPGet.Path)
	assert.Equal(t, PortMetrics, c.LivenessProbe.HTTPGet.Port.IntVal)
	assert.Equal(t, "/readyz", c.ReadinessProbe.HTTPGet.Path)
	assert.Equal(t, PortMetrics, c.ReadinessProbe.HTTPGet.Port.IntVal)

	// Native sleep preStop (no shell required in distroless/scratch).
	require.NotNil(t, c.Lifecycle.PreStop.Sleep)
	assert.Equal(t, int64(10), c.Lifecycle.PreStop.Sleep.Seconds)

	// Normative MM_PLUGIN_* env vars, NO MM_PLUGIN_DB_DSN_FILE.
	envMap := map[string]string{}
	for _, e := range c.Env {
		envMap[e.Name] = e.Value
	}
	assert.Equal(t, "mtls", envMap[EnvPluginMode])
	assert.Equal(t, ":8443", envMap[EnvPluginListenAddr])
	assert.Equal(t, ":9090", envMap[EnvPluginProbeAddr])
	assert.Equal(t, "https://mm-core-gateway.mattermost.svc:8444", envMap[EnvPluginGatewayURL])
	assert.Equal(t, MountPathTLS, envMap[EnvPluginTLSDir])
	assert.Equal(t, "4", envMap[EnvPluginPoolDivisor])
	assert.NotContains(t, envMap, EnvPluginDBDSNFile, "Tier 0 / Mode 2 runner must not receive DB DSN env")

	// TLS mount must be directory mount (SubPath == "") and no db-dsn mount.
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
	p.Spec.Database.Tier = mmv2alpha1.PluginDatabaseTierOwnTables
	p.Spec.Database.PoolerMode = mmv2alpha1.PluginPoolerModeTransaction
	p.Spec.SecretRefs = []corev1.LocalObjectReference{{Name: "weave-encryption-key"}}
	p.Spec.Proxy = &mmv2alpha1.PluginProxySpec{
		HTTPSProxy: "http://proxy.corp:8080",
		NoProxy:    ".svc,.cluster.local",
	}

	dep := BuildDeployment(p, mmv2alpha1.TLSSecretName(p.Spec.PluginID), mmv2alpha1.DBSecretName(p.Spec.PluginID))
	c := dep.Spec.Template.Spec.Containers[0]

	envMap := map[string]string{}
	for _, e := range c.Env {
		envMap[e.Name] = e.Value
	}
	assert.Equal(t, PrimaryDSNFile, envMap[EnvPluginDBDSNFile])
	assert.Equal(t, "transaction", envMap[EnvPluginDBPoolerMode])
	assert.Equal(t, MountPathPluginSecrets, envMap[EnvPluginSecretsDir])
	assert.Equal(t, "http://proxy.corp:8080", envMap["HTTPS_PROXY"])
	assert.Equal(t, ".svc,.cluster.local", envMap["NO_PROXY"])
}

func TestBuildNetworkPolicyModesAndExclusions(t *testing.T) {
	// 1. Default Tier 0 plugin: blocks :5432 and :6379, excludes Core PG/Valkey via ipBlock.except.
	p := samplePlugin("github")
	p.Spec.NetworkPolicy.Egress = &mmv2alpha1.PluginEgressSpec{
		AdditionalCIDRs:     []string{"0.0.0.0/0"},
		BlockPrivateDefault: boolPtr(false),
		CorePostgresCIDRs:   []string{"10.10.1.5/32"},
		CoreValkeyCIDRs:     []string{"10.10.2.8/32"},
		DatabaseCIDRs:       []string{"10.10.1.5/32"}, // Must be ignored because tier == none!
	}
	np := BuildNetworkPolicy(p)
	require.NotNil(t, np)
	assert.Equal(t, []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress}, np.Spec.PolicyTypes)

	// Verify no egress rule allows port 5432 or 6379, and Core PG/Valkey are in ipBlock.except.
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

	// 2. Tier 1 own_tables plugin: allows :5432 to DatabaseCIDRs only, still never :6379.
	p.Spec.Database.Tier = mmv2alpha1.PluginDatabaseTierOwnTables
	npDB := BuildNetworkPolicy(p)
	foundDBPort := false
	for _, rule := range npDB.Spec.Egress {
		for _, port := range rule.Ports {
			assert.NotEqual(t, PortValkey, port.Port.IntVal)
			if port.Port.IntVal == PortPostgres {
				foundDBPort = true
			}
		}
	}
	assert.True(t, foundDBPort, "own_tables plugin with DatabaseCIDRs should allow :5432 egress")

	// 3. ExistingPolicy: Operator skips generating a NetworkPolicy.
	p.Spec.NetworkPolicy.ExistingPolicy = "corp-plugin-netpol"
	assert.Nil(t, BuildNetworkPolicy(p))
}

func TestBuildPodDisruptionBudget(t *testing.T) {
	p := samplePlugin("jira")
	p.Spec.Replicas = int32Ptr(1)
	assert.Nil(t, BuildPodDisruptionBudget(p), "PDB must be omitted at 1 replica")

	p.Spec.Replicas = int32Ptr(2)
	pdb := BuildPodDisruptionBudget(p)
	require.NotNil(t, pdb)
	assert.Equal(t, int32(1), pdb.Spec.MinAvailable.IntVal)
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

func TestBuildProvisionerJob(t *testing.T) {
	p := samplePlugin("com.mattermost.weave")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	p.Spec.Database.Tier = mmv2alpha1.PluginDatabaseTierNone
	assert.False(t, NeedsProvisionerJob(p))
	assert.Nil(t, BuildProvisionerJob(p, 1))

	p.Spec.Database.Tier = mmv2alpha1.PluginDatabaseTierOwnTables
	p.Spec.Database.Provisioner = &mmv2alpha1.PluginProvisionerSpec{
		Image:            "mattermost/plugin-db-provisioner:v2.0.0",
		CoreDBSecretName: "mm-prod-db",
	}
	assert.True(t, NeedsProvisionerJob(p))
	job := BuildProvisionerJob(p, 1)
	require.NotNil(t, job)
	assert.Equal(t, mmv2alpha1.ResourceName(p.Spec.PluginID)+"-provision-g1", job.Name)

	// Opt-out via existingSecret disables Provisioner Job.
	p.Spec.Database.ExistingSecret = "dba-preprovisioned-weave"
	assert.False(t, NeedsProvisionerJob(p))
}

func TestBuildDeploymentMultiDSNAndCredentialHelperSidecar(t *testing.T) {
	p := samplePlugin("com.mattermost.agents")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	p.Spec.Database.Tier = mmv2alpha1.PluginDatabaseTierOwnTables
	p.Spec.Database.ReplicaDsnEnabled = true
	p.Spec.Database.SessionDsnEnabled = true
	p.Spec.Database.CredentialHelper = &mmv2alpha1.PluginCredentialHelperSpec{
		Provider: "aws-iam",
		Image:    "mattermost/plugin-db-cred-helper:v2.0.0",
	}

	dep := BuildDeployment(p, mmv2alpha1.TLSSecretName(p.Spec.PluginID), "")
	require.Len(t, dep.Spec.Template.Spec.Containers, 2)
	mainC := dep.Spec.Template.Spec.Containers[0]
	sidecar := dep.Spec.Template.Spec.Containers[1]

	envMap := map[string]string{}
	for _, e := range mainC.Env {
		envMap[e.Name] = e.Value
	}
	assert.Equal(t, PrimaryDSNFile, envMap[EnvPluginDBDSNFile])
	assert.Equal(t, ReplicaDSNFile, envMap[EnvPluginDBReplicaDSNFile])
	assert.Equal(t, SessionDSNFile, envMap[EnvPluginDBSessionDSNFile])

	assert.Equal(t, "db-credential-helper", sidecar.Name)
	assert.Equal(t, "mattermost/plugin-db-cred-helper:v2.0.0", sidecar.Image)
	assert.False(t, sidecar.VolumeMounts[0].ReadOnly)

	// DB volume uses in-memory emptyDir when credential helper is active.
	foundMemVol := false
	for _, v := range dep.Spec.Template.Spec.Volumes {
		if v.Name == "db-dsn" && v.EmptyDir != nil && v.EmptyDir.Medium == corev1.StorageMediumMemory {
			foundMemVol = true
		}
	}
	assert.True(t, foundMemVol, "Credential helper must use in-memory emptyDir for DB DSN files")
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
	dep := BuildPluginDeployment(p, tlsSecret, "", "registry.example.com/plugin-v2-loader:v2.1.0")

	podSpec := dep.Spec.Template.Spec
	require.NotNil(t, podSpec.AutomountServiceAccountToken)
	assert.False(t, *podSpec.AutomountServiceAccountToken)
	require.NotNil(t, podSpec.SecurityContext)
	assert.True(t, *podSpec.SecurityContext.RunAsNonRoot)
	assert.Equal(t, corev1.SeccompProfileTypeRuntimeDefault, podSpec.SecurityContext.SeccompProfile.Type)

	// Verify plugin-v2-loader initContainer.
	require.Len(t, podSpec.InitContainers, 1)
	initC := podSpec.InitContainers[0]
	assert.Equal(t, LoaderInitContainerName, initC.Name)
	assert.Equal(t, "registry.example.com/plugin-v2-loader:v2.1.0", initC.Image)

	initEnv := map[string]string{}
	for _, e := range initC.Env {
		initEnv[e.Name] = e.Value
	}
	assert.Equal(t, map[string]string{
		"PLUGIN_BUNDLE_URL":    bundleURL,
		"PLUGIN_BUNDLE_SHA256": bundleSHA,
		"PLUGIN_BUNDLE_DIR":    MountPathPluginBundle,
		"PLUGIN_TLS_CERT":      MountPathTLS + "/tls.crt",
		"PLUGIN_TLS_KEY":       MountPathTLS + "/tls.key",
		"PLUGIN_TLS_CA":        MountPathTLS + "/ca.crt",
	}, initEnv)

	// Verify Restricted PodSecurity on initContainer.
	require.NotNil(t, initC.SecurityContext)
	assert.True(t, *initC.SecurityContext.RunAsNonRoot)
	assert.True(t, *initC.SecurityContext.ReadOnlyRootFilesystem)
	assert.False(t, *initC.SecurityContext.AllowPrivilegeEscalation)
	assert.Equal(t, []corev1.Capability{"ALL"}, initC.SecurityContext.Capabilities.Drop)
	assert.Equal(t, corev1.SeccompProfileTypeRuntimeDefault, initC.SecurityContext.SeccompProfile.Type)

	// Verify initContainer mounts: TLS (readOnly: true) and /run/plugin-bundle (RW).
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

	// Verify /run/plugin-bundle emptyDir volume exists.
	foundBundleVol := false
	for _, v := range podSpec.Volumes {
		if v.Name == PluginBundleVolumeName && v.EmptyDir != nil {
			foundBundleVol = true
		}
	}
	assert.True(t, foundBundleVol, "Deployment must declare plugin-bundle emptyDir volume")

	// Verify main container mounts /run/plugin-bundle readOnly and falls back to loader image when spec.image is empty.
	require.Len(t, podSpec.Containers, 1)
	mainC := podSpec.Containers[0]
	assert.Equal(t, "registry.example.com/plugin-v2-loader:v2.1.0", mainC.Image)
	assert.True(t, *mainC.SecurityContext.ReadOnlyRootFilesystem)
	foundMainBundleMount := false
	for _, m := range mainC.VolumeMounts {
		if m.Name == PluginBundleVolumeName && m.MountPath == MountPathPluginBundle && m.ReadOnly {
			foundMainBundleMount = true
		}
	}
	assert.True(t, foundMainBundleMount, "Main container must mount /run/plugin-bundle read-only")

	// Verify per-CR LoaderImage override takes precedence over defaultLoaderImage.
	p.Spec.Bundle.LoaderImage = "custom.registry.io/my-loader:v9"
	depOverride := BuildPluginDeployment(p, tlsSecret, "", "registry.example.com/plugin-v2-loader:v2.1.0")
	assert.Equal(t, "custom.registry.io/my-loader:v9", depOverride.Spec.Template.Spec.InitContainers[0].Image)

	// Native v2 bundle plugin must NOT set MM_PLUGIN_V1_SUPERVISE.
	mainEnv := map[string]string{}
	for _, e := range mainC.Env {
		mainEnv[e.Name] = e.Value
	}
	assert.NotContains(t, mainEnv, EnvPluginV1Supervise)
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
	dep := BuildPluginDeploymentWithImages(
		p,
		tlsSecret,
		"",
		"registry.example.com/plugin-v2-loader:v2.1.0",
		"registry.example.com/plugin-runner:v10.5.0",
	)

	podSpec := dep.Spec.Template.Spec
	require.NotNil(t, podSpec.AutomountServiceAccountToken)
	assert.False(t, *podSpec.AutomountServiceAccountToken)
	assert.True(t, *podSpec.SecurityContext.RunAsNonRoot)

	// InitContainer must be plugin-v2-loader with the exact 6 PLUGIN_* env vars.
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
		"PLUGIN_BUNDLE_URL":    bundleURL,
		"PLUGIN_BUNDLE_SHA256": bundleSHA,
		"PLUGIN_BUNDLE_DIR":    MountPathPluginBundle,
		"PLUGIN_TLS_CERT":      MountPathTLS + "/tls.crt",
		"PLUGIN_TLS_KEY":       MountPathTLS + "/tls.key",
		"PLUGIN_TLS_CA":        MountPathTLS + "/ca.crt",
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

	// DefaultRunnerImage used when BuildPluginDeployment 4-arg helper is called.
	depDefault := BuildPluginDeployment(p, tlsSecret, "", "registry.example.com/plugin-v2-loader:v2.1.0")
	assert.Equal(t, mmv2alpha1.DefaultRunnerImage, depDefault.Spec.Template.Spec.Containers[0].Image)
}
