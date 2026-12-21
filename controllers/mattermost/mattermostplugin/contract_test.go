// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package mattermostplugin

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

// TestDesiredPluginContractWithCoreGatewayPayload feeds the exact JSON shape emitted by
// Core's gateway.LocalOperatorBundleStore (server/platform/services/pluginv2/gateway/operator_store.go)
// through DesiredStateSyncer over mTLS and verifies Operator decodes and reconciles it cleanly.
func TestDesiredPluginContractWithCoreGatewayPayload(t *testing.T) {
	scheme := newTestScheme(t)
	mm, caSecret, caBundle := setupSyncerTestFixtures(t)
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(mm, caSecret).Build()

	sha := strings.Repeat("a", 64)
	permSHA := strings.Repeat("b", 64)

	// Exact JSON emitted by Core's gateway.DesiredPluginsResponse including the expanded contract fields:
	// protocol_version, runtime, database_tier, privileged_approved, replicas, and max_replicas.
	corePayload := `{
		"revision": 9,
		"plugins": [
			{
				"plugin_id": "com.mattermost.e2ev1",
				"version": "1.2.3",
				"enabled": true,
				"source": "bundle",
				"bundle_sha256": "` + sha + `",
				"bundle_url": "/v2/operator/bundles/com.mattermost.e2ev1/` + sha + `",
				"permissions_sha256": "` + permSHA + `",
				"consent_approved": true,
				"revision": 8,
				"protocol_version": 1,
				"runtime": "runner",
				"database_tier": "none",
				"privileged_approved": false,
				"replicas": 2,
				"max_replicas": 4
			},
			{
				"plugin_id": "com.mattermost.e2ev2",
				"version": "2.1.0",
				"enabled": true,
				"source": "oci",
				"image": "ghcr.io/mattermost/e2ev2@sha256:` + sha + `",
				"permissions_sha256": "` + permSHA + `",
				"consent_approved": true,
				"revision": 9,
				"protocol_version": 2,
				"runtime": "native",
				"database_tier": "privileged",
				"privileged_approved": true,
				"replicas": 2,
				"max_replicas": 5
			},
			{
				"plugin_id": "com.mattermost.badtier",
				"version": "0.2.0",
				"enabled": true,
				"source": "oci",
				"image": "ghcr.io/mattermost/badtier@sha256:` + sha + `",
				"permissions_sha256": "` + permSHA + `",
				"consent_approved": true,
				"revision": 9,
				"database_tier": "compliance_views"
			},
			{
				"plugin_id": "com.mattermost.disabled",
				"version": "0.1.0",
				"enabled": false,
				"source": "oci",
				"image": "ghcr.io/mattermost/disabled@sha256:` + sha + `",
				"permissions_sha256": "` + permSHA + `",
				"consent_approved": true,
				"revision": 6
			}
		]
	}`

	srv := newMockMTLSCoreServer(t, caBundle, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, DesiredPluginsPath, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(corePayload))
	}))

	cfg := mmv2alpha1.DefaultDesiredStateSyncerConfig()
	cfg.CoreDesiredStateURL = srv.URL
	syncer := NewDesiredStateSyncer(k8sClient, logr.Discard(), cfg)

	ctx := context.Background()
	require.NoError(t, syncer.SyncInstallation(ctx, mm))

	// Console-uploaded v1 bundle routes automatically to runtime: runner with replicas/maxReplicas.
	v1Key := types.NamespacedName{Name: mmv2alpha1.ResourceName("com.mattermost.e2ev1"), Namespace: mm.Namespace}
	v1CR := &mmv2alpha1.MattermostPlugin{}
	require.NoError(t, k8sClient.Get(ctx, v1Key, v1CR))
	assert.Equal(t, mmv2alpha1.PluginRuntimeRunner, v1CR.Spec.Runtime)
	assert.Equal(t, mmv2alpha1.PluginPlacementRemote, v1CR.Spec.Placement)
	assert.Equal(t, mmv2alpha1.PluginDatabaseTierNone, v1CR.Spec.Database.Tier)
	assert.False(t, v1CR.Spec.PrivilegedApproved)
	require.NotNil(t, v1CR.Spec.Replicas)
	assert.Equal(t, int32(2), *v1CR.Spec.Replicas)
	require.NotNil(t, v1CR.Spec.MaxReplicas)
	assert.Equal(t, int32(4), *v1CR.Spec.MaxReplicas)
	require.NotNil(t, v1CR.Spec.Bundle)
	assert.Equal(t, "https://mm-core-gateway.mattermost.svc:8444/v2/operator/bundles/com.mattermost.e2ev1/"+sha, v1CR.Spec.Bundle.BundleURL)
	assert.Equal(t, sha, v1CR.Spec.Bundle.BundleSHA256)

	// Privileged native v2 plugin propagates database_tier and privileged_approved.
	v2Key := types.NamespacedName{Name: mmv2alpha1.ResourceName("com.mattermost.e2ev2"), Namespace: mm.Namespace}
	v2CR := &mmv2alpha1.MattermostPlugin{}
	require.NoError(t, k8sClient.Get(ctx, v2Key, v2CR))
	assert.Equal(t, mmv2alpha1.PluginRuntimeNative, v2CR.Spec.Runtime)
	assert.Equal(t, mmv2alpha1.PluginDatabaseTierPrivileged, v2CR.Spec.Database.Tier)
	assert.True(t, v2CR.Spec.PrivilegedApproved)
	require.NotNil(t, v2CR.Spec.Replicas)
	assert.Equal(t, int32(2), *v2CR.Spec.Replicas)
	require.NotNil(t, v2CR.Spec.MaxReplicas)
	assert.Equal(t, int32(5), *v2CR.Spec.MaxReplicas)

	// Disabled plugin and legacy compliance_views plugin must not be created.
	list := &mmv2alpha1.MattermostPluginList{}
	require.NoError(t, k8sClient.List(ctx, list))
	assert.Len(t, list.Items, 2)
}
