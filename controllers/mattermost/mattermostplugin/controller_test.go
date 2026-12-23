// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package mattermostplugin

import (
	"context"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	k8sErrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
	pluginres "github.com/mattermost/mattermost-operator/pkg/plugin"
	plugintls "github.com/mattermost/mattermost-operator/pkg/plugin/tls"
)

func int32Ptr(v int32) *int32 { return &v }

func newTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(s))
	require.NoError(t, mmv1beta.AddToScheme(s))
	require.NoError(t, mmv2alpha1.AddToScheme(s))
	return s
}

func newFakeReconciler(t *testing.T, clock func() time.Time, objs ...client.Object) (*MattermostPluginReconciler, client.Client) {
	t.Helper()
	s := newTestScheme(t)
	c := fake.NewClientBuilder().
		WithScheme(s).
		WithStatusSubresource(&mmv2alpha1.MattermostPlugin{}, &mmv1beta.Mattermost{}).
		WithObjects(objs...).
		Build()
	return &MattermostPluginReconciler{
		Client: c,
		Log:    logr.Discard(),
		Scheme: s,
		Clock:  clock,
	}, c
}

func TestReconcileMode2PilotFullLifecycle(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	mm := &mmv1beta.Mattermost{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "mm-prod",
			Namespace: "mattermost",
			Annotations: map[string]string{
				mmv2alpha1.AnnotationServerSHA: "abc1234",
			},
		},
	}
	pluginCR := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "github",
			Namespace:  "mattermost",
			Generation: 1,
		},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:           "github",
			MattermostRef:      corev1.LocalObjectReference{Name: "mm-prod"},
			Placement:          mmv2alpha1.PluginPlacementRemote,
			Runtime:            mmv2alpha1.PluginRuntimeRunner,
			PrivilegedApproved: true,
			Image:              "mattermost/plugin-runner:v10.0.0",
			ServerVersionSHA:   "abc1234",
			Replicas:           int32Ptr(2),
			StaticFilters: map[string]mmv2alpha1.PluginStaticFilter{
				"MessageWillBePosted": {MessageContains: []string{"github.com/"}},
			},
		},
	}

	r, c := newFakeReconciler(t, func() time.Time { return now }, mm, pluginCR)
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "github", Namespace: "mattermost"}}
	ctx := context.Background()

	res, err := r.Reconcile(ctx, req)
	require.NoError(t, err)
	assert.Equal(t, requeueNotReady, res.RequeueAfter)

	resName := mmv2alpha1.ResourceName("github")

	sa := &corev1.ServiceAccount{}
	require.NoError(t, c.Get(ctx, types.NamespacedName{Name: resName, Namespace: "mattermost"}, sa))
	require.NotNil(t, sa.AutomountServiceAccountToken)
	assert.False(t, *sa.AutomountServiceAccountToken)

	svc := &corev1.Service{}
	require.NoError(t, c.Get(ctx, types.NamespacedName{Name: resName, Namespace: "mattermost"}, svc))
	assert.Equal(t, corev1.ClusterIPNone, svc.Spec.ClusterIP)

	gwSvc := &corev1.Service{}
	require.NoError(t, c.Get(ctx, types.NamespacedName{Name: mmv2alpha1.CoreGatewayServiceName, Namespace: "mattermost"}, gwSvc))
	assert.Equal(t, corev1.ClusterIPNone, gwSvc.Spec.ClusterIP)

	tlsSecret := &corev1.Secret{}
	require.NoError(t, c.Get(ctx, types.NamespacedName{Name: mmv2alpha1.TLSSecretName("github"), Namespace: "mattermost"}, tlsSecret))
	assert.NotEmpty(t, tlsSecret.Data[plugintls.KeyTLSCert])
	assert.NotEmpty(t, tlsSecret.Data[plugintls.KeyCACert])

	np := &networkingv1.NetworkPolicy{}
	require.NoError(t, c.Get(ctx, types.NamespacedName{Name: resName, Namespace: "mattermost"}, np))

	pdb := &policyv1.PodDisruptionBudget{}
	require.NoError(t, c.Get(ctx, types.NamespacedName{Name: resName, Namespace: "mattermost"}, pdb))
	assert.Equal(t, int32(1), pdb.Spec.MinAvailable.IntVal)

	regCM := &corev1.ConfigMap{}
	require.NoError(t, c.Get(ctx, types.NamespacedName{Name: mmv2alpha1.RegistryConfigMapName("mm-prod"), Namespace: "mattermost"}, regCM))
	var doc pluginres.RegistryDocument
	require.NoError(t, yaml.Unmarshal([]byte(regCM.Data[pluginres.RegistryYAMLKey]), &doc))
	require.Len(t, doc.Plugins, 1)
	assert.Equal(t, "github", doc.Plugins[0].PluginID)
	assert.Equal(t, "mattermost", doc.Plugins[0].Namespace)
	assert.Equal(t, mmv2alpha1.PluginSAN("github", "mattermost"), doc.Plugins[0].ServiceName)
	assert.Equal(t, 1, doc.Plugins[0].ProtocolVersion)

	dep := &appsv1.Deployment{}
	require.NoError(t, c.Get(ctx, types.NamespacedName{Name: resName, Namespace: "mattermost"}, dep))
	dep.Status.Replicas = 2
	dep.Status.ReadyReplicas = 2
	dep.Status.UpdatedReplicas = 2
	require.NoError(t, c.Status().Update(ctx, dep))

	res, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
	assert.Zero(t, res.RequeueAfter)

	updated := &mmv2alpha1.MattermostPlugin{}
	require.NoError(t, c.Get(ctx, req.NamespacedName, updated))
	assert.Equal(t, mmv2alpha1.PluginStateReady, updated.Status.State)
	assert.Equal(t, int32(2), updated.Status.ReadyReplicas)

	updated.Spec.Replicas = int32Ptr(1)
	require.NoError(t, c.Update(ctx, updated))
	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
	err = c.Get(ctx, types.NamespacedName{Name: resName, Namespace: "mattermost"}, &policyv1.PodDisruptionBudget{})
	assert.True(t, k8sErrors.IsNotFound(err), "PDB must be deleted when scaled to 1 replica")
}

func TestVersionSkewRejectsRolloutAndPreservesOldReplicas(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	mm := &mmv1beta.Mattermost{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "mm-prod",
			Namespace: "mattermost",
			Annotations: map[string]string{
				mmv2alpha1.AnnotationServerSHA: "good-sha-111",
			},
		},
	}
	pluginCR := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "jira",
			Namespace:  "mattermost",
			Generation: 1,
		},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:           "jira",
			MattermostRef:      corev1.LocalObjectReference{Name: "mm-prod"},
			Runtime:            mmv2alpha1.PluginRuntimeRunner,
			PrivilegedApproved: true,
			Image:              "mattermost/plugin-runner:good",
			ServerVersionSHA:   "good-sha-111",
			Replicas:           int32Ptr(1),
		},
	}

	r, c := newFakeReconciler(t, func() time.Time { return now }, mm, pluginCR)
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "jira", Namespace: "mattermost"}}
	ctx := context.Background()

	_, err := r.Reconcile(ctx, req)
	require.NoError(t, err)

	resName := mmv2alpha1.ResourceName("jira")
	dep := &appsv1.Deployment{}
	require.NoError(t, c.Get(ctx, types.NamespacedName{Name: resName, Namespace: "mattermost"}, dep))
	assert.Equal(t, "mattermost/plugin-runner:good", dep.Spec.Template.Spec.Containers[0].Image)

	require.NoError(t, c.Get(ctx, req.NamespacedName, pluginCR))
	pluginCR.Spec.Image = "mattermost/plugin-runner:bad-skew"
	pluginCR.Spec.ServerVersionSHA = "wrong-sha-999"
	pluginCR.Generation = 2
	require.NoError(t, c.Update(ctx, pluginCR))

	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)

	require.NoError(t, c.Get(ctx, req.NamespacedName, pluginCR))
	assert.Equal(t, mmv2alpha1.PluginStateSkewRejected, pluginCR.Status.State)

	require.NoError(t, c.Get(ctx, types.NamespacedName{Name: resName, Namespace: "mattermost"}, dep))
	assert.Equal(t, "mattermost/plugin-runner:good", dep.Spec.Template.Spec.Containers[0].Image,
		"Old replicas must keep serving untouched when version skew is rejected")
}

func TestLeafRenewalAndDualRootCARollover(t *testing.T) {
	currentTime := time.Now().UTC().Add(-65 * 24 * time.Hour).Truncate(time.Second)
	mm := &mmv1beta.Mattermost{
		ObjectMeta: metav1.ObjectMeta{Name: "mm-prod", Namespace: "mattermost"},
	}
	pluginCR := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: "channel-export", Namespace: "mattermost"},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:           "com.mattermost.plugin-channel-export",
			MattermostRef:      corev1.LocalObjectReference{Name: "mm-prod"},
			Runtime:            mmv2alpha1.PluginRuntimeRunner,
			PrivilegedApproved: true,
			Image:              "mattermost/plugin-runner:v10.0.0",
			Replicas:           int32Ptr(1),
		},
	}

	r, c := newFakeReconciler(t, func() time.Time { return currentTime }, mm, pluginCR)
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "channel-export", Namespace: "mattermost"}}
	ctx := context.Background()

	_, err := r.Reconcile(ctx, req)
	require.NoError(t, err)

	secretKey := types.NamespacedName{Name: mmv2alpha1.TLSSecretName(pluginCR.Spec.PluginID), Namespace: "mattermost"}
	s1 := &corev1.Secret{}
	require.NoError(t, c.Get(ctx, secretKey, s1))
	cert1 := append([]byte(nil), s1.Data[plugintls.KeyTLSCert]...)

	// 61 days is past the leaf rotation threshold.
	currentTime = currentTime.Add(61 * 24 * time.Hour)
	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)

	s2 := &corev1.Secret{}
	require.NoError(t, c.Get(ctx, secretKey, s2))
	assert.NotEqual(t, cert1, s2.Data[plugintls.KeyTLSCert], "Leaf cert should renew at day 61")

	// A CA rollover must re-sign the leaf and publish both roots.
	caKey := types.NamespacedName{Name: mmv2alpha1.CASecretName("mm-prod"), Namespace: "mattermost"}
	caSecret := &corev1.Secret{}
	require.NoError(t, c.Get(ctx, caKey, caSecret))
	ca1, err := plugintls.ParseCABundle(caSecret.Data)
	require.NoError(t, err)
	ca2, err := plugintls.BeginRollover(ca1, "mattermost-plugin-ca", currentTime, plugintls.DefaultCAValidity)
	require.NoError(t, err)
	caSecret.Data = ca2.SecretData()
	require.NoError(t, c.Update(ctx, caSecret))

	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)

	require.NoError(t, c.Get(ctx, req.NamespacedName, pluginCR))
	require.NotNil(t, pluginCR.Status.TLS)
	assert.Equal(t, int64(2), pluginCR.Status.TLS.ActiveCAGeneration)
	assert.True(t, pluginCR.Status.TLS.DualRootActive)
}

func TestMode4ProvisionerJobReconcile(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	mm := &mmv1beta.Mattermost{
		ObjectMeta: metav1.ObjectMeta{Name: "mm-prod", Namespace: "mattermost"},
	}
	pluginCR := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: "weave", Namespace: "mattermost"},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:          "com.mattermost.weave",
			MattermostRef:     corev1.LocalObjectReference{Name: "mm-prod"},
			Runtime:           mmv2alpha1.PluginRuntimeNative,
			Image:             "mattermost/plugin-weave@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			PermissionsSHA256: "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210",
			Replicas:          int32Ptr(1),
			Database: mmv2alpha1.PluginDatabaseSpec{
				Access:       mmv2alpha1.PluginDatabaseAccessOwnTables,
				MaxOpenConns: 20,
				Provisioner: &mmv2alpha1.PluginProvisionerSpec{
					Image:            "mattermost/plugin-db-provisioner:v2.0.0",
					CoreDBSecretName: "mm-prod-db",
				},
			},
		},
	}

	r, c := newFakeReconciler(t, func() time.Time { return now }, mm, pluginCR)
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "weave", Namespace: "mattermost"}}
	ctx := context.Background()

	_, err := r.Reconcile(ctx, req)
	require.NoError(t, err)

	jobName := mmv2alpha1.ResourceName("com.mattermost.weave") + "-provision-g1"
	job := &batchv1.Job{}
	require.NoError(t, c.Get(ctx, types.NamespacedName{Name: jobName, Namespace: "mattermost"}, job))
	assert.Equal(t, "mattermost/plugin-db-provisioner:v2.0.0", job.Spec.Template.Spec.Containers[0].Image)
}

func TestGitOpsApprovalGateAndDigestPin(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	mm := &mmv1beta.Mattermost{
		ObjectMeta: metav1.ObjectMeta{Name: "mm-prod", Namespace: "mattermost"},
	}
	validDigest := "mattermost/plugin-boards@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	validHash := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	pluginCR := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: "boards", Namespace: "mattermost", Generation: 1},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:      "com.mattermost.boardsv2",
			MattermostRef: corev1.LocalObjectReference{Name: "mm-prod"},
			Runtime:       mmv2alpha1.PluginRuntimeNative,
			Image:         "mattermost/plugin-boards:v2-unpinned",
			Replicas:      int32Ptr(1),
			Database: mmv2alpha1.PluginDatabaseSpec{
				Access: mmv2alpha1.PluginDatabaseAccessAllTables,
			},
		},
	}

	r, c := newFakeReconciler(t, func() time.Time { return now }, mm, pluginCR)
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "boards", Namespace: "mattermost"}}
	ctx := context.Background()

	_, err := r.Reconcile(ctx, req)
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, req.NamespacedName, pluginCR))
	assert.Equal(t, mmv2alpha1.PluginStateFailed, pluginCR.Status.State)

	pluginCR.Spec.Image = validDigest
	pluginCR.Spec.PermissionsSHA256 = validHash
	pluginCR.Generation = 2
	require.NoError(t, c.Update(ctx, pluginCR))

	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, req.NamespacedName, pluginCR))
	assert.Equal(t, mmv2alpha1.PluginStateApprovalRequired, pluginCR.Status.State)

	pluginCR.Spec.PrivilegedApproved = true
	pluginCR.Generation = 3
	require.NoError(t, c.Update(ctx, pluginCR))

	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, req.NamespacedName, pluginCR))
	require.NotNil(t, pluginCR.Status.Database)
	assert.Equal(t, "shared", pluginCR.Status.Database.IsolationLevel)
	require.NoError(t, c.Get(ctx, types.NamespacedName{Name: mmv2alpha1.ResourceName(pluginCR.Spec.PluginID), Namespace: "mattermost"}, &appsv1.Deployment{}))
}

func completeJob(t *testing.T, c client.Client, name string) {
	t.Helper()
	job := &batchv1.Job{}
	require.NoError(t, c.Get(context.Background(), types.NamespacedName{Name: name, Namespace: "mattermost"}, job))
	job.Status.Succeeded = 1
	require.NoError(t, c.Status().Update(context.Background(), job))
}

func provisionerEnv(job *batchv1.Job) map[string]string {
	env := map[string]string{}
	for _, e := range job.Spec.Template.Spec.Containers[0].Env {
		env[e.Name] = e.Value
	}
	return env
}

func TestPrivilegedTierBlocksUnapprovedRunner(t *testing.T) {
	mm := &mmv1beta.Mattermost{ObjectMeta: metav1.ObjectMeta{Name: "mm-prod", Namespace: "mattermost"}}
	pluginCR := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: "github", Namespace: "mattermost"},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:      "github",
			MattermostRef: corev1.LocalObjectReference{Name: "mm-prod"},
			Image:         "mattermost/plugin-runner:v10.0.0",
		},
	}
	r, c := newFakeReconciler(t, time.Now, mm, pluginCR)
	ctx := context.Background()
	key := types.NamespacedName{Name: "github", Namespace: "mattermost"}
	depKey := types.NamespacedName{Name: mmv2alpha1.ResourceName("github"), Namespace: "mattermost"}
	reconcile := func() {
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		require.NoError(t, err)
		require.NoError(t, c.Get(ctx, key, pluginCR))
	}

	reconcile()
	assert.Equal(t, mmv2alpha1.PluginStateApprovalRequired, pluginCR.Status.State)
	assert.True(t, k8sErrors.IsNotFound(c.Get(ctx, depKey, &appsv1.Deployment{})))

	pluginCR.Spec.PrivilegedApproved = true
	pluginCR.Spec.Database.Access = mmv2alpha1.PluginDatabaseAccessOwnTables
	require.NoError(t, c.Update(ctx, pluginCR))
	reconcile()
	assert.Equal(t, mmv2alpha1.PluginStateFailed, pluginCR.Status.State, "a v1 plugin cannot use own_tables")
	assert.True(t, k8sErrors.IsNotFound(c.Get(ctx, depKey, &appsv1.Deployment{})))

	pluginCR.Spec.Database.Access = ""
	require.NoError(t, c.Update(ctx, pluginCR))
	reconcile()
	assert.NoError(t, c.Get(ctx, depKey, &appsv1.Deployment{}))
}

func TestDatabaseAccessChangeProvisionsAgain(t *testing.T) {
	mm := &mmv1beta.Mattermost{ObjectMeta: metav1.ObjectMeta{Name: "mm-prod", Namespace: "mattermost"}}
	pluginCR := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: "weave", Namespace: "mattermost"},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:           "com.mattermost.weave",
			MattermostRef:      corev1.LocalObjectReference{Name: "mm-prod"},
			Runtime:            mmv2alpha1.PluginRuntimeNative,
			Image:              "mattermost/plugin-weave@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			PermissionsSHA256:  "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210",
			PrivilegedApproved: true,
			Database: mmv2alpha1.PluginDatabaseSpec{
				Access: mmv2alpha1.PluginDatabaseAccessOwnTables,
				Provisioner: &mmv2alpha1.PluginProvisionerSpec{
					Image:            "mattermost/plugin-db-provisioner:v2.0.0",
					CoreDBSecretName: "mm-prod-db",
				},
			},
		},
	}
	r, c := newFakeReconciler(t, time.Now, mm, pluginCR)
	ctx := context.Background()
	key := types.NamespacedName{Name: "weave", Namespace: "mattermost"}
	jobKey := types.NamespacedName{Name: mmv2alpha1.ResourceName("com.mattermost.weave") + "-provision-g1", Namespace: "mattermost"}
	reconcile := func() {
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		require.NoError(t, err)
		require.NoError(t, c.Get(ctx, key, pluginCR))
	}

	reconcile()
	assert.Empty(t, pluginCR.Status.Database.ProvisionedFor)
	completeJob(t, c, jobKey.Name)
	reconcile()
	assert.Equal(t, "native/own_tables", pluginCR.Status.Database.ProvisionedFor)

	// Kubernetes removes a finished Job after its TTL. That must not set a new password.
	require.NoError(t, c.Delete(ctx, &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: jobKey.Name, Namespace: jobKey.Namespace}}))
	reconcile()
	assert.True(t, k8sErrors.IsNotFound(c.Get(ctx, jobKey, &batchv1.Job{})))

	pluginCR.Status.Database.ActiveSlot = "b"
	require.NoError(t, c.Status().Update(ctx, pluginCR))
	for _, access := range []mmv2alpha1.PluginDatabaseAccess{
		mmv2alpha1.PluginDatabaseAccessAllTables,
		mmv2alpha1.PluginDatabaseAccessOwnTables, // the Job for all_tables still exists
	} {
		pluginCR.Spec.Database.Access = access
		require.NoError(t, c.Update(ctx, pluginCR))
		reconcile()
		reconcile()
		assert.Empty(t, pluginCR.Status.Database.ProvisionedFor)

		job := &batchv1.Job{}
		require.NoError(t, c.Get(ctx, jobKey, job))
		assert.Equal(t, string(access), provisionerEnv(job)["MM_PROVISION_DB_ACCESS"])
		assert.Equal(t, "b", provisionerEnv(job)["MM_PROVISION_SLOT"])
		completeJob(t, c, jobKey.Name)
		reconcile()
		assert.Equal(t, "native/"+string(access), pluginCR.Status.Database.ProvisionedFor)
	}
}

func TestPairedRoleRotationControllerLifecycle(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	mm := &mmv1beta.Mattermost{
		ObjectMeta: metav1.ObjectMeta{Name: "mm-prod", Namespace: "mattermost"},
	}
	pluginCR := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: "weave-rot", Namespace: "mattermost", Generation: 1},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:          "com.mattermost.weave",
			MattermostRef:     corev1.LocalObjectReference{Name: "mm-prod"},
			Runtime:           mmv2alpha1.PluginRuntimeNative,
			Image:             "mattermost/plugin-weave@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			PermissionsSHA256: "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210",
			Replicas:          int32Ptr(1),
			Database: mmv2alpha1.PluginDatabaseSpec{
				Access:       mmv2alpha1.PluginDatabaseAccessOwnTables,
				MaxOpenConns: 24,
				Provisioner: &mmv2alpha1.PluginProvisionerSpec{
					Image:            "mattermost/plugin-db-provisioner:v2.0.0",
					CoreDBSecretName: "mm-prod-db",
				},
			},
		},
	}

	r, c := newFakeReconciler(t, func() time.Time { return now }, mm, pluginCR)
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "weave-rot", Namespace: "mattermost"}}
	ctx := context.Background()

	_, err := r.Reconcile(ctx, req)
	require.NoError(t, err)

	completeJob(t, c, mmv2alpha1.ResourceName("com.mattermost.weave")+"-provision-g1")

	depKey := types.NamespacedName{Name: mmv2alpha1.ResourceName("com.mattermost.weave"), Namespace: "mattermost"}
	dep := &appsv1.Deployment{}
	require.NoError(t, c.Get(ctx, depKey, dep))
	dep.Status.Replicas = 1
	dep.Status.ReadyReplicas = 1
	dep.Status.UpdatedReplicas = 1
	require.NoError(t, c.Status().Update(ctx, dep))
	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)

	require.NoError(t, c.Get(ctx, req.NamespacedName, pluginCR))
	pluginCR.Spec.Database.RotationGeneration = 2
	require.NoError(t, c.Update(ctx, pluginCR))
	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)

	require.NoError(t, c.Get(ctx, req.NamespacedName, pluginCR))
	assert.Equal(t, mmv2alpha1.RotationStateOverlapping, pluginCR.Status.Database.RotationState)
	assert.Equal(t, "b", pluginCR.Status.Database.InactiveSlot)
	rotateJobName := pluginCR.Status.Database.ProvisionerJobName
	assert.Contains(t, rotateJobName, "-rotate-b-g2")

	completeJob(t, c, rotateJobName)

	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, req.NamespacedName, pluginCR))
	assert.Equal(t, mmv2alpha1.RotationStateConverged, pluginCR.Status.Database.RotationState)
	disableJobName := pluginCR.Status.Database.DisableJobName
	assert.Contains(t, disableJobName, "-disable-a-g2")

	completeJob(t, c, disableJobName)

	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
	require.NoError(t, c.Get(ctx, req.NamespacedName, pluginCR))
	assert.Equal(t, mmv2alpha1.RotationStateIdle, pluginCR.Status.Database.RotationState)
	assert.Equal(t, "b", pluginCR.Status.Database.ActiveSlot)
	assert.Equal(t, int64(2), pluginCR.Status.Database.DSNGeneration)
}

func TestLiveCutoverAndRollbackUpdatesRegistryAtomically(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	mm := &mmv1beta.Mattermost{
		ObjectMeta: metav1.ObjectMeta{Name: "mm-prod", Namespace: "mattermost"},
	}
	pluginCR := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: "boards-cutover", Namespace: "mattermost", Generation: 1},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:          "com.mattermost.boardsv2",
			MattermostRef:     corev1.LocalObjectReference{Name: "mm-prod"},
			Placement:         mmv2alpha1.PluginPlacementRemote,
			Runtime:           mmv2alpha1.PluginRuntimeNative,
			Image:             "mattermost/plugin-boards@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			PermissionsSHA256: "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210",
			Replicas:          int32Ptr(2),
			HasClosedGuard:    true,
			Cutover:           &mmv2alpha1.PluginCutoverSpec{Enabled: true},
		},
	}

	r, c := newFakeReconciler(t, func() time.Time { return now }, mm, pluginCR)
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "boards-cutover", Namespace: "mattermost"}}
	ctx := context.Background()

	// Predeploying keeps the plugin inProcess.
	_, err := r.Reconcile(ctx, req)
	require.NoError(t, err)

	readRegistry := func() pluginres.RegistryEntry {
		cm := &corev1.ConfigMap{}
		require.NoError(t, c.Get(ctx, types.NamespacedName{Name: mmv2alpha1.RegistryConfigMapName("mm-prod"), Namespace: "mattermost"}, cm))
		var doc pluginres.RegistryDocument
		require.NoError(t, yaml.Unmarshal([]byte(cm.Data[pluginres.RegistryYAMLKey]), &doc))
		require.Len(t, doc.Plugins, 1)
		return doc.Plugins[0]
	}

	e1 := readRegistry()
	assert.Equal(t, mmv2alpha1.PluginPlacementInProcess, e1.Placement)
	assert.True(t, e1.SkipDeactivateOnPlacementMigration)

	// The registry flips to remote only once every replica is Ready.
	dep := &appsv1.Deployment{}
	require.NoError(t, c.Get(ctx, types.NamespacedName{Name: mmv2alpha1.ResourceName("com.mattermost.boardsv2"), Namespace: "mattermost"}, dep))
	dep.Status.Replicas = 2
	dep.Status.ReadyReplicas = 2
	dep.Status.UpdatedReplicas = 2
	require.NoError(t, c.Status().Update(ctx, dep))

	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)
	e2 := readRegistry()
	assert.Equal(t, mmv2alpha1.PluginPlacementRemote, e2.Placement)
	assert.False(t, e2.SkipDeactivateOnPlacementMigration)

	// Rollback does not wait for readiness.
	require.NoError(t, c.Get(ctx, req.NamespacedName, pluginCR))
	pluginCR.Spec.Cutover.Rollback = true
	require.NoError(t, c.Update(ctx, pluginCR))
	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)

	e3 := readRegistry()
	assert.Equal(t, mmv2alpha1.PluginPlacementInProcess, e3.Placement)
	assert.True(t, e3.SkipDeactivateOnPlacementMigration)
}

func TestReconcileDeploymentPreservesRestartedAtAnnotation(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	mm := &mmv1beta.Mattermost{
		ObjectMeta: metav1.ObjectMeta{Name: "mm-prod", Namespace: "mattermost"},
	}
	pluginCR := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: "github", Namespace: "mattermost"},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:           "github",
			MattermostRef:      corev1.LocalObjectReference{Name: "mm-prod"},
			Placement:          mmv2alpha1.PluginPlacementRemote,
			Runtime:            mmv2alpha1.PluginRuntimeRunner,
			PrivilegedApproved: true,
			Image:              "mattermost/plugin-runner:v10.0.0",
			Replicas:           int32Ptr(1),
		},
	}

	r, c := newFakeReconciler(t, func() time.Time { return now }, mm, pluginCR)
	req := ctrl.Request{NamespacedName: types.NamespacedName{Name: "github", Namespace: "mattermost"}}
	ctx := context.Background()

	_, err := r.Reconcile(ctx, req)
	require.NoError(t, err)

	depKey := types.NamespacedName{Name: mmv2alpha1.ResourceName("github"), Namespace: "mattermost"}
	dep := &appsv1.Deployment{}
	require.NoError(t, c.Get(ctx, depKey, dep))

	// Simulate `kubectl rollout restart` + a custom user pod annotation.
	if dep.Spec.Template.Annotations == nil {
		dep.Spec.Template.Annotations = map[string]string{}
	}
	const restartedAt = "2026-12-21T16:30:00Z"
	dep.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"] = restartedAt
	dep.Spec.Template.Annotations["example.com/custom"] = "keep-me"
	require.NoError(t, c.Update(ctx, dep))

	_, err = r.Reconcile(ctx, req)
	require.NoError(t, err)

	updated := &appsv1.Deployment{}
	require.NoError(t, c.Get(ctx, depKey, updated))
	assert.Equal(t, restartedAt, updated.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"])
	assert.Equal(t, "keep-me", updated.Spec.Template.Annotations["example.com/custom"])
}
