// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package mattermostplugin

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	k8sErrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/yaml"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
	pluginres "github.com/mattermost/mattermost-operator/pkg/plugin"
	plugintls "github.com/mattermost/mattermost-operator/pkg/plugin/tls"
)

func TestMattermostPluginEnvtestE2E(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS not set; skipping envtest integration test")
	}

	crdDir := filepath.Join("..", "..", "..", "config", "crd", "bases")
	testEnv := &envtest.Environment{
		CRDDirectoryPaths:     []string{crdDir},
		ErrorIfCRDPathMissing: true,
	}

	cfg, err := testEnv.Start()
	require.NoError(t, err)
	defer func() {
		require.NoError(t, testEnv.Stop())
	}()

	scheme := newTestScheme(t)
	k8sClient, err := client.New(cfg, client.Options{Scheme: scheme})
	require.NoError(t, err)

	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:  scheme,
		Metrics: metricsserver.Options{BindAddress: "0"},
	})
	require.NoError(t, err)
	require.NoError(t, NewMattermostPluginReconciler(mgr).SetupWithManager(mgr))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = mgr.Start(ctx)
	}()
	require.True(t, mgr.GetCache().WaitForCacheSync(ctx))

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "plugin-e2e"}}
	require.NoError(t, k8sClient.Create(ctx, ns))

	// 1. Verify OpenAPI CRD validation rejects replicas=0 (scale-to-zero forbidden in v2.0).
	zero := int32(0)
	invalidPlugin := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: "invalid-zero", Namespace: ns.Name},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:      "invalid",
			MattermostRef: corev1.LocalObjectReference{Name: "mm-e2e"},
			Image:         "mattermost/plugin-runner:v10.0.0",
			Replicas:      &zero,
		},
	}
	err = k8sClient.Create(ctx, invalidPlugin)
	require.Error(t, err, "CRD OpenAPI validation must reject replicas=0")

	// 2. Create parent Mattermost installation and Mode 2 github pilot CR.
	mm := &mmv1beta.Mattermost{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "mm-e2e",
			Namespace: ns.Name,
			Annotations: map[string]string{
				mmv2alpha1.AnnotationServerSHA: "sha-e2e-001",
			},
		},
		Spec: mmv1beta.MattermostSpec{
			Image:   "mattermost/mattermost-enterprise-edition",
			Version: "10.0.0",
		},
	}
	require.NoError(t, k8sClient.Create(ctx, mm))

	githubCR := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: "github-pilot", Namespace: ns.Name},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:         "github",
			MattermostRef:    corev1.LocalObjectReference{Name: mm.Name},
			Placement:        mmv2alpha1.PluginPlacementRemote,
			Runtime:          mmv2alpha1.PluginRuntimeRunner,
			Image:            "mattermost/plugin-runner:sha-e2e-001",
			ServerVersionSHA: "sha-e2e-001",
			Replicas:         int32Ptr(1),
			StaticFilters: map[string]mmv2alpha1.PluginStaticFilter{
				"MessageWillBePosted": {MessageContains: []string{"github.com/"}},
			},
		},
	}
	require.NoError(t, k8sClient.Create(ctx, githubCR))

	resName := mmv2alpha1.ResourceName("github")
	resKey := types.NamespacedName{Name: resName, Namespace: ns.Name}

	// Wait for Deployment, headless Service, NetworkPolicy, TLS Secret, and registry.yaml ConfigMap.
	var dep appsv1.Deployment
	require.Eventually(t, func() bool {
		return k8sClient.Get(ctx, resKey, &dep) == nil
	}, 10*time.Second, 100*time.Millisecond)

	// Verify Mode 2 Deployment invariants: maxUnavailable=0, maxSurge=1, no DB DSN, :9090 probes.
	assert.Equal(t, int32(0), dep.Spec.Strategy.RollingUpdate.MaxUnavailable.IntVal)
	assert.Equal(t, int32(1), dep.Spec.Strategy.RollingUpdate.MaxSurge.IntVal)
	c := dep.Spec.Template.Spec.Containers[0]
	for _, e := range c.Env {
		assert.NotEqual(t, pluginres.EnvPluginDBDSNFile, e.Name)
	}
	assert.Equal(t, pluginres.PortMetrics, c.ReadinessProbe.HTTPGet.Port.IntVal)

	// Verify empty CN and exact DNS SAN on minted TLS Secret.
	var tlsSecret corev1.Secret
	require.Eventually(t, func() bool {
		return k8sClient.Get(ctx, types.NamespacedName{Name: mmv2alpha1.TLSSecretName("github"), Namespace: ns.Name}, &tlsSecret) == nil
	}, 10*time.Second, 100*time.Millisecond)
	block, _ := pem.Decode(tlsSecret.Data[plugintls.KeyTLSCert])
	require.NotNil(t, block)
	leafCert, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)
	assert.Empty(t, leafCert.Subject.CommonName)
	assert.Equal(t, []string{mmv2alpha1.PluginSAN("github", ns.Name)}, leafCert.DNSNames)

	// Verify default-deny NetworkPolicy exists.
	var np networkingv1.NetworkPolicy
	require.NoError(t, k8sClient.Get(ctx, resKey, &np))
	assert.Equal(t, []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress}, np.Spec.PolicyTypes)

	// Verify registry.yaml ConfigMap contains github with staticFilters.
	var regCM corev1.ConfigMap
	require.Eventually(t, func() bool {
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: mmv2alpha1.RegistryConfigMapName(mm.Name), Namespace: ns.Name}, &regCM); err != nil {
			return false
		}
		var doc pluginres.RegistryDocument
		if err := yaml.Unmarshal([]byte(regCM.Data[pluginres.RegistryYAMLKey]), &doc); err != nil {
			return false
		}
		return len(doc.Plugins) == 1 && doc.Plugins[0].PluginID == "github"
	}, 10*time.Second, 100*time.Millisecond)

	// 3. Scale replicas 1 -> 2 creates PDB; 2 -> 1 deletes PDB.
	require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: githubCR.Name, Namespace: ns.Name}, githubCR))
	githubCR.Spec.Replicas = int32Ptr(2)
	require.NoError(t, k8sClient.Update(ctx, githubCR))

	var pdb policyv1.PodDisruptionBudget
	require.Eventually(t, func() bool {
		return k8sClient.Get(ctx, resKey, &pdb) == nil
	}, 10*time.Second, 100*time.Millisecond)
	assert.Equal(t, int32(1), pdb.Spec.MinAvailable.IntVal)

	require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: githubCR.Name, Namespace: ns.Name}, githubCR))
	githubCR.Spec.Replicas = int32Ptr(1)
	require.NoError(t, k8sClient.Update(ctx, githubCR))

	require.Eventually(t, func() bool {
		err := k8sClient.Get(ctx, resKey, &pdb)
		return k8sErrors.IsNotFound(err)
	}, 10*time.Second, 100*time.Millisecond)

	// 4. Version-skew rejection preserves existing Deployment image.
	require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: githubCR.Name, Namespace: ns.Name}, githubCR))
	githubCR.Spec.Image = "mattermost/plugin-runner:bad-sha"
	githubCR.Spec.ServerVersionSHA = "sha-mismatch-999"
	require.NoError(t, k8sClient.Update(ctx, githubCR))

	require.Eventually(t, func() bool {
		var cur mmv2alpha1.MattermostPlugin
		if err := k8sClient.Get(ctx, types.NamespacedName{Name: githubCR.Name, Namespace: ns.Name}, &cur); err != nil {
			return false
		}
		return cur.Status.State == mmv2alpha1.PluginStateSkewRejected
	}, 10*time.Second, 100*time.Millisecond)

	require.NoError(t, k8sClient.Get(ctx, resKey, &dep))
	assert.Equal(t, "mattermost/plugin-runner:sha-e2e-001", dep.Spec.Template.Spec.Containers[0].Image,
		"Existing Deployment image must remain unchanged after version-skew rejection")
}
