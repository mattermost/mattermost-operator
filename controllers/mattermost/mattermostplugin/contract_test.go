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

	// Exact JSON emitted by Core's gateway.DesiredPluginsResponse (relative bundle_url, bool enabled, source, revision).
	corePayload := `{
		"revision": 7,
		"plugins": [
			{
				"plugin_id": "com.mattermost.e2ev2",
				"version": "1.2.3",
				"enabled": true,
				"source": "bundle",
				"bundle_sha256": "` + sha + `",
				"bundle_url": "/v2/operator/bundles/com.mattermost.e2ev2/` + sha + `",
				"permissions_sha256": "` + permSHA + `",
				"consent_approved": true,
				"revision": 7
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

	crKey := types.NamespacedName{Name: mmv2alpha1.ResourceName("com.mattermost.e2ev2"), Namespace: mm.Namespace}
	cr := &mmv2alpha1.MattermostPlugin{}
	require.NoError(t, k8sClient.Get(ctx, crKey, cr))
	assert.Equal(t, mmv2alpha1.PluginRuntimeNative, cr.Spec.Runtime)
	assert.Equal(t, mmv2alpha1.PluginPlacementRemote, cr.Spec.Placement)
	assert.Equal(t, permSHA, cr.Spec.PermissionsSHA256)
	require.NotNil(t, cr.Spec.Bundle)
	assert.Equal(t, "https://mm-core-gateway.mattermost.svc:8444/v2/operator/bundles/com.mattermost.e2ev2/"+sha, cr.Spec.Bundle.BundleURL)
	assert.Equal(t, sha, cr.Spec.Bundle.BundleSHA256)

	// Disabled plugin (enabled: false) must not be created.
	list := &mmv2alpha1.MattermostPluginList{}
	require.NoError(t, k8sClient.List(ctx, list))
	assert.Len(t, list.Items, 1)
}
