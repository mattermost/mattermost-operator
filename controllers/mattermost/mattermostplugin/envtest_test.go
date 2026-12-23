// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package mattermostplugin

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	k8sErrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/yaml"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
	pluginres "github.com/mattermost/mattermost-operator/pkg/plugin"
	plugintls "github.com/mattermost/mattermost-operator/pkg/plugin/tls"
)

// startEnvtest runs the reconciler against a real kube-apiserver and returns an uncached client.
func startEnvtest(t *testing.T) (context.Context, client.Client) {
	t.Helper()
	cfg, k8sClient := startAPIServer(t)
	startOperator(t, cfg)
	return t.Context(), k8sClient
}

func startAPIServer(t *testing.T) (*rest.Config, client.Client) {
	t.Helper()
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS not set; skipping envtest integration test")
	}

	testEnv := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := testEnv.Start()
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, testEnv.Stop())
	})

	k8sClient, err := client.New(cfg, client.Options{Scheme: newTestScheme(t)})
	require.NoError(t, err)
	return cfg, k8sClient
}

// startOperator returns a function that stops the operator and waits until it has.
func startOperator(t *testing.T, cfg *rest.Config) (stop func()) {
	t.Helper()
	// Controller names are unique per process and every test starts its own manager.
	skipNameValidation := true
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:     newTestScheme(t),
		Metrics:    metricsserver.Options{BindAddress: "0"},
		Controller: ctrlconfig.Controller{SkipNameValidation: &skipNameValidation},
	})
	require.NoError(t, err)
	require.NoError(t, NewMattermostPluginReconciler(mgr).SetupWithManager(mgr))

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_ = mgr.Start(ctx)
	}()
	stop = func() {
		cancel()
		<-stopped
	}
	t.Cleanup(stop)
	require.True(t, mgr.GetCache().WaitForCacheSync(ctx))
	return stop
}

func TestOnInstallRunsOnceAcrossRestartsEnvtest(t *testing.T) {
	cfg, k8sClient := startAPIServer(t)
	ctx := t.Context()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "on-install"}}
	require.NoError(t, k8sClient.Create(ctx, ns))
	require.NoError(t, k8sClient.Create(ctx, &mmv1beta.Mattermost{ObjectMeta: metav1.ObjectMeta{Name: "mm", Namespace: ns.Name}}))
	p := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: "github", Namespace: ns.Name},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:           "github",
			MattermostRef:      corev1.LocalObjectReference{Name: "mm"},
			Image:              "mattermost/plugin-runner:v1",
			PrivilegedApproved: true,
			OnInstall:          &mmv2alpha1.PluginOnInstallSpec{Enabled: true},
		},
	}
	require.NoError(t, k8sClient.Create(ctx, p))
	eventually := func(what string, ok func() bool) {
		t.Helper()
		require.Eventually(t, func() bool {
			return k8sClient.Get(ctx, client.ObjectKeyFromObject(p), p) == nil && ok()
		}, 15*time.Second, 100*time.Millisecond, what)
	}
	change := func(edit func()) {
		t.Helper()
		require.NoError(t, retry.RetryOnConflict(retry.DefaultRetry, func() error {
			if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(p), p); err != nil {
				return err
			}
			edit()
			return k8sClient.Update(ctx, p)
		}))
	}
	jobExists := func(name string) bool {
		return k8sClient.Get(ctx, types.NamespacedName{Name: name, Namespace: ns.Name}, &batchv1.Job{}) == nil
	}

	stop := startOperator(t, cfg)
	eventually("the first Job", func() bool { return p.Status.OnInstallJobName != "" && jobExists(p.Status.OnInstallJobName) })
	jobName := p.Status.OnInstallJobName
	stop()

	// The Job finishes while the operator is down.
	job := &batchv1.Job{}
	jobKey := types.NamespacedName{Name: jobName, Namespace: ns.Name}
	require.NoError(t, k8sClient.Get(ctx, jobKey, job))
	require.Nil(t, job.Spec.TTLSecondsAfterFinished, "the Job must not expire before its result is recorded")
	job.Status.Succeeded = 1
	require.NoError(t, k8sClient.Status().Update(ctx, job))

	stop = startOperator(t, cfg)
	eventually("the recorded result and TTL", func() bool {
		return p.Status.OnInstallCompletedJobName == jobName &&
			k8sClient.Get(ctx, jobKey, job) == nil && job.Spec.TTLSecondsAfterFinished != nil
	})
	stop()

	// The TTL controller does not run in envtest.
	require.NoError(t, k8sClient.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationBackground)))
	startOperator(t, cfg)
	change(func() { p.Spec.Replicas = int32Ptr(3) })
	eventually("a rollout without a new Job", func() bool {
		dep := &appsv1.Deployment{}
		depKey := types.NamespacedName{Name: mmv2alpha1.ResourceName("github"), Namespace: ns.Name}
		return k8sClient.Get(ctx, depKey, dep) == nil && *dep.Spec.Replicas == 3
	})
	assert.False(t, jobExists(jobName), "OnInstall must not run again after its Job expired")

	change(func() { p.Spec.Image = "mattermost/plugin-runner:v2" })
	eventually("a Job for the new version", func() bool { return p.Status.OnInstallJobName != jobName && jobExists(p.Status.OnInstallJobName) })
}

type updateCounter struct {
	client.Client
	updates atomic.Int32
}

func (c *updateCounter) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	c.updates.Add(1)
	return c.Client.Update(ctx, obj, opts...)
}

func TestCRDInstalledEnvtest(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS not set; skipping envtest integration test")
	}
	bases := filepath.Join("..", "..", "..", "config", "crd", "bases")
	testEnv := &envtest.Environment{CRDDirectoryPaths: []string{filepath.Join(bases, "installation.mattermost.com_mattermosts.yaml")}}
	cfg, err := testEnv.Start()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, testEnv.Stop()) })

	installed := func() bool {
		c, clientErr := client.New(cfg, client.Options{Scheme: newTestScheme(t)})
		require.NoError(t, clientErr)
		ok, mapErr := CRDInstalled(c.RESTMapper())
		require.NoError(t, mapErr)
		return ok
	}
	assert.False(t, installed())

	_, err = envtest.InstallCRDs(cfg, envtest.CRDInstallOptions{
		Paths: []string{filepath.Join(bases, "installation.mattermost.com_mattermostplugins.yaml")},
	})
	require.NoError(t, err)
	assert.True(t, installed())
}

func TestMattermostPluginEnvtestE2E(t *testing.T) {
	ctx, k8sClient := startEnvtest(t)

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "plugin-e2e"}}
	require.NoError(t, k8sClient.Create(ctx, ns))

	// Scale-to-zero is forbidden in v2.0.
	zero := int32(0)
	invalidPlugin := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: "invalid-zero", Namespace: ns.Name},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:           "invalid",
			MattermostRef:      corev1.LocalObjectReference{Name: "mm-e2e"},
			Image:              "mattermost/plugin-runner:v10.0.0",
			PrivilegedApproved: true,
			Replicas:           &zero,
		},
	}
	require.Error(t, k8sClient.Create(ctx, invalidPlugin), "CRD OpenAPI validation must reject replicas=0")

	mm := &mmv1beta.Mattermost{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "mm-e2e",
			Namespace: ns.Name,
			Annotations: map[string]string{
				mmv2alpha1.AnnotationServerSHA: "sha-e2e-001",
			},
		},
		Spec: mmv1beta.MattermostSpec{
			Image:    "mattermost/mattermost-enterprise-edition",
			Version:  "10.0.0",
			Database: mmv1beta.Database{External: &mmv1beta.ExternalDatabase{Secret: "mm-e2e-db"}},
		},
	}
	require.NoError(t, k8sClient.Create(ctx, mm))
	require.NoError(t, k8sClient.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "mm-e2e-db", Namespace: ns.Name},
		StringData: map[string]string{"DB_CONNECTION_STRING": "postgres://mm@db/mm"},
	}))

	githubCR := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "github-pilot",
			Namespace: ns.Name,
			Annotations: map[string]string{
				pluginres.AnnotationAPIScopes: "commands:write, posts:read",
			},
		},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:           "github",
			MattermostRef:      corev1.LocalObjectReference{Name: mm.Name},
			Placement:          mmv2alpha1.PluginPlacementRemote,
			Runtime:            mmv2alpha1.PluginRuntimeRunner,
			Image:              "mattermost/plugin-runner:sha-e2e-001",
			PrivilegedApproved: true,
			ServerVersionSHA:   "sha-e2e-001",
			Replicas:           int32Ptr(1),
			StaticFilters: map[string]mmv2alpha1.PluginStaticFilter{
				"MessageWillBePosted": {MessageContains: []string{"github.com/"}},
			},
		},
	}
	require.NoError(t, k8sClient.Create(ctx, githubCR))

	resName := mmv2alpha1.ResourceName("github")
	resKey := types.NamespacedName{Name: resName, Namespace: ns.Name}

	var dep appsv1.Deployment
	require.Eventually(t, func() bool {
		return k8sClient.Get(ctx, resKey, &dep) == nil
	}, 10*time.Second, 100*time.Millisecond)

	assert.Equal(t, int32(0), dep.Spec.Strategy.RollingUpdate.MaxUnavailable.IntVal)
	assert.Equal(t, int32(1), dep.Spec.Strategy.RollingUpdate.MaxSurge.IntVal)
	c := dep.Spec.Template.Spec.Containers[0]
	for _, e := range c.Env {
		assert.NotEqual(t, pluginres.EnvPluginDBDSNFile, e.Name)
	}
	assert.Equal(t, pluginres.PortMetrics, c.ReadinessProbe.HTTPGet.Port.IntVal)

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

	var np networkingv1.NetworkPolicy
	require.NoError(t, k8sClient.Get(ctx, resKey, &np))
	assert.Equal(t, []networkingv1.PolicyType{networkingv1.PolicyTypeIngress, networkingv1.PolicyTypeEgress}, np.Spec.PolicyTypes)

	var regCM corev1.ConfigMap
	expectedSvc := mmv2alpha1.ResourceName("github") + "." + ns.Name + ".svc"
	require.Eventually(t, func() bool {
		if getErr := k8sClient.Get(ctx, types.NamespacedName{Name: mmv2alpha1.RegistryConfigMapName(mm.Name), Namespace: ns.Name}, &regCM); getErr != nil {
			return false
		}
		var doc pluginres.RegistryDocument
		if unmarshalErr := yaml.Unmarshal([]byte(regCM.Data[pluginres.RegistryYAMLKey]), &doc); unmarshalErr != nil {
			return false
		}
		return len(doc.Plugins) == 1 &&
			doc.Plugins[0].PluginID == "github" &&
			len(doc.Plugins[0].Endpoints) == 1 &&
			doc.Plugins[0].Endpoints[0] == expectedSvc &&
			len(doc.Plugins[0].Scopes) == 2 &&
			doc.Plugins[0].Scopes[0] == "commands:write" &&
			doc.Plugins[0].Scopes[1] == "posts:read"
	}, 10*time.Second, 100*time.Millisecond)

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
		getErr := k8sClient.Get(ctx, resKey, &pdb)
		return k8sErrors.IsNotFound(getErr)
	}, 10*time.Second, 100*time.Millisecond)

	require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: githubCR.Name, Namespace: ns.Name}, githubCR))
	githubCR.Spec.Image = "mattermost/plugin-runner:bad-sha"
	githubCR.Spec.ServerVersionSHA = "sha-mismatch-999"
	require.NoError(t, k8sClient.Update(ctx, githubCR))

	require.Eventually(t, func() bool {
		var cur mmv2alpha1.MattermostPlugin
		if getErr := k8sClient.Get(ctx, types.NamespacedName{Name: githubCR.Name, Namespace: ns.Name}, &cur); getErr != nil {
			return false
		}
		return cur.Status.State == mmv2alpha1.PluginStateSkewRejected
	}, 10*time.Second, 100*time.Millisecond)

	require.NoError(t, k8sClient.Get(ctx, resKey, &dep))
	assert.Equal(t, "mattermost/plugin-runner:sha-e2e-001", dep.Spec.Template.Spec.Containers[0].Image,
		"Existing Deployment image must remain unchanged after version-skew rejection")

	validDigest := "mattermost/plugin-weave@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	validHash := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	weaveCR := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: "weave-v2", Namespace: ns.Name},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:      "com.mattermost.weave",
			MattermostRef: corev1.LocalObjectReference{Name: mm.Name},
			Placement:     mmv2alpha1.PluginPlacementRemote,
			Runtime:       mmv2alpha1.PluginRuntimeNative,
			Image:         validDigest,
			Replicas:      int32Ptr(2),
			Autoscaling: &mmv2alpha1.PluginAutoscalingSpec{
				Enabled:     true,
				MinReplicas: int32Ptr(2),
				MaxReplicas: 6,
			},
			OnInstall: &mmv2alpha1.PluginOnInstallSpec{
				Enabled:  true,
				Revision: "v2.0.0",
			},
			NetworkPolicy: mmv2alpha1.PluginNetworkPolicySpec{
				SelfTest: &mmv2alpha1.PluginNetworkPolicySelfTestSpec{
					Enabled:        true,
					Image:          "mattermost/netpol-probe:v1",
					BlockedTargets: []string{"10.10.2.8:6379"},
				},
			},
		},
	}
	require.NoError(t, k8sClient.Create(ctx, weaveCR))

	require.Eventually(t, func() bool {
		var cur mmv2alpha1.MattermostPlugin
		if getErr := k8sClient.Get(ctx, types.NamespacedName{Name: weaveCR.Name, Namespace: ns.Name}, &cur); getErr != nil {
			return false
		}
		return cur.Status.State == mmv2alpha1.PluginStateApprovalRequired
	}, 10*time.Second, 100*time.Millisecond)

	require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: weaveCR.Name, Namespace: ns.Name}, weaveCR))
	weaveCR.Spec.PermissionsSHA256 = validHash
	require.NoError(t, k8sClient.Update(ctx, weaveCR))

	var installJobName string
	require.Eventually(t, func() bool {
		var cur mmv2alpha1.MattermostPlugin
		if getErr := k8sClient.Get(ctx, types.NamespacedName{Name: weaveCR.Name, Namespace: ns.Name}, &cur); getErr != nil {
			return false
		}
		installJobName = cur.Status.OnInstallJobName
		return installJobName != "" && cur.Status.SelfTestJobName != ""
	}, 10*time.Second, 100*time.Millisecond)

	weaveResKey := types.NamespacedName{Name: mmv2alpha1.ResourceName("com.mattermost.weave"), Namespace: ns.Name}
	err = k8sClient.Get(ctx, weaveResKey, &appsv1.Deployment{})
	assert.True(t, k8sErrors.IsNotFound(err), "Deployment must not be created until OnInstall Job succeeds")

	var installJob batchv1.Job
	require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: installJobName, Namespace: ns.Name}, &installJob))
	installJob.Status.Succeeded = 1
	require.NoError(t, k8sClient.Status().Update(ctx, &installJob))

	var hpa autoscalingv2.HorizontalPodAutoscaler
	require.Eventually(t, func() bool {
		return k8sClient.Get(ctx, weaveResKey, &hpa) == nil &&
			k8sClient.Get(ctx, weaveResKey, &appsv1.Deployment{}) == nil
	}, 10*time.Second, 100*time.Millisecond)
	assert.Equal(t, int32(2), *hpa.Spec.MinReplicas)
	assert.Equal(t, int32(6), hpa.Spec.MaxReplicas)

	// The shipped reference samples must pass the real CRD schema and preflight.
	sampleNS := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "waves-e2e"}}
	require.NoError(t, k8sClient.Create(ctx, sampleNS))
	sampleMM := &mmv1beta.Mattermost{
		ObjectMeta: metav1.ObjectMeta{Name: "mm-example", Namespace: sampleNS.Name},
		Spec:       mmv1beta.MattermostSpec{Image: "mattermost/mattermost-enterprise-edition", Version: "10.0.0"},
	}
	require.NoError(t, k8sClient.Create(ctx, sampleMM))

	sampleFiles, err := filepath.Glob(filepath.Join("..", "..", "..", "config", "samples", "plugin-v2", "wave*.yaml"))
	require.NoError(t, err)
	require.Len(t, sampleFiles, 5)

	for _, f := range sampleFiles {
		raw, readErr := os.ReadFile(f)
		require.NoError(t, readErr)
		sample := &mmv2alpha1.MattermostPlugin{}
		require.NoError(t, yaml.Unmarshal(raw, sample), "unmarshal %s", f)
		sample.Namespace = sampleNS.Name
		require.NoError(t, k8sClient.Create(ctx, sample), "create %s", f)
		require.NoError(t, pluginres.ValidateDigestPinned(sample), "digest pin %s", f)
		require.Empty(t, pluginres.ValidateConsent(sample), "consent %s", f)
		reason, _ := pluginres.MissingApproval(sample)
		require.Empty(t, reason, "approval %s", f)
		reason, _ = pluginres.RefusedDatabaseUse(sample, sampleMM)
		require.Empty(t, reason, "database %s", f)
		require.NoError(t, pluginres.ValidateClosedGuardReplicas(sample), "closed guard %s", f)
	}

	var caSecret corev1.Secret
	require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: mmv2alpha1.CASecretName(mm.Name), Namespace: ns.Name}, &caSecret))
	caBundle, err := plugintls.ParseCABundle(caSecret.Data)
	require.NoError(t, err)

	bundleSHA := strings.Repeat("e", 64)
	bundleURL := "https://mm-core-gateway.plugin-e2e.svc:8444/v2/operator/bundles/com.mattermost.console-demo"
	var returnBundle atomic.Bool
	returnBundle.Store(true)
	mockCore := newMockMTLSCoreServer(t, caBundle, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !returnBundle.Load() {
			_ = json.NewEncoder(w).Encode(DesiredPluginsResponse{Plugins: nil})
			return
		}
		_ = json.NewEncoder(w).Encode(DesiredPluginsResponse{
			Revision: 1,
			Plugins: []DesiredPlugin{
				{
					PluginID:          "com.mattermost.console-demo",
					Enabled:           true,
					Source:            SourceBundle,
					BundleURL:         bundleURL,
					BundleSHA256:      bundleSHA,
					Replicas:          1,
					PermissionsSHA256: bundleSHA,
					ConsentApproved:   true,
				},
			},
		})
	}))

	syncCfg := mmv2alpha1.DesiredStateSyncerConfig{AllowConsoleInstalls: true}
	syncCfg.CoreDesiredStateURL = mockCore.URL
	syncer := NewDesiredStateSyncer(k8sClient, logr.Discard(), syncCfg)
	require.NoError(t, syncer.SyncInstallation(ctx, mm))

	demoResKey := types.NamespacedName{Name: mmv2alpha1.ResourceName("com.mattermost.console-demo"), Namespace: ns.Name}
	var demoDep appsv1.Deployment
	require.Eventually(t, func() bool {
		return k8sClient.Get(ctx, demoResKey, &demoDep) == nil
	}, 10*time.Second, 100*time.Millisecond)

	require.Len(t, demoDep.Spec.Template.Spec.InitContainers, 1)
	loaderC := demoDep.Spec.Template.Spec.InitContainers[0]
	assert.Equal(t, pluginres.LoaderInitContainerName, loaderC.Name)
	assert.Equal(t, mmv2alpha1.DefaultLoaderImage, loaderC.Image)
	assert.True(t, *loaderC.SecurityContext.ReadOnlyRootFilesystem)
	assert.True(t, *loaderC.SecurityContext.RunAsNonRoot)
	assert.False(t, *demoDep.Spec.Template.Spec.AutomountServiceAccountToken)

	loaderEnv := map[string]string{}
	for _, e := range loaderC.Env {
		loaderEnv[e.Name] = e.Value
	}
	assert.Equal(t, bundleURL, loaderEnv[pluginres.EnvLoaderBundleURL])
	assert.Equal(t, bundleSHA, loaderEnv[pluginres.EnvLoaderBundleSHA256])

	returnBundle.Store(false)
	require.NoError(t, syncer.SyncInstallation(ctx, mm))
	require.Eventually(t, func() bool {
		getErr := k8sClient.Get(ctx, demoResKey, &mmv2alpha1.MattermostPlugin{})
		return k8sErrors.IsNotFound(getErr)
	}, 10*time.Second, 100*time.Millisecond)
	require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: githubCR.Name, Namespace: ns.Name}, &mmv2alpha1.MattermostPlugin{}))
	require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: weaveCR.Name, Namespace: ns.Name}, &mmv2alpha1.MattermostPlugin{}))

	privCR := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: "priv-e2e", Namespace: ns.Name},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:          "com.mattermost.priv-e2e",
			MattermostRef:     corev1.LocalObjectReference{Name: mm.Name},
			Placement:         mmv2alpha1.PluginPlacementRemote,
			Runtime:           mmv2alpha1.PluginRuntimeNative,
			ConfigSource:      mmv2alpha1.PluginConfigSourceConsole,
			PermissionsSHA256: validHash,
			Bundle: &mmv2alpha1.PluginBundleSource{
				BundleURL:    "https://mm-core-gateway.plugin-e2e.svc:8444/v2/operator/bundles/priv-e2e",
				BundleSHA256: bundleSHA,
			},
			Database: mmv2alpha1.PluginDatabaseSpec{
				Access: mmv2alpha1.PluginDatabaseAccessAllTables,
			},
		},
	}
	require.NoError(t, k8sClient.Create(ctx, privCR))

	privResKey := types.NamespacedName{Name: mmv2alpha1.ResourceName("com.mattermost.priv-e2e"), Namespace: ns.Name}
	require.Eventually(t, func() bool {
		var cur mmv2alpha1.MattermostPlugin
		if getErr := k8sClient.Get(ctx, types.NamespacedName{Name: privCR.Name, Namespace: ns.Name}, &cur); getErr != nil {
			return false
		}
		return cur.Status.State == mmv2alpha1.PluginStateApprovalRequired
	}, 10*time.Second, 100*time.Millisecond)
	err = k8sClient.Get(ctx, privResKey, &appsv1.Deployment{})
	assert.True(t, k8sErrors.IsNotFound(err), "Unapproved privileged CR must not create a Deployment")

	require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: privCR.Name, Namespace: ns.Name}, privCR))
	privCR.Spec.PrivilegedApproved = true
	require.NoError(t, k8sClient.Update(ctx, privCR))
	require.Eventually(t, func() bool {
		return k8sClient.Get(ctx, privResKey, &appsv1.Deployment{}) == nil
	}, 10*time.Second, 100*time.Millisecond)

	v1BundleURL := "https://mm-core-gateway.plugin-e2e.svc:8444/v2/operator/bundles/com.mattermost.v1-bundle"
	v1CR := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "v1-runner-e2e",
			Namespace: ns.Name,
			Labels: map[string]string{
				mmv2alpha1.LabelManagedBy: mmv2alpha1.ManagedByConsole,
			},
			Annotations: map[string]string{pluginres.AnnotationCoreApprovedPermissionsSHA256: validHash},
		},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PermissionsSHA256: validHash,
			PluginID:          "com.mattermost.v1-bundle",
			MattermostRef:     corev1.LocalObjectReference{Name: mm.Name},
			Placement:         mmv2alpha1.PluginPlacementRemote,
			Runtime:           mmv2alpha1.PluginRuntimeRunner,
			ConfigSource:      mmv2alpha1.PluginConfigSourceConsole,
			Bundle: &mmv2alpha1.PluginBundleSource{
				BundleURL:    v1BundleURL,
				BundleSHA256: bundleSHA,
			},
			PrivilegedApproved: true,
		},
	}
	require.NoError(t, k8sClient.Create(ctx, v1CR))

	v1ResKey := types.NamespacedName{Name: mmv2alpha1.ResourceName("com.mattermost.v1-bundle"), Namespace: ns.Name}
	var v1Dep appsv1.Deployment
	require.Eventually(t, func() bool {
		return k8sClient.Get(ctx, v1ResKey, &v1Dep) == nil
	}, 10*time.Second, 100*time.Millisecond)

	require.Len(t, v1Dep.Spec.Template.Spec.InitContainers, 1)
	v1Loader := v1Dep.Spec.Template.Spec.InitContainers[0]
	assert.Equal(t, pluginres.LoaderInitContainerName, v1Loader.Name)
	v1LoaderEnv := map[string]string{}
	for _, e := range v1Loader.Env {
		v1LoaderEnv[e.Name] = e.Value
	}
	assert.Equal(t, map[string]string{
		"PLUGIN_BUNDLE_URL":    v1BundleURL,
		"PLUGIN_BUNDLE_SHA256": bundleSHA,
		"PLUGIN_BUNDLE_DIR":    pluginres.MountPathPluginBundle,
		"PLUGIN_TLS_CERT":      pluginres.MountPathTLS + "/tls.crt",
		"PLUGIN_TLS_KEY":       pluginres.MountPathTLS + "/tls.key",
		"PLUGIN_TLS_CA":        pluginres.MountPathTLS + "/ca.crt",
	}, v1LoaderEnv)

	v1Main := v1Dep.Spec.Template.Spec.Containers[0]
	assert.Equal(t, mmv2alpha1.DefaultRunnerImage, v1Main.Image)
	assert.True(t, *v1Main.SecurityContext.ReadOnlyRootFilesystem)
	assert.False(t, *v1Dep.Spec.Template.Spec.AutomountServiceAccountToken)
	v1MainEnv := map[string]string{}
	for _, e := range v1Main.Env {
		v1MainEnv[e.Name] = e.Value
	}
	assert.Equal(t, pluginres.MountPathPluginBundle, v1MainEnv[pluginres.EnvLoaderBundleDir])
	assert.Equal(t, "true", v1MainEnv[pluginres.EnvPluginV1Supervise])

	for _, badAccess := range []string{"none", "durable_kv", "privileged", "compliance_views"} {
		badCR := &mmv2alpha1.MattermostPlugin{
			ObjectMeta: metav1.ObjectMeta{Name: "bad-access-" + strings.ReplaceAll(badAccess, "_", "-"), Namespace: ns.Name},
			Spec: mmv2alpha1.MattermostPluginSpec{
				PluginID:      "com.mattermost." + badAccess,
				MattermostRef: corev1.LocalObjectReference{Name: mm.Name},
				Placement:     mmv2alpha1.PluginPlacementRemote,
				Runtime:       mmv2alpha1.PluginRuntimeRunner,
				Image:         "mattermost/plugin-runner:sha-e2e-001",
				Database: mmv2alpha1.PluginDatabaseSpec{
					Access: mmv2alpha1.PluginDatabaseAccess(badAccess),
				},
			},
		}
		err := k8sClient.Create(ctx, badCR)
		require.Error(t, err, "CRD OpenAPI validation must reject database.access=%s", badAccess)
	}

	require.NoError(t, k8sClient.Get(ctx, v1ResKey, &v1Dep))
	if v1Dep.Spec.Template.Annotations == nil {
		v1Dep.Spec.Template.Annotations = map[string]string{}
	}
	const restartedAt = "2026-12-21T16:45:00Z"
	v1Dep.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] = restartedAt
	require.NoError(t, k8sClient.Update(ctx, &v1Dep))

	require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: v1CR.Name, Namespace: ns.Name}, v1CR))
	if v1CR.Annotations == nil {
		v1CR.Annotations = map[string]string{}
	}
	v1CR.Annotations["test.mattermost.com/trigger"] = "1"
	require.NoError(t, k8sClient.Update(ctx, v1CR))

	require.Eventually(t, func() bool {
		var cur appsv1.Deployment
		if err := k8sClient.Get(ctx, v1ResKey, &cur); err != nil {
			return false
		}
		return cur.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] == restartedAt
	}, 5*time.Second, 100*time.Millisecond)
}

func TestMattermostPluginEnvtestScale50CRs(t *testing.T) {
	ctx, k8sClient := startEnvtest(t)

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "plugin-scale-50"}}
	require.NoError(t, k8sClient.Create(ctx, ns))

	mm := &mmv1beta.Mattermost{
		ObjectMeta: metav1.ObjectMeta{Name: "mm-scale", Namespace: ns.Name},
		Spec: mmv1beta.MattermostSpec{
			Image:   "mattermost/mattermost-enterprise-edition",
			Version: "10.0.0",
		},
	}
	require.NoError(t, k8sClient.Create(ctx, mm))

	const totalCRs = 50
	permSHA := strings.Repeat("a", 64)
	digest := strings.Repeat("b", 64)
	for i := 0; i < totalCRs; i++ {
		pluginID := fmt.Sprintf("com.mattermost.scale-%02d", i)
		cr := &mmv2alpha1.MattermostPlugin{
			ObjectMeta: metav1.ObjectMeta{
				Name:      fmt.Sprintf("scale-%02d", i),
				Namespace: ns.Name,
			},
			Spec: mmv2alpha1.MattermostPluginSpec{
				PluginID:          pluginID,
				Version:           "1.0.0",
				MattermostRef:     corev1.LocalObjectReference{Name: mm.Name},
				Placement:         mmv2alpha1.PluginPlacementRemote,
				Runtime:           mmv2alpha1.PluginRuntimeNative,
				Image:             "ghcr.io/mattermost/scale@sha256:" + digest,
				PermissionsSHA256: permSHA,
			},
		}
		require.NoError(t, k8sClient.Create(ctx, cr))
	}

	require.Eventually(t, func() bool {
		deps := &appsv1.DeploymentList{}
		if err := k8sClient.List(ctx, deps, client.InNamespace(ns.Name)); err != nil {
			return false
		}
		if len(deps.Items) != totalCRs {
			return false
		}
		cm := &corev1.ConfigMap{}
		if err := k8sClient.Get(ctx, types.NamespacedName{
			Name:      mmv2alpha1.RegistryConfigMapName(mm.Name),
			Namespace: ns.Name,
		}, cm); err != nil {
			return false
		}
		var doc pluginres.RegistryDocument
		if err := yaml.Unmarshal([]byte(cm.Data[pluginres.RegistryYAMLKey]), &doc); err != nil {
			return false
		}
		return doc.SchemaVersion == pluginres.RegistrySchemaVersion && len(doc.Plugins) == totalCRs
	}, 60*time.Second, 250*time.Millisecond, "all 50 MattermostPlugin CRs must converge to Deployments and registry.yaml")
}

func TestMattermostPluginEnvtestCore16DesiredStateAndHashMismatch(t *testing.T) {
	ctx, k8sClient := startEnvtest(t)

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "plugin-core16"}}
	require.NoError(t, k8sClient.Create(ctx, ns))

	mm := &mmv1beta.Mattermost{
		ObjectMeta: metav1.ObjectMeta{Name: "mm-core16", Namespace: ns.Name},
		Spec: mmv1beta.MattermostSpec{
			PluginV2: &mmv1beta.PluginV2{Enabled: true},
			Image:    "mattermost/mattermost-enterprise-edition",
			Version:  "10.0.0",
		},
	}
	require.NoError(t, k8sClient.Create(ctx, mm))

	approvedHash := strings.Repeat("1", 64)
	mismatchedHash := strings.Repeat("2", 64)
	mismatchCR := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "hash-mismatch",
			Namespace: ns.Name,
			Annotations: map[string]string{
				pluginres.AnnotationCoreApprovedPermissionsSHA256: approvedHash,
			},
		},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:          "com.mattermost.mismatch",
			Version:           "1.0.0",
			MattermostRef:     corev1.LocalObjectReference{Name: mm.Name},
			Placement:         mmv2alpha1.PluginPlacementRemote,
			Runtime:           mmv2alpha1.PluginRuntimeNative,
			Image:             "ghcr.io/mattermost/mismatch@sha256:" + strings.Repeat("c", 64),
			PermissionsSHA256: mismatchedHash,
		},
	}
	require.NoError(t, k8sClient.Create(ctx, mismatchCR))

	require.Eventually(t, func() bool {
		var cur mmv2alpha1.MattermostPlugin
		if getErr := k8sClient.Get(ctx, types.NamespacedName{Name: mismatchCR.Name, Namespace: ns.Name}, &cur); getErr != nil {
			return false
		}
		return cur.Status.State == mmv2alpha1.PluginStateApprovalRequired
	}, 10*time.Second, 100*time.Millisecond)

	err := k8sClient.Get(ctx, types.NamespacedName{Name: mmv2alpha1.ResourceName(mismatchCR.Spec.PluginID), Namespace: ns.Name}, &appsv1.Deployment{})
	assert.True(t, k8sErrors.IsNotFound(err), "mismatched permissions hash must not create a Deployment")

	caBundle, err := plugintls.GenerateCA("mattermost-plugin-ca", time.Now().UTC(), 10*365*24*time.Hour)
	require.NoError(t, err)
	caSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      mmv2alpha1.CASecretName(mm.Name),
			Namespace: ns.Name,
		},
		Data: caBundle.SecretData(),
	}
	require.NoError(t, k8sClient.Create(ctx, caSecret))

	bundleSHA := strings.Repeat("d", 64)
	coreFixture := DesiredPluginsResponse{
		Revision: 42,
		Plugins: []DesiredPlugin{
			{
				PluginID:           "com.mattermost.core16demo",
				Version:            "3.2.1",
				Enabled:            true,
				Source:             SourceBundle,
				BundleSHA256:       bundleSHA,
				BundleURL:          "/v2/operator/bundles/com.mattermost.core16demo/" + bundleSHA,
				PermissionsSHA256:  approvedHash,
				ConsentApproved:    true,
				Revision:           42,
				ProtocolVersion:    2,
				Runtime:            mmv2alpha1.PluginRuntimeNative,
				PrivilegedApproved: false,
				Replicas:           1,
				MaxReplicas:        2,
			},
		},
	}

	var revoked atomic.Bool
	srv := newMockMTLSCoreServer(t, caBundle, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := DesiredPluginsResponse{Revision: 42, Plugins: slices.Clone(coreFixture.Plugins)}
		resp.Plugins[0].ConsentApproved = !revoked.Load()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))

	syncCfg := mmv2alpha1.DesiredStateSyncerConfig{AllowConsoleInstalls: true}
	syncCfg.CoreDesiredStateURL = srv.URL
	syncer := NewDesiredStateSyncer(k8sClient, logr.Discard(), syncCfg)
	require.NoError(t, syncer.SyncAll(ctx))

	depKey := types.NamespacedName{Name: mmv2alpha1.ResourceName("com.mattermost.core16demo"), Namespace: ns.Name}
	var dep appsv1.Deployment
	require.Eventually(t, func() bool {
		return k8sClient.Get(ctx, depKey, &dep) == nil
	}, 15*time.Second, 150*time.Millisecond)

	envMap := map[string]string{}
	for _, e := range dep.Spec.Template.Spec.Containers[0].Env {
		envMap[e.Name] = e.Value
	}
	assert.Equal(t, "3.2.1", envMap[pluginres.EnvPluginVersion])
	assert.Equal(t, approvedHash, envMap[pluginres.EnvPermissionsSHA256])

	counting := &updateCounter{Client: k8sClient}
	require.NoError(t, NewDesiredStateSyncer(counting, logr.Discard(), syncCfg).SyncAll(ctx))
	assert.Zero(t, counting.updates.Load(), "a sync without changes must not update the CR")

	revoked.Store(true)
	require.NoError(t, syncer.SyncAll(ctx))
	require.Eventually(t, func() bool {
		return k8sErrors.IsNotFound(k8sClient.Get(ctx, depKey, &dep))
	}, 15*time.Second, 150*time.Millisecond, "revoking the approval must stop the plugin")
}
