// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package mattermostplugin

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	k8sErrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
	pluginres "github.com/mattermost/mattermost-operator/pkg/plugin"
)

func newRunnerPlugin(namespace, name string, access mmv2alpha1.PluginDatabaseAccess) *mmv2alpha1.MattermostPlugin {
	return &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:           "com.example." + name,
			MattermostRef:      corev1.LocalObjectReference{Name: "mm"},
			Image:              "mattermost/plugin-runner:v1",
			PrivilegedApproved: true,
			Database:           mmv2alpha1.PluginDatabaseSpec{Access: access},
		},
	}
}

func newExternalDatabase(namespace, dsn string) (*mmv1beta.Mattermost, *corev1.Secret) {
	return &mmv1beta.Mattermost{
		ObjectMeta: metav1.ObjectMeta{Name: "mm", Namespace: namespace},
		Spec:       mmv1beta.MattermostSpec{PluginV2: &mmv1beta.PluginV2{Enabled: true}, Database: mmv1beta.Database{External: &mmv1beta.ExternalDatabase{Secret: "mm-db"}}},
	}, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "mm-db", Namespace: namespace},
		Data:       map[string][]byte{"DB_CONNECTION_STRING": []byte(dsn)},
	}
}

func resourceKey(p *mmv2alpha1.MattermostPlugin) types.NamespacedName {
	return types.NamespacedName{Name: mmv2alpha1.ResourceName(p.Spec.PluginID), Namespace: p.Namespace}
}

func TestPluginWithoutDatabaseAccessGetsNothing(t *testing.T) {
	mm, secret := newExternalDatabase("mattermost", "postgres://mm@db/mm")
	p := newRunnerPlugin("mattermost", "demo", "")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	p.Spec.Image = "mattermost/plugin-demo@sha256:" + strings.Repeat("a", 64)
	p.Spec.PermissionsSHA256 = strings.Repeat("b", 64)
	p.Spec.OnInstall = &mmv2alpha1.PluginOnInstallSpec{Enabled: true}
	r, c := newFakeReconciler(t, time.Now, mm, secret, p)
	ctx := context.Background()
	reconcile := func() {
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(p)})
		require.NoError(t, err)
		require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(p), p))
	}
	reconcile()
	job := &batchv1.Job{}
	require.NoError(t, c.Get(ctx, types.NamespacedName{Name: p.Status.OnInstallJobName, Namespace: p.Namespace}, job))
	completeJob(t, c, job.Name)
	reconcile()
	dep := &appsv1.Deployment{}
	require.NoError(t, c.Get(ctx, resourceKey(p), dep))
	np := &networkingv1.NetworkPolicy{}
	require.NoError(t, c.Get(ctx, resourceKey(p), np))

	for what, obj := range map[string]any{"OnInstall Job": job.Spec, "Deployment": dep.Spec, "NetworkPolicy": np.Spec} {
		raw, err := json.Marshal(obj)
		require.NoError(t, err)
		for _, forbidden := range []string{"mm-db", "MM_PLUGIN_DB_", pluginres.MountPathDB, "5432"} {
			assert.NotContains(t, string(raw), forbidden, what)
		}
	}
	assert.Nil(t, p.Status.Database)
}

func TestRefusedDatabaseUseStopsRunningPlugin(t *testing.T) {
	for name, tc := range map[string]struct {
		edit   func(p *mmv2alpha1.MattermostPlugin)
		reason string
	}{
		"own_tables": {
			edit: func(p *mmv2alpha1.MattermostPlugin) {
				p.Spec.Database.Access = mmv2alpha1.PluginDatabaseAccessOwnTables
			},
			reason: pluginres.ReasonDatabaseAccessNotSupported,
		},
		"own_tables, native": {
			edit: func(p *mmv2alpha1.MattermostPlugin) {
				p.Spec.Database.Access = mmv2alpha1.PluginDatabaseAccessOwnTables
				p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
				p.Spec.PermissionsSHA256 = strings.Repeat("a", 64)
				p.Spec.Image = "mattermost/plugin-demo:unpinned"
			},
			reason: pluginres.ReasonDatabaseAccessNotSupported,
		},
		"Secret without access": {
			edit: func(p *mmv2alpha1.MattermostPlugin) {
				p.Spec.Database.Access = ""
				p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
				p.Spec.PermissionsSHA256 = strings.Repeat("a", 64)
				p.Spec.SecretRefs = []corev1.LocalObjectReference{{Name: "mm-db"}}
			},
			reason: pluginres.ReasonDatabaseSecretReferenced,
		},
	} {
		t.Run(name, func(t *testing.T) {
			mm, secret := newExternalDatabase("mattermost", "postgres://mm@db/mm")
			p := newRunnerPlugin("mattermost", "demo", mmv2alpha1.PluginDatabaseAccessAllTables)
			p.UID = "demo-uid"
			r, c := newFakeReconciler(t, time.Now, mm, secret, p)
			ctx := context.Background()
			reconcile := func() {
				_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(p)})
				require.NoError(t, err)
				require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(p), p))
			}
			reconcile()
			require.NoError(t, c.Get(ctx, resourceKey(p), &appsv1.Deployment{}))

			tc.edit(p)
			require.NoError(t, c.Update(ctx, p))
			reconcile()
			assert.True(t, k8sErrors.IsNotFound(c.Get(ctx, resourceKey(p), &appsv1.Deployment{})))
			assert.Equal(t, mmv2alpha1.PluginStateFailed, p.Status.State)
			assert.Nil(t, p.Status.Database)
			for _, condition := range []string{ConditionDBReady, ConditionReady} {
				got := meta.FindStatusCondition(p.Status.Conditions, condition)
				require.NotNil(t, got)
				assert.Equal(t, metav1.ConditionFalse, got.Status)
				assert.Equal(t, tc.reason, got.Reason)
			}
		})
	}
}

func TestDatabaseErrorsNeverShowTheDSN(t *testing.T) {
	const password = "s3cr3t-password"
	mm, secret := newExternalDatabase("mattermost", "mysql://mm:"+password+"@tcp(db)/mm")
	p := newRunnerPlugin("mattermost", "demo", mmv2alpha1.PluginDatabaseAccessAllTables)
	r, c := newFakeReconciler(t, time.Now, mm, secret, p)
	var logs strings.Builder
	r.Log = funcr.New(func(prefix, args string) { logs.WriteString(prefix + args + "\n") }, funcr.Options{Verbosity: 10})
	ctx := context.Background()

	for _, dsn := range []string{"", "postgres://mm:" + password + "@db/mm"} {
		if dsn != "" {
			secret.Data["DB_CONNECTION_STRING"] = []byte(dsn)
			require.NoError(t, c.Update(ctx, secret))
		}
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(p)})
		require.NoError(t, err)
		require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(p), p))
		raw, err := json.Marshal(p)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), password)
		assert.Equal(t, dsn != "", meta.IsStatusConditionTrue(p.Status.Conditions, ConditionDBReady))
	}
	assert.NotContains(t, logs.String(), password)
}

func TestDatabaseSecretEnvtest(t *testing.T) {
	ctx, c := startEnvtest(t)
	const namespace, password = "plugin-db", "s3cr3t-password"
	require.NoError(t, c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}))
	mm, secret := newExternalDatabase(namespace, "postgres://mm:"+password+"-1@db/mm")
	require.NoError(t, c.Create(ctx, mm))

	p := newRunnerPlugin(namespace, "v1", "")
	other := newRunnerPlugin(namespace, "other", "")
	other.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	other.Spec.Image = "mattermost/plugin-demo@sha256:" + strings.Repeat("a", 64)
	other.Spec.PermissionsSHA256 = strings.Repeat("b", 64)
	require.NoError(t, c.Create(ctx, p))
	require.NoError(t, c.Create(ctx, other))

	eventually := func(what string, ok func() bool) {
		t.Helper()
		// Shorter than requeueNotReady, so that only a watch can make this pass.
		require.Eventually(t, ok, 5*time.Second, 50*time.Millisecond, what)
	}
	change := func(obj client.Object, edit func()) {
		t.Helper()
		require.NoError(t, retry.RetryOnConflict(retry.DefaultRetry, func() error {
			if err := c.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
				return err
			}
			edit()
			return c.Update(ctx, obj)
		}))
	}
	deployment := func(p *mmv2alpha1.MattermostPlugin) *appsv1.Deployment {
		dep := &appsv1.Deployment{}
		if c.Get(ctx, resourceKey(p), dep) != nil {
			return nil
		}
		return dep
	}
	mountedSecret := func() string {
		dep := deployment(p)
		if dep == nil {
			return ""
		}
		for _, v := range dep.Spec.Template.Spec.Volumes {
			if v.Name == "db-dsn" {
				return v.Secret.SecretName
			}
		}
		return ""
	}

	eventually("a condition for the missing Secret", func() bool {
		cond := (*metav1.Condition)(nil)
		if c.Get(ctx, client.ObjectKeyFromObject(p), p) == nil {
			cond = meta.FindStatusCondition(p.Status.Conditions, ConditionDBReady)
		}
		return cond != nil && cond.Reason == "DatabaseSecretUnavailable"
	})
	assert.Nil(t, deployment(p))
	eventually("the plugin without database access", func() bool { return deployment(other) != nil })

	require.NoError(t, c.Create(ctx, secret))
	eventually("a rollout once the Secret exists", func() bool { return mountedSecret() == "mm-db" })

	before := deployment(p).Generation
	otherBefore := deployment(other).Generation
	change(secret, func() { secret.Data["DB_CONNECTION_STRING"] = []byte("postgres://mm:" + password + "-2@db/mm") })
	eventually("a restart after the Secret changed", func() bool {
		dep := deployment(p)
		return dep.Generation > before &&
			dep.Spec.Template.Annotations[pluginres.AnnotationDatabaseSecretVersion] == secret.ResourceVersion
	})

	second := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "mm-db-new", Namespace: namespace},
		Data:       map[string][]byte{"DB_CONNECTION_STRING": []byte("postgres://mm:" + password + "-3@db/mm")},
	}
	require.NoError(t, c.Create(ctx, second))
	change(mm, func() { mm.Spec.Database.External.Secret = second.Name })
	eventually("a restart after Mattermost uses another Secret", func() bool { return mountedSecret() == second.Name })
	assert.Equal(t, otherBefore, deployment(other).Generation, "a plugin without database access must not restart")

	for _, list := range []client.ObjectList{
		&corev1.SecretList{}, &corev1.ConfigMapList{}, &corev1.EventList{}, &appsv1.DeploymentList{},
		&batchv1.JobList{}, &networkingv1.NetworkPolicyList{}, &mmv2alpha1.MattermostPluginList{},
	} {
		require.NoError(t, c.List(ctx, list, client.InNamespace(namespace)))
		items, err := meta.ExtractList(list)
		require.NoError(t, err)
		for _, item := range items {
			obj := item.(client.Object)
			if s, ok := item.(*corev1.Secret); ok && (s.Name == secret.Name || s.Name == second.Name) {
				continue
			}
			raw, err := json.Marshal(obj)
			require.NoError(t, err)
			assert.NotContains(t, string(raw), password, obj.GetName())
			// JSON encodes Secret data as base64, so check every alignment of the password.
			for shift := range 3 {
				encoded := base64.StdEncoding.EncodeToString([]byte(password)[shift:])
				assert.NotContains(t, string(raw), encoded[:len(encoded)-4], obj.GetName())
			}
		}
	}

	change(p, func() { p.Spec.PrivilegedApproved = false })
	eventually("the plugin to stop after its approval is revoked", func() bool { return deployment(p) == nil })
	assert.NotNil(t, deployment(other))
}

func TestPoolerSecretEnvtest(t *testing.T) {
	ctx, c := startEnvtest(t)
	const namespace = "plugin-pooler"
	require.NoError(t, c.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}))
	mm, coreSecret := newExternalDatabase(namespace, "postgres://mm@db/mm")
	require.NoError(t, c.Create(ctx, coreSecret))
	require.NoError(t, c.Create(ctx, mm))
	pooler := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "pooler", Namespace: namespace},
		Data:       map[string][]byte{"dsn": []byte("postgres://mm@pgbouncer:6432/mm")},
	}
	require.NoError(t, c.Create(ctx, pooler))

	newNative := func(name string) *mmv2alpha1.MattermostPlugin {
		p := newRunnerPlugin(namespace, name, mmv2alpha1.PluginDatabaseAccessAllTables)
		p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
		p.Spec.Image = "mattermost/plugin-demo@sha256:" + strings.Repeat("a", 64)
		p.Spec.PermissionsSHA256 = strings.Repeat("b", 64)
		p.Spec.Database.PoolerSecretRef = &mmv2alpha1.PluginSecretKeyRef{Name: "pooler", Key: "dsn"}
		return p
	}

	for name, edit := range map[string]func(p *mmv2alpha1.MattermostPlugin){
		"runner with a pooler": func(p *mmv2alpha1.MattermostPlugin) { p.Spec.Runtime = "" },
		"runner with a limit": func(p *mmv2alpha1.MattermostPlugin) {
			p.Spec.Runtime = mmv2alpha1.PluginRuntimeRunner
			p.Spec.Database = mmv2alpha1.PluginDatabaseSpec{Access: mmv2alpha1.PluginDatabaseAccessAllTables, ConnectionLimit: 8}
		},
		"no database access": func(p *mmv2alpha1.MattermostPlugin) { p.Spec.Database.Access = "" },
	} {
		p := newNative("rejected")
		edit(p)
		require.ErrorContains(t, c.Create(ctx, p), "need runtime native and database.access all_tables", name)
	}

	one := newNative("rejected")
	one.Spec.Database.ConnectionLimit = 1
	require.ErrorContains(t, c.Create(ctx, one), "greater than or equal to 2")

	p := newNative("pooled")
	p.Spec.Database.ConnectionLimit = 8
	require.NoError(t, c.Create(ctx, p))
	usesPooler := func() bool {
		dep := &appsv1.Deployment{}
		if c.Get(ctx, resourceKey(p), dep) != nil || dep.Spec.Template.Annotations[pluginres.AnnotationDatabaseSecretVersion] != pooler.ResourceVersion {
			return false
		}
		for _, v := range dep.Spec.Template.Spec.Volumes {
			if v.Name == "db-dsn" {
				return v.Secret.SecretName == "pooler" && v.Secret.Items[0].Key == "dsn"
			}
		}
		return false
	}
	// Shorter than requeueNotReady, so that only a watch can make the second one pass.
	require.Eventually(t, usesPooler, 5*time.Second, 50*time.Millisecond)

	pooler.Data["dsn"] = []byte("postgres://mm@pgbouncer-2:6432/mm")
	require.NoError(t, c.Update(ctx, pooler))
	require.Eventually(t, usesPooler, 5*time.Second, 50*time.Millisecond, "a restart after the pooler Secret changed")
}
