// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package mattermostplugin

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
	pluginres "github.com/mattermost/mattermost-operator/pkg/plugin"
)

// TestDesiredPluginContractWithCoreGatewayPayload feeds the exact JSON shape emitted by
// Core's gateway.LocalOperatorBundleStore (server/platform/services/pluginv2/gateway/operator_store.go)
// through DesiredStateSyncer over mTLS and verifies the Operator decodes and reconciles it.
func TestDesiredPluginContractWithCoreGatewayPayload(t *testing.T) {
	scheme := newTestScheme(t)
	mm, caSecret, caBundle := setupSyncerTestFixtures(t)
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(mm, caSecret).Build()

	sha := strings.Repeat("a", 64)
	permSHA := strings.Repeat("b", 64)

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
				"privileged_approved": true,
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
				"database_access": "all_tables",
				"privileged_approved": true,
				"replicas": 2,
				"max_replicas": 5
			},
			{
				"plugin_id": "com.mattermost.badaccess",
				"version": "0.2.0",
				"enabled": true,
				"source": "oci",
				"image": "ghcr.io/mattermost/badaccess@sha256:` + sha + `",
				"permissions_sha256": "` + permSHA + `",
				"consent_approved": true,
				"revision": 9,
				"database_access": "compliance_views"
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

	cfg := mmv2alpha1.DesiredStateSyncerConfig{AllowConsoleInstalls: true}
	cfg.CoreDesiredStateURL = srv.URL
	syncer := NewDesiredStateSyncer(k8sClient, logr.Discard(), cfg)

	ctx := context.Background()
	require.NoError(t, syncer.SyncInstallation(ctx, mm))

	v1Key := types.NamespacedName{Name: mmv2alpha1.ResourceName("com.mattermost.e2ev1"), Namespace: mm.Namespace}
	v1CR := &mmv2alpha1.MattermostPlugin{}
	require.NoError(t, k8sClient.Get(ctx, v1Key, v1CR))
	assert.Equal(t, "1.2.3", v1CR.Spec.Version)
	assert.Equal(t, mmv2alpha1.PluginRuntimeRunner, v1CR.Spec.Runtime)
	assert.Equal(t, mmv2alpha1.PluginPlacementRemote, v1CR.Spec.Placement)
	assert.Empty(t, v1CR.Spec.Database.Access)
	assert.True(t, v1CR.Spec.PrivilegedApproved)
	require.NotNil(t, v1CR.Spec.Replicas)
	assert.Equal(t, int32(2), *v1CR.Spec.Replicas)
	require.NotNil(t, v1CR.Spec.MaxReplicas)
	assert.Equal(t, int32(4), *v1CR.Spec.MaxReplicas)
	require.NotNil(t, v1CR.Spec.Bundle)
	assert.Equal(t, "https://mm-core-gateway.mattermost.svc:8444/v2/operator/bundles/com.mattermost.e2ev1/"+sha, v1CR.Spec.Bundle.BundleURL)
	assert.Equal(t, sha, v1CR.Spec.Bundle.BundleSHA256)
	assert.Equal(t, permSHA, v1CR.Annotations[pluginres.AnnotationCoreApprovedPermissionsSHA256])

	v2Key := types.NamespacedName{Name: mmv2alpha1.ResourceName("com.mattermost.e2ev2"), Namespace: mm.Namespace}
	v2CR := &mmv2alpha1.MattermostPlugin{}
	require.NoError(t, k8sClient.Get(ctx, v2Key, v2CR))
	assert.Equal(t, "2.1.0", v2CR.Spec.Version)
	assert.Equal(t, mmv2alpha1.PluginRuntimeNative, v2CR.Spec.Runtime)
	assert.Equal(t, mmv2alpha1.PluginDatabaseAccessAllTables, v2CR.Spec.Database.Access)
	assert.True(t, v2CR.Spec.PrivilegedApproved)
	assert.Equal(t, permSHA, v2CR.Annotations[pluginres.AnnotationCoreApprovedPermissionsSHA256])
	require.NotNil(t, v2CR.Spec.Replicas)
	assert.Equal(t, int32(2), *v2CR.Spec.Replicas)
	require.NotNil(t, v2CR.Spec.MaxReplicas)
	assert.Equal(t, int32(5), *v2CR.Spec.MaxReplicas)

	list := &mmv2alpha1.MattermostPluginList{}
	require.NoError(t, k8sClient.List(ctx, list))
	assert.Len(t, list.Items, 2)
}

// TestRBACRoleNoWildcardOnSecrets verifies config/rbac/role.yaml never grants wildcard '*'
// verbs on secrets.
func TestRBACRoleNoWildcardOnSecrets(t *testing.T) {
	rolePath := filepath.Join("..", "..", "..", "config", "rbac", "role.yaml")
	raw, err := os.ReadFile(rolePath)
	require.NoError(t, err)

	var role rbacv1.ClusterRole
	require.NoError(t, yaml.Unmarshal(raw, &role))

	sawSecretsRule := false
	for _, rule := range role.Rules {
		hasCoreGroup := false
		for _, g := range rule.APIGroups {
			if g == "" || g == "*" {
				hasCoreGroup = true
				break
			}
		}
		if !hasCoreGroup {
			continue
		}
		touchesSecrets := false
		for _, res := range rule.Resources {
			if res == "secrets" || res == "*" {
				touchesSecrets = true
				break
			}
		}
		if !touchesSecrets {
			continue
		}
		sawSecretsRule = true
		for _, v := range rule.Verbs {
			assert.NotEqual(t, "*", v, "config/rbac/role.yaml must not grant wildcard '*' verb on secrets")
		}
	}
	assert.True(t, sawSecretsRule, "config/rbac/role.yaml must explicitly declare secrets permissions")
}
