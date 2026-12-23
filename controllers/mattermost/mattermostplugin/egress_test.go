// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package mattermostplugin

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	k8sErrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
	pluginres "github.com/mattermost/mattermost-operator/pkg/plugin"
)

// Only the install setting is on; everything else is the default of the operator and the CRD.
func TestConsolePluginEgressEnvtest(t *testing.T) {
	cfg, c := startAPIServer(t)
	startOperator(t, cfg)
	ctx := t.Context()

	mm, caSecret, caBundle := setupSyncerTestFixtures(t)
	mm.Spec.PluginV2 = &mmv1beta.PluginV2{Enabled: true}
	require.NoError(t, c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: mm.Namespace}}))
	require.NoError(t, c.Create(ctx, caSecret))
	require.NoError(t, c.Create(ctx, mm))

	hash := strings.Repeat("a", 64)
	var payload atomic.Value
	send := func(github, metrics string) {
		common := `"enabled": true, "consent_approved": true, "protocol_version": 2, "runtime": "native", "source": "bundle",
			"permissions_sha256": "` + hash + `", "bundle_sha256": "` + hash + `"`
		payload.Store(`{"plugins": [{"plugin_id": "github", ` + common + github + `}, {"plugin_id": "metrics", ` + common + metrics + `}]}`)
	}
	core := newMockMTLSCoreServer(t, caBundle, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(payload.Load().(string)))
	}))
	syncCfg := mmv2alpha1.DesiredStateSyncerConfig{AllowConsoleInstalls: true}
	syncCfg.CoreDesiredStateURL = core.URL
	syncer := NewDesiredStateSyncer(c, logr.Discard(), syncCfg)

	key := func(id string) types.NamespacedName {
		return types.NamespacedName{Name: mmv2alpha1.ResourceName(id), Namespace: mm.Namespace}
	}
	getPlugin := func(id string) *mmv2alpha1.MattermostPlugin {
		p := &mmv2alpha1.MattermostPlugin{}
		require.NoError(t, c.Get(ctx, key(id), p))
		return p
	}
	// ports maps each open port to the CIDRs or "pods" that it is open to.
	ports := func(id string) map[int32][]string {
		np := &networkingv1.NetworkPolicy{}
		if c.Get(ctx, key(id), np) != nil {
			return nil
		}
		open := map[int32][]string{}
		for _, rule := range np.Spec.Egress {
			for _, port := range rule.Ports {
				open[port.Port.IntVal] = nil
				for _, peer := range rule.To {
					to := "pods"
					if peer.IPBlock != nil {
						to = peer.IPBlock.CIDR
					}
					open[port.Port.IntVal] = append(open[port.Port.IntVal], to)
				}
			}
		}
		return open
	}
	eventually := func(id string, want map[int32][]string) {
		t.Helper()
		require.EventuallyWithT(t, func(ct *assert.CollectT) {
			assert.Equal(ct, want, ports(id))
		}, 10*time.Second, 50*time.Millisecond)
	}
	closed := map[int32][]string{8444: {"pods"}, 53: nil}

	send("", "")
	require.NoError(t, syncer.SyncInstallation(ctx, mm))
	eventually("github", closed)
	eventually("metrics", closed)

	send(`, "egress_hosts": ["*.githubusercontent.com", "api.github.com"]`, `, "core_metrics": true, "privileged_approved": true`)
	require.NoError(t, syncer.SyncInstallation(ctx, mm))
	eventually("github", map[int32][]string{8444: {"pods"}, 53: nil, 80: {"0.0.0.0/0"}, 443: {"0.0.0.0/0"}})
	eventually("metrics", map[int32][]string{8444: {"pods"}, 53: nil, 8067: {"pods"}})
	require.EventuallyWithT(t, func(ct *assert.CollectT) {
		cond := meta.FindStatusCondition(getPlugin("github").Status.Conditions, ConditionEgressHostsEnforced)
		if assert.NotNil(ct, cond) {
			assert.Equal(ct, metav1.ConditionFalse, cond.Status)
			assert.Contains(ct, cond.Message, "api.github.com")
		}
		entries := readRegistry(t, c, mm.Name)
		if assert.Len(ct, entries, 2) {
			assert.Equal(ct, []string{"*.githubusercontent.com", "api.github.com"}, entries[0].EgressHosts)
			assert.True(ct, entries[1].CoreMetrics)
		}
	}, 10*time.Second, 50*time.Millisecond)

	// A second sync changes nothing.
	generation := getPlugin("github").Generation
	require.NoError(t, syncer.SyncInstallation(ctx, mm))
	assert.Equal(t, generation, getPlugin("github").Generation)

	// What a cluster admin adds stays, also when Core changes the plugin.
	require.EventuallyWithT(t, func(ct *assert.CollectT) {
		p := getPlugin("github")
		p.Spec.NetworkPolicy.Egress = &mmv2alpha1.PluginEgressSpec{AdditionalCIDRs: []string{"140.82.112.0/20"}}
		assert.NoError(ct, c.Update(ctx, p))
	}, 10*time.Second, 50*time.Millisecond)
	send(`, "version": "2.0.0"`, "")
	require.NoError(t, syncer.SyncInstallation(ctx, mm))
	assert.Equal(t, "2.0.0", getPlugin("github").Spec.Version)
	eventually("github", map[int32][]string{8444: {"pods"}, 53: nil, 80: {"140.82.112.0/20"}, 443: {"140.82.112.0/20"}})
	eventually("metrics", closed)
	require.EventuallyWithT(t, func(ct *assert.CollectT) {
		assert.Nil(ct, meta.FindStatusCondition(getPlugin("github").Status.Conditions, ConditionEgressHostsEnforced))
	}, 10*time.Second, 50*time.Millisecond)
	generation = getPlugin("github").Generation
	require.NoError(t, syncer.SyncInstallation(ctx, mm))
	assert.Equal(t, generation, getPlugin("github").Generation)
}

func TestCiliumPolicyIsDeletedWithItsHosts(t *testing.T) {
	mm, _, _ := setupSyncerTestFixtures(t)
	p := newRunnerPlugin(mm.Namespace, "jira", "")
	p.UID = "jira"
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	p.Spec.MattermostRef.Name = mm.Name
	p.Spec.Image = "mattermost/jira@sha256:" + strings.Repeat("a", 64)
	p.Spec.PermissionsSHA256 = strings.Repeat("b", 64)
	p.Spec.EgressHosts = []string{"*.atlassian.net"}
	p.Spec.NetworkPolicy.Egress = &mmv2alpha1.PluginEgressSpec{FQDNEngine: pluginres.FQDNEngineCilium}
	mm.Spec.PluginV2 = &mmv1beta.PluginV2{Enabled: true}
	r, c := newFakeReconciler(t, time.Now, mm, p)

	policy := func() error {
		_, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(p)})
		require.NoError(t, err)
		pol := &unstructured.Unstructured{}
		pol.SetGroupVersionKind(pluginres.CiliumNetworkPolicyGVK)
		return c.Get(t.Context(), types.NamespacedName{Name: pluginres.CiliumFQDNPolicyName(p), Namespace: p.Namespace}, pol)
	}
	require.NoError(t, policy())

	require.NoError(t, c.Get(t.Context(), client.ObjectKeyFromObject(p), p))
	p.Spec.EgressHosts = nil
	require.NoError(t, c.Update(t.Context(), p))
	assert.True(t, k8sErrors.IsNotFound(policy()))
}
