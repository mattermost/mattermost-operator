// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package mattermostplugin

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	k8sErrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
	pluginres "github.com/mattermost/mattermost-operator/pkg/plugin"
)

func TestStoppedConsolePluginKeepsAdminSettingsEnvtest(t *testing.T) {
	cfg, c := startAPIServer(t)
	startOperator(t, cfg)
	ctx := t.Context()

	mm, caSecret, caBundle := setupSyncerTestFixtures(t)
	external, dbSecret := newExternalDatabase(mm.Namespace, "postgres://mm@db/mm")
	mm.Spec = external.Spec
	require.NoError(t, c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: mm.Namespace}}))
	for _, obj := range []client.Object{caSecret, dbSecret, mm} {
		require.NoError(t, c.Create(ctx, obj))
	}

	hash := strings.Repeat("a", 64)
	plugin := DesiredPlugin{
		PluginID: "github", Version: "1.0.0", Enabled: true, Runtime: mmv2alpha1.PluginRuntimeNative,
		Source: SourceBundle, BundleSHA256: hash, PermissionsSHA256: hash, ConsentApproved: true, PrivilegedApproved: true,
		DatabaseAccess: mmv2alpha1.PluginDatabaseAccessAllTables, EgressHosts: []string{"api.github.com"},
	}
	var response atomic.Value
	core := newMockMTLSCoreServer(t, caBundle, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(response.Load())
	}))
	syncCfg := mmv2alpha1.DesiredStateSyncerConfig{AllowConsoleInstalls: true}
	syncCfg.CoreDesiredStateURL = core.URL
	syncer := NewDesiredStateSyncer(c, logr.Discard(), syncCfg)
	sync := func(plugins ...DesiredPlugin) {
		t.Helper()
		response.Store(DesiredPluginsResponse{Plugins: plugins})
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			require.NoError(ct, syncer.SyncInstallation(ctx, mm))
		}, 10*time.Second, 50*time.Millisecond)
	}
	key := types.NamespacedName{Name: mmv2alpha1.ResourceName("github"), Namespace: mm.Namespace}
	getPlugin := func() *mmv2alpha1.MattermostPlugin {
		t.Helper()
		p := &mmv2alpha1.MattermostPlugin{}
		require.NoError(t, c.Get(ctx, key, p))
		return p
	}

	sync(plugin)
	limits := corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("300Mi")}}
	minReplicas := int32(2)
	var want mmv2alpha1.MattermostPluginSpec
	require.EventuallyWithT(t, func(ct *assert.CollectT) {
		p := getPlugin()
		p.Spec.ImagePullPolicy = corev1.PullAlways
		p.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "registry"}}
		p.Spec.Autoscaling = &mmv2alpha1.PluginAutoscalingSpec{Enabled: true, MinReplicas: &minReplicas, MaxReplicas: 4}
		p.Spec.Resources = limits
		p.Spec.StaticFilters = map[string]mmv2alpha1.PluginStaticFilter{"MessageHasBeenPosted": {MessageContains: []string{"github"}}}
		p.Spec.NetworkPolicy.Egress = &mmv2alpha1.PluginEgressSpec{AdditionalCIDRs: []string{"140.82.112.0/20"}}
		p.Spec.TLS.RotateBeforeDays = 45
		p.Spec.Proxy = &mmv2alpha1.PluginProxySpec{HTTPSProxy: "http://proxy:3128"}
		p.Spec.SecretRefs = []corev1.LocalObjectReference{{Name: "extra"}}
		p.Spec.Env = []corev1.EnvVar{{Name: "TZ", Value: "UTC"}}
		p.Spec.Database.ConnectionLimit = 8
		require.NoError(ct, c.Update(ctx, p))
		want = *p.Spec.DeepCopy()
	}, 10*time.Second, 50*time.Millisecond)

	children := []client.Object{&appsv1.Deployment{}, &corev1.Service{}, &autoscalingv2.HorizontalPodAutoscaler{}}
	running := func() {
		t.Helper()
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			for _, obj := range children {
				require.NoError(ct, c.Get(ctx, key, obj), "%T", obj)
			}
			dep := &appsv1.Deployment{}
			require.NoError(ct, c.Get(ctx, key, dep))
			assert.True(ct, limits.Limits.Memory().Equal(*dep.Spec.Template.Spec.Containers[0].Resources.Limits.Memory()))
			assert.Len(ct, readRegistry(t, c, mm.Name), 1)
			assert.False(ct, pluginres.UnrestrictedByDefault(getPlugin()))
		}, 10*time.Second, 50*time.Millisecond)
	}
	sync(plugin)
	assert.Equal(t, want, getPlugin().Spec)
	running()

	stopped := func(reason string, registryEntries int) {
		t.Helper()
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			for _, obj := range children {
				assert.True(ct, k8sErrors.IsNotFound(c.Get(ctx, key, obj)), "%T", obj)
			}
			assert.Len(ct, readRegistry(t, c, mm.Name), registryEntries)
			status := getPlugin().Status
			assert.Equal(ct, mmv2alpha1.PluginStateDisabled, status.State)
			ready := meta.FindStatusCondition(status.Conditions, ConditionReady)
			require.NotNil(ct, ready)
			assert.Equal(ct, reason, ready.Reason)
		}, 10*time.Second, 50*time.Millisecond)
	}
	setPluginV2 := func(enabled bool) {
		t.Helper()
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			require.NoError(ct, c.Get(ctx, client.ObjectKeyFromObject(mm), mm))
			mm.Spec.PluginV2 = &mmv1beta.PluginV2{Enabled: enabled}
			require.NoError(ct, c.Update(ctx, mm))
		}, 10*time.Second, 50*time.Millisecond)
	}
	setPluginV2(false)
	stopped("PluginV2NotEnabled", 1)
	setPluginV2(true)
	running()

	disabled := plugin
	disabled.Enabled = false
	sync(disabled)
	stopped("Disabled", 0)

	sync(plugin)
	assert.Equal(t, want, getPlugin().Spec)
	running()

	// The API server refuses a connection limit without database access.
	plugin.Version, plugin.DatabaseAccess = "2.0.0", ""
	sync(plugin)
	p := getPlugin()
	assert.Equal(t, "2.0.0", p.Spec.Version)
	assert.Zero(t, p.Spec.Database.ConnectionLimit)
	assert.Equal(t, want.NetworkPolicy, p.Spec.NetworkPolicy)

	sync(disabled)
	sync()
	assert.True(t, k8sErrors.IsNotFound(c.Get(ctx, key, &mmv2alpha1.MattermostPlugin{})))

	// Core also lists disabled plugins that never ran in a pod.
	sync(disabled)
	assert.True(t, k8sErrors.IsNotFound(c.Get(ctx, key, &mmv2alpha1.MattermostPlugin{})))
}

func TestInProcessPluginDoesNotNeedPluginV2(t *testing.T) {
	mm := &mmv1beta.Mattermost{ObjectMeta: metav1.ObjectMeta{Name: "mm", Namespace: "mattermost"}}
	p := newRunnerPlugin("mattermost", "demo", "")
	p.Spec.Placement = mmv2alpha1.PluginPlacementInProcess
	r, c := newFakeReconciler(t, time.Now, mm, p)
	key := client.ObjectKeyFromObject(p)

	_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key})
	require.NoError(t, err)
	require.NoError(t, c.Get(t.Context(), key, p))
	assert.Equal(t, mmv2alpha1.PluginStateReady, p.Status.State)
}
