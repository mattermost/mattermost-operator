// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package mattermostplugin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	k8sErrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
	pluginres "github.com/mattermost/mattermost-operator/pkg/plugin"
	plugintls "github.com/mattermost/mattermost-operator/pkg/plugin/tls"
)

func readRegistry(t *testing.T, c client.Client, mmName string) []pluginres.RegistryEntry {
	t.Helper()
	cm := &corev1.ConfigMap{}
	require.NoError(t, c.Get(context.Background(), types.NamespacedName{Name: mmv2alpha1.RegistryConfigMapName(mmName), Namespace: "mattermost"}, cm))
	var doc pluginres.RegistryDocument
	require.NoError(t, yaml.Unmarshal([]byte(cm.Data[pluginres.RegistryYAMLKey]), &doc))
	return doc.Plugins
}

func TestReconcileCoreGatewayWithoutPlugins(t *testing.T) {
	mm := &mmv1beta.Mattermost{ObjectMeta: metav1.ObjectMeta{Name: "mm-prod", Namespace: "mattermost"}}
	r, c := newFakeReconciler(t, time.Now, mm)
	ctx := context.Background()

	require.NoError(t, ReconcileCoreGateway(ctx, c, r.Scheme, mm))

	secretKey := types.NamespacedName{Name: mmv2alpha1.CoreGatewayTLSSecretName(mm.Name), Namespace: mm.Namespace}
	secret := &corev1.Secret{}
	require.NoError(t, c.Get(ctx, secretKey, secret))
	for _, key := range []string{plugintls.KeyTLSCert, "tls.key", "ca.crt"} {
		assert.NotEmpty(t, secret.Data[key], key)
	}
	assert.Empty(t, readRegistry(t, c, mm.Name))

	cert := secret.Data[plugintls.KeyTLSCert]
	require.NoError(t, ReconcileCoreGateway(ctx, c, r.Scheme, mm))
	require.NoError(t, c.Get(ctx, secretKey, secret))
	assert.Equal(t, cert, secret.Data[plugintls.KeyTLSCert], "a valid certificate must not be replaced")
}

func TestRevokedApprovalStopsPlugin(t *testing.T) {
	hash := strings.Repeat("a", 64)
	for name, revoke := range map[string]func(p *mmv2alpha1.MattermostPlugin){
		"console": func(p *mmv2alpha1.MattermostPlugin) {
			delete(p.Annotations, pluginres.AnnotationCoreApprovedPermissionsSHA256)
		},
		"console, with another gate failing": func(p *mmv2alpha1.MattermostPlugin) {
			delete(p.Annotations, pluginres.AnnotationCoreApprovedPermissionsSHA256)
			p.Spec.Image = "mattermost/plugin-demo:unpinned"
		},
		"hash changed": func(p *mmv2alpha1.MattermostPlugin) { p.Spec.PermissionsSHA256 = strings.Repeat("b", 64) },
	} {
		t.Run(name, func(t *testing.T) {
			mm := &mmv1beta.Mattermost{ObjectMeta: metav1.ObjectMeta{Name: "mm-prod", Namespace: "mattermost"}, Spec: mmv1beta.MattermostSpec{PluginV2: &mmv1beta.PluginV2{Enabled: true}}}
			p := &mmv2alpha1.MattermostPlugin{
				ObjectMeta: metav1.ObjectMeta{
					Name: "demo", Namespace: "mattermost", UID: "demo-uid",
					Labels:      map[string]string{mmv2alpha1.LabelManagedBy: mmv2alpha1.ManagedByConsole},
					Annotations: map[string]string{pluginres.AnnotationCoreApprovedPermissionsSHA256: hash},
				},
				Spec: mmv2alpha1.MattermostPluginSpec{
					PluginID:          "com.example.demo",
					MattermostRef:     corev1.LocalObjectReference{Name: mm.Name},
					Runtime:           mmv2alpha1.PluginRuntimeNative,
					Image:             "mattermost/plugin-demo@sha256:" + strings.Repeat("c", 64),
					PermissionsSHA256: hash,
				},
			}
			r, c := newFakeReconciler(t, time.Now, mm, p)
			ctx := context.Background()
			key := client.ObjectKeyFromObject(p)
			resKey := types.NamespacedName{Name: mmv2alpha1.ResourceName(p.Spec.PluginID), Namespace: p.Namespace}
			reconcile := func() {
				_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
				require.NoError(t, err)
				require.NoError(t, c.Get(ctx, key, p))
			}

			reconcile()
			require.NoError(t, c.Get(ctx, resKey, &appsv1.Deployment{}))
			entries := readRegistry(t, c, mm.Name)
			require.Len(t, entries, 1)
			assert.True(t, entries[0].ConsentApproved)

			revoke(p)
			require.NoError(t, c.Update(ctx, p))
			reconcile()
			assert.True(t, k8sErrors.IsNotFound(c.Get(ctx, resKey, &appsv1.Deployment{})))
			assert.NoError(t, c.Get(ctx, resKey, &networkingv1.NetworkPolicy{}), "terminating pods must stay behind the NetworkPolicy")
			assert.True(t, meta.IsStatusConditionTrue(p.Status.Conditions, ConditionApprovalRequired))
			assert.False(t, readRegistry(t, c, mm.Name)[0].ConsentApproved)
		})
	}
}

func TestRevokedApprovalStopsRunningOnInstallJob(t *testing.T) {
	mm, dbSecret := newExternalDatabase("mattermost", "postgres://mm@db/mm")
	mm.Name = "mm-prod"
	p := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: "github", Namespace: "mattermost", UID: "github-uid"},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:           "github",
			MattermostRef:      corev1.LocalObjectReference{Name: mm.Name},
			Image:              "mattermost/plugin-runner:v10.0.0",
			PrivilegedApproved: true,
			OnInstall:          &mmv2alpha1.PluginOnInstallSpec{Enabled: true, Revision: "r1", Command: []string{"/migrate"}},
		},
	}
	r, c := newFakeReconciler(t, time.Now, mm, dbSecret, p)
	ctx := context.Background()
	key := client.ObjectKeyFromObject(p)
	setApproved := func(approved bool) {
		require.NoError(t, c.Get(ctx, key, p))
		p.Spec.PrivilegedApproved = approved
		require.NoError(t, c.Update(ctx, p))
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		require.NoError(t, err)
		require.NoError(t, c.Get(ctx, key, p))
	}

	setApproved(true)
	jobKey := types.NamespacedName{Name: p.Status.OnInstallJobName, Namespace: p.Namespace}
	require.NoError(t, c.Get(ctx, jobKey, &batchv1.Job{}))
	setApproved(false)
	assert.True(t, k8sErrors.IsNotFound(c.Get(ctx, jobKey, &batchv1.Job{})))

	setApproved(true)
	completeJob(t, c, jobKey.Name)
	setApproved(false)
	assert.NoError(t, c.Get(ctx, jobKey, &batchv1.Job{}), "a finished Job must not run again after a new approval")
}

func TestDeletedPluginLeavesRegistry(t *testing.T) {
	mm := &mmv1beta.Mattermost{ObjectMeta: metav1.ObjectMeta{Name: "mm-prod", Namespace: "mattermost"}}
	other := &mmv1beta.Mattermost{ObjectMeta: metav1.ObjectMeta{Name: "mm-other", Namespace: "mattermost"}}
	p := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: "github", Namespace: "mattermost"},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:           "github",
			MattermostRef:      corev1.LocalObjectReference{Name: mm.Name},
			Image:              "mattermost/plugin-runner:v10.0.0",
			PrivilegedApproved: true,
		},
	}
	r, c := newFakeReconciler(t, time.Now, mm, other, p)
	ctx := context.Background()
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(p)}

	_, err := r.Reconcile(ctx, req)
	require.NoError(t, err)
	require.Len(t, readRegistry(t, c, mm.Name), 1)
	require.NoError(t, c.Get(ctx, req.NamespacedName, p))
	assert.True(t, meta.IsStatusConditionFalse(p.Status.Conditions, ConditionPluginV2Enabled))

	require.NoError(t, c.Delete(ctx, p))
	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
	assert.Empty(t, readRegistry(t, c, mm.Name))
	otherKey := types.NamespacedName{Name: mmv2alpha1.RegistryConfigMapName(other.Name), Namespace: other.Namespace}
	assert.True(t, k8sErrors.IsNotFound(c.Get(ctx, otherKey, &corev1.ConfigMap{})))
}

func TestInstallManifestHasPluginCRDAndRBAC(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	raw, err := os.ReadFile(filepath.Join(root, "docs", "mattermost-operator", "mattermost-operator.yaml"))
	require.NoError(t, err)
	manifest := map[string][]byte{}
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		var obj metav1.PartialObjectMetadata
		require.NoError(t, yaml.Unmarshal([]byte(doc), &obj))
		manifest[obj.Kind+"/"+obj.Name] = []byte(doc)
	}

	for _, crd := range []string{"mattermosts", "mattermostplugins"} {
		want, readErr := os.ReadFile(filepath.Join(root, "config", "crd", "bases", "installation.mattermost.com_"+crd+".yaml"))
		require.NoError(t, readErr)
		var wantCRD, gotCRD struct {
			Spec map[string]any `json:"spec"`
		}
		require.NoError(t, yaml.Unmarshal(want, &wantCRD))
		require.NoError(t, yaml.Unmarshal(manifest["CustomResourceDefinition/"+crd+".installation.mattermost.com"], &gotCRD))
		assert.Equal(t, wantCRD.Spec["versions"], gotCRD.Spec["versions"], "%s is out of date; run make yaml", crd)
	}

	var wantRole, gotRole rbacv1.ClusterRole
	want, err := os.ReadFile(filepath.Join(root, "config", "rbac", "role.yaml"))
	require.NoError(t, err)
	require.NoError(t, yaml.Unmarshal(want, &wantRole))
	require.NoError(t, yaml.Unmarshal(manifest["ClusterRole/"+wantRole.Name], &gotRole))
	assert.Equal(t, wantRole.Rules, gotRole.Rules, "run make yaml")
}

func TestSecondInstallationInNamespaceIsRefused(t *testing.T) {
	first := &mmv1beta.Mattermost{ObjectMeta: metav1.ObjectMeta{Name: "mm-first", Namespace: "mattermost", UID: "first"}}
	second := &mmv1beta.Mattermost{ObjectMeta: metav1.ObjectMeta{Name: "mm-second", Namespace: "mattermost", UID: "second"}, Spec: mmv1beta.MattermostSpec{PluginV2: &mmv1beta.PluginV2{Enabled: true}}}
	p := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: "github", Namespace: "mattermost"},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:           "github",
			MattermostRef:      corev1.LocalObjectReference{Name: second.Name},
			Image:              "mattermost/plugin-runner:v10.0.0",
			PrivilegedApproved: true,
		},
	}
	r, c := newFakeReconciler(t, time.Now, first, second, p)
	ctx := context.Background()
	svcKey := types.NamespacedName{Name: mmv2alpha1.CoreGatewayServiceName, Namespace: "mattermost"}

	require.NoError(t, ReconcileCoreGateway(ctx, c, r.Scheme, first))
	before := &corev1.Service{}
	require.NoError(t, c.Get(ctx, svcKey, before))

	assert.ErrorContains(t, ReconcileCoreGateway(ctx, c, r.Scheme, second), `belongs to Mattermost "mm-first"`)
	_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(p)})
	require.ErrorIs(t, err, errGatewayInUse)
	require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(p), p))
	ready := meta.FindStatusCondition(p.Status.Conditions, ConditionReady)
	require.NotNil(t, ready)
	assert.Equal(t, "CoreGatewayInUse", ready.Reason)

	after := &corev1.Service{}
	require.NoError(t, c.Get(ctx, svcKey, after))
	assert.Equal(t, before.Spec, after.Spec)
	require.NoError(t, ReconcileCoreGateway(ctx, c, r.Scheme, first))
}

func TestFailedOnInstallJobExpires(t *testing.T) {
	mm, dbSecret := newExternalDatabase("mattermost", "postgres://mm@db/mm")
	mm.Name = "mm-prod"
	p := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: "github", Namespace: "mattermost"},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:           "github",
			MattermostRef:      corev1.LocalObjectReference{Name: mm.Name},
			Image:              "mattermost/plugin-runner:v10.0.0",
			PrivilegedApproved: true,
			OnInstall:          &mmv2alpha1.PluginOnInstallSpec{Enabled: true, Command: []string{"/migrate"}},
		},
	}
	r, c := newFakeReconciler(t, time.Now, mm, dbSecret, p)
	ctx := context.Background()
	reconcile := func() {
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(p)})
		require.NoError(t, err)
		require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(p), p))
	}

	reconcile()
	job := &batchv1.Job{}
	jobKey := types.NamespacedName{Name: p.Status.OnInstallJobName, Namespace: p.Namespace}
	require.NoError(t, c.Get(ctx, jobKey, job))
	assert.Nil(t, job.Spec.TTLSecondsAfterFinished)
	job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue}}
	require.NoError(t, c.Status().Update(ctx, job))

	reconcile()
	require.NoError(t, c.Get(ctx, jobKey, job))
	assert.NotNil(t, job.Spec.TTLSecondsAfterFinished)
	assert.Empty(t, p.Status.OnInstallCompletedJobName)

	require.NoError(t, c.Delete(ctx, job))
	reconcile()
	require.NoError(t, c.Get(ctx, jobKey, job), "a failed OnInstall must be retried")
	require.Nil(t, job.Spec.TTLSecondsAfterFinished)

	p.Spec.OnInstall.Revision = "r2"
	require.NoError(t, c.Update(ctx, p))
	reconcile()
	assert.NotEqual(t, jobKey.Name, p.Status.OnInstallJobName)
	require.NoError(t, c.Get(ctx, jobKey, job))
	assert.NotNil(t, job.Spec.TTLSecondsAfterFinished, "a superseded Job must still be cleaned up")
}
