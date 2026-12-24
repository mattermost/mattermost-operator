// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package mattermostplugin

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	k8sErrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
	pluginres "github.com/mattermost/mattermost-operator/pkg/plugin"
	plugintls "github.com/mattermost/mattermost-operator/pkg/plugin/tls"
)

// newMockMTLSCoreServer starts an httptest TLS server requiring a valid client cert
// signed by caBundle, matching Core's :8444 mTLS endpoint.
func newMockMTLSCoreServer(t *testing.T, caBundle *plugintls.CABundle, handler http.Handler) *httptest.Server {
	t.Helper()

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(42),
		Subject:               pkix.Name{},
		DNSNames:              []string{"mm-core-gateway.mattermost.svc", "localhost"},
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caBundle.Cert, &priv.PublicKey, caBundle.Key)
	require.NoError(t, err)

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(priv)
	require.NoError(t, err)
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	serverCert, err := tls.X509KeyPair(certPEM, keyPEM)
	require.NoError(t, err)

	clientPool := x509.NewCertPool()
	require.True(t, clientPool.AppendCertsFromPEM(caBundle.TrustBundlePEM()))

	srv := httptest.NewUnstartedServer(handler)
	srv.TLS = &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{serverCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    clientPool,
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func setupSyncerTestFixtures(t *testing.T) (*mmv1beta.Mattermost, *corev1.Secret, *plugintls.CABundle) {
	t.Helper()
	mm := &mmv1beta.Mattermost{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "mm-prod",
			Namespace: "mattermost",
		},
		Spec: mmv1beta.MattermostSpec{PluginV2: &mmv1beta.PluginV2{Enabled: true}},
	}
	caBundle, err := plugintls.GenerateCA("mattermost-plugin-ca", time.Now().UTC(), plugintls.DefaultCAValidity)
	require.NoError(t, err)

	caSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      mmv2alpha1.CASecretName(mm.Name),
			Namespace: mm.Namespace,
		},
		Data: caBundle.SecretData(),
	}
	return mm, caSecret, caBundle
}

func TestDesiredStateSyncerCreateUpdateDeleteOverMTLS(t *testing.T) {
	scheme := newTestScheme(t)
	mm, caSecret, caBundle := setupSyncerTestFixtures(t)
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(mm, caSecret).Build()

	shaV1 := strings.Repeat("a", 64)
	shaV2 := strings.Repeat("b", 64)
	var desired atomic.Value
	desired.Store(DesiredPluginsResponse{
		Revision: 1,
		Plugins: []DesiredPlugin{
			{
				PluginID:     "com.mattermost.demo",
				Version:      "1.0.0",
				Enabled:      true,
				Source:       SourceBundle,
				BundleURL:    "https://mm-core-gateway.mattermost.svc:8444/v2/operator/bundles/demo-v1.tar.gz",
				BundleSHA256: shaV1,
				Replicas:     2,
			},
		},
	})

	var sawClientCert atomic.Bool
	srv := newMockMTLSCoreServer(t, caBundle, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, DesiredPluginsPath, r.URL.Path)
		assert.Equal(t, http.MethodGet, r.Method)
		if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
			sawClientCert.Store(true)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(desired.Load().(DesiredPluginsResponse))
	}))

	cfg := mmv2alpha1.DesiredStateSyncerConfig{AllowConsoleInstalls: true}
	cfg.CoreDesiredStateURL = srv.URL
	syncer := NewDesiredStateSyncer(k8sClient, logr.Discard(), cfg)

	ctx := context.Background()

	require.NoError(t, syncer.SyncInstallation(ctx, mm))
	assert.True(t, sawClientCert.Load(), "Syncer must authenticate to Core using internal mTLS client cert")

	crKey := types.NamespacedName{Name: mmv2alpha1.ResourceName("com.mattermost.demo"), Namespace: mm.Namespace}
	cr := &mmv2alpha1.MattermostPlugin{}
	require.NoError(t, k8sClient.Get(ctx, crKey, cr))
	assert.Equal(t, mmv2alpha1.ManagedByConsole, cr.Labels[mmv2alpha1.LabelManagedBy])
	assert.Equal(t, mmv2alpha1.PluginConfigSourceConsole, cr.Spec.ConfigSource)
	assert.Equal(t, mmv2alpha1.PluginRuntimeNative, cr.Spec.Runtime)
	require.NotNil(t, cr.Spec.Bundle)
	assert.Equal(t, shaV1, cr.Spec.Bundle.BundleSHA256)
	assert.Equal(t, int32(2), *cr.Spec.Replicas)

	desired.Store(DesiredPluginsResponse{
		Revision: 2,
		Plugins: []DesiredPlugin{
			{
				PluginID:     "com.mattermost.demo",
				Version:      "2.0.0",
				Enabled:      true,
				Source:       SourceBundle,
				BundleURL:    "https://mm-core-gateway.mattermost.svc:8444/v2/operator/bundles/demo-v2.tar.gz",
				BundleSHA256: shaV2,
				LoaderImage:  "ghcr.io/mattermost/plugin-v2-loader:v2.1.0",
				Replicas:     3,
			},
		},
	})
	require.NoError(t, syncer.SyncInstallation(ctx, mm))
	require.NoError(t, k8sClient.Get(ctx, crKey, cr))
	assert.Equal(t, shaV2, cr.Spec.Bundle.BundleSHA256)
	assert.Equal(t, "ghcr.io/mattermost/plugin-v2-loader:v2.1.0", cr.Spec.Bundle.LoaderImage)
	assert.Equal(t, int32(3), *cr.Spec.Replicas)

	desired.Store(DesiredPluginsResponse{
		Revision: 3,
		Plugins: []DesiredPlugin{
			{
				PluginID: "com.mattermost.demo",
				Enabled:  false,
			},
		},
	})
	require.NoError(t, syncer.SyncInstallation(ctx, mm))
	require.NoError(t, k8sClient.Get(ctx, crKey, cr))
	assert.True(t, cr.Spec.Disabled)

	desired.Store(DesiredPluginsResponse{Revision: 4})
	require.NoError(t, syncer.SyncInstallation(ctx, mm))
	err := k8sClient.Get(ctx, crKey, &mmv2alpha1.MattermostPlugin{})
	assert.True(t, k8sErrors.IsNotFound(err), "Console-managed CR must be deleted when the plugin is removed in Core")
}

func TestDesiredStateSyncerAllowConsoleInstallsFalse(t *testing.T) {
	scheme := newTestScheme(t)
	mm, caSecret, caBundle := setupSyncerTestFixtures(t)
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(mm, caSecret).Build()

	var calls atomic.Int32
	srv := newMockMTLSCoreServer(t, caBundle, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(DesiredPluginsResponse{
			Plugins: []DesiredPlugin{
				{
					PluginID:     "com.mattermost.demo",
					Enabled:      true,
					BundleURL:    "https://mm-core-gateway.mattermost.svc:8444/v2/operator/bundles/demo.tar.gz",
					BundleSHA256: strings.Repeat("a", 64),
				},
			},
		})
	}))

	cfg := mmv2alpha1.DesiredStateSyncerConfig{AllowConsoleInstalls: true}
	cfg.AllowConsoleInstalls = false
	cfg.CoreDesiredStateURL = srv.URL
	syncer := NewDesiredStateSyncer(k8sClient, logr.Discard(), cfg)

	require.NoError(t, syncer.SyncInstallation(context.Background(), mm))
	require.NoError(t, syncer.SyncAll(context.Background()))
	assert.Equal(t, int32(0), calls.Load(), "Syncer must not contact Core when AllowConsoleInstalls is false")

	list := &mmv2alpha1.MattermostPluginList{}
	require.NoError(t, k8sClient.List(context.Background(), list))
	assert.Empty(t, list.Items)
}

func TestDesiredStateSyncerGitOpsPrecedence(t *testing.T) {
	scheme := newTestScheme(t)
	mm, caSecret, caBundle := setupSyncerTestFixtures(t)

	gitopsCR := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "my-gitops-weave",
			Namespace: mm.Namespace,
			Labels: map[string]string{
				mmv2alpha1.LabelManagedBy: mmv2alpha1.ManagedByGitOps,
			},
		},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:      "com.mattermost.weave",
			MattermostRef: corev1.LocalObjectReference{Name: mm.Name},
			Runtime:       mmv2alpha1.PluginRuntimeNative,
			Image:         "ghcr.io/mattermost/weave@sha256:" + strings.Repeat("1", 64),
			Replicas:      int32Ptr(4),
		},
	}

	// Unlabeled CRs also win over Console and are never pruned.
	manualCR := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "manual-github",
			Namespace: mm.Namespace,
		},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:      "github",
			MattermostRef: corev1.LocalObjectReference{Name: mm.Name},
			Runtime:       mmv2alpha1.PluginRuntimeRunner,
			Image:         "mattermost/plugin-runner:v10.0.0",
			Replicas:      int32Ptr(2),
		},
	}

	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(mm, caSecret, gitopsCR, manualCR).Build()

	// Core attempts to overwrite com.mattermost.weave and omits github completely.
	srv := newMockMTLSCoreServer(t, caBundle, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(DesiredPluginsResponse{
			Plugins: []DesiredPlugin{
				{
					PluginID:     "com.mattermost.weave",
					Enabled:      true,
					BundleURL:    "https://mm-core-gateway.mattermost.svc:8444/v2/operator/bundles/weave-console.tar.gz",
					BundleSHA256: strings.Repeat("f", 64),
					Replicas:     1,
				},
			},
		})
	}))

	cfg := mmv2alpha1.DesiredStateSyncerConfig{AllowConsoleInstalls: true}
	cfg.CoreDesiredStateURL = srv.URL
	syncer := NewDesiredStateSyncer(k8sClient, logr.Discard(), cfg)

	require.NoError(t, syncer.SyncInstallation(context.Background(), mm))

	gotGitOps := &mmv2alpha1.MattermostPlugin{}
	require.NoError(t, k8sClient.Get(context.Background(), types.NamespacedName{Name: "my-gitops-weave", Namespace: mm.Namespace}, gotGitOps))
	assert.Equal(t, gitopsCR.Spec.Image, gotGitOps.Spec.Image)
	assert.Nil(t, gotGitOps.Spec.Bundle)
	assert.Equal(t, int32(4), *gotGitOps.Spec.Replicas)

	gotManual := &mmv2alpha1.MattermostPlugin{}
	require.NoError(t, k8sClient.Get(context.Background(), types.NamespacedName{Name: "manual-github", Namespace: mm.Namespace}, gotManual))
	assert.Equal(t, manualCR.Spec.Image, gotManual.Spec.Image)

	list := &mmv2alpha1.MattermostPluginList{}
	require.NoError(t, k8sClient.List(context.Background(), list))
	assert.Len(t, list.Items, 2)
}

func TestDesiredStateSyncerFailureSafetyNoOp(t *testing.T) {
	scheme := newTestScheme(t)
	mm, caSecret, caBundle := setupSyncerTestFixtures(t)

	existingConsoleCR := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{
			Name:      mmv2alpha1.ResourceName("com.mattermost.keepme"),
			Namespace: mm.Namespace,
			Labels: map[string]string{
				mmv2alpha1.LabelManagedBy: mmv2alpha1.ManagedByConsole,
			},
		},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID:      "com.mattermost.keepme",
			MattermostRef: corev1.LocalObjectReference{Name: mm.Name},
			Runtime:       mmv2alpha1.PluginRuntimeNative,
			Bundle: &mmv2alpha1.PluginBundleSource{
				BundleURL:    "https://mm-core-gateway.mattermost.svc:8444/v2/operator/bundles/keepme.tar.gz",
				BundleSHA256: strings.Repeat("c", 64),
			},
			Replicas: int32Ptr(2),
		},
	}

	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(mm, caSecret, existingConsoleCR).Build()
	ctx := context.Background()

	srv500 := newMockMTLSCoreServer(t, caBundle, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "internal error", http.StatusInternalServerError)
	}))
	cfg := mmv2alpha1.DesiredStateSyncerConfig{AllowConsoleInstalls: true}
	cfg.CoreDesiredStateURL = srv500.URL
	syncer := NewDesiredStateSyncer(k8sClient, logr.Discard(), cfg)
	assert.Error(t, syncer.SyncInstallation(ctx, mm))

	srvBadJSON := newMockMTLSCoreServer(t, caBundle, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("{not-json"))
	}))
	syncer.Config.CoreDesiredStateURL = srvBadJSON.URL
	assert.Error(t, syncer.SyncInstallation(ctx, mm))

	srvClosed := newMockMTLSCoreServer(t, caBundle, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	closedURL := srvClosed.URL
	srvClosed.Close()
	syncer.Config.CoreDesiredStateURL = closedURL
	assert.Error(t, syncer.SyncInstallation(ctx, mm))

	got := &mmv2alpha1.MattermostPlugin{}
	require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: existingConsoleCR.Name, Namespace: mm.Namespace}, got))
	assert.Equal(t, int32(2), *got.Spec.Replicas)
	assert.Equal(t, strings.Repeat("c", 64), got.Spec.Bundle.BundleSHA256)
}

func TestDesiredStateSyncerPolicyCaps(t *testing.T) {
	scheme := newTestScheme(t)
	mm, caSecret, caBundle := setupSyncerTestFixtures(t)
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(mm, caSecret).Build()

	validDigest := strings.Repeat("d", 64)
	srv := newMockMTLSCoreServer(t, caBundle, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(DesiredPluginsResponse{
			Plugins: []DesiredPlugin{
				{
					// Allowed registry, but over MaxReplicasCap.
					PluginID:    "com.mattermost.allowed",
					Enabled:     true,
					Source:      SourceOCI,
					Image:       "ghcr.io/mattermost/plugin-allowed@sha256:" + validDigest,
					Replicas:    10,
					MaxReplicas: 25,
				},
				{
					// Disallowed registry.
					PluginID: "com.evil.untrusted",
					Enabled:  true,
					Source:   SourceOCI,
					Image:    "evil.example.com/untrusted/plugin@sha256:" + validDigest,
					Replicas: 1,
				},
				{
					// Disallowed LoaderImage override.
					PluginID:     "com.mattermost.badloader",
					Enabled:      true,
					Source:       SourceBundle,
					BundleURL:    "https://mm-core-gateway.mattermost.svc:8444/v2/operator/bundles/bad.tar.gz",
					BundleSHA256: validDigest,
					LoaderImage:  "evil.example.com/bad-loader:v1",
					Replicas:     1,
				},
			},
		})
	}))

	cfg := mmv2alpha1.DesiredStateSyncerConfig{AllowConsoleInstalls: true}
	cfg.CoreDesiredStateURL = srv.URL
	cfg.MaxReplicasCap = 3
	cfg.AllowedImageRegistries = []string{"ghcr.io/mattermost", "registry.corp.internal"}
	syncer := NewDesiredStateSyncer(k8sClient, logr.Discard(), cfg)

	require.NoError(t, syncer.SyncInstallation(context.Background(), mm))

	allowedKey := types.NamespacedName{Name: mmv2alpha1.ResourceName("com.mattermost.allowed"), Namespace: mm.Namespace}
	allowedCR := &mmv2alpha1.MattermostPlugin{}
	require.NoError(t, k8sClient.Get(context.Background(), allowedKey, allowedCR))
	assert.Equal(t, int32(3), *allowedCR.Spec.Replicas)
	require.NotNil(t, allowedCR.Spec.MaxReplicas)
	assert.Equal(t, int32(3), *allowedCR.Spec.MaxReplicas)

	for _, rejectedID := range []string{"com.evil.untrusted", "com.mattermost.badloader"} {
		err := k8sClient.Get(context.Background(), types.NamespacedName{
			Name:      mmv2alpha1.ResourceName(rejectedID),
			Namespace: mm.Namespace,
		}, &mmv2alpha1.MattermostPlugin{})
		assert.True(t, k8sErrors.IsNotFound(err), "disallowed plugin %s must not be created", rejectedID)
	}
}

func TestIsImageRegistryAllowed(t *testing.T) {
	assert.True(t, IsImageRegistryAllowed("anything.io/foo:v1", nil))
	assert.True(t, IsImageRegistryAllowed("ghcr.io/mattermost/plugin@sha256:abc", []string{"ghcr.io/mattermost"}))
	assert.True(t, IsImageRegistryAllowed("ghcr.io/mattermost/plugin:v1", []string{"ghcr.io"}))
	assert.True(t, IsImageRegistryAllowed("mattermost/plugin:v1", []string{"docker.io/mattermost"}))
	assert.True(t, IsImageRegistryAllowed("alpine:3.19", []string{"docker.io"}))
	assert.False(t, IsImageRegistryAllowed("ghcr.io/otherorg/plugin:v1", []string{"ghcr.io/mattermost"}))
	assert.False(t, IsImageRegistryAllowed("evil.io/mattermost/plugin:v1", []string{"ghcr.io/mattermost"}))
}

func TestAllTablesApprovalEnforcement(t *testing.T) {
	scheme := newTestScheme(t)
	mm, caSecret, caBundle := setupSyncerTestFixtures(t)
	mm.Spec.Database.External = &mmv1beta.ExternalDatabase{Secret: "mm-db"}
	_, dbSecret := newExternalDatabase(mm.Namespace, "postgres://mm@db/mm")
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&mmv2alpha1.MattermostPlugin{}).WithObjects(mm, caSecret, dbSecret).Build()

	sha := strings.Repeat("a", 64)
	var approved atomic.Bool
	srv := newMockMTLSCoreServer(t, caBundle, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(DesiredPluginsResponse{
			Plugins: []DesiredPlugin{
				{
					PluginID:           "com.mattermost.priv",
					Enabled:            true,
					Source:             SourceBundle,
					BundleURL:          "https://mm-core-gateway.mattermost.svc:8444/v2/operator/bundles/priv.tar.gz",
					BundleSHA256:       sha,
					DatabaseAccess:     mmv2alpha1.PluginDatabaseAccessAllTables,
					PrivilegedApproved: approved.Load(),
					PermissionsSHA256:  sha,
					ConsentApproved:    true,
					Replicas:           1,
				},
			},
		})
	}))

	cfg := mmv2alpha1.DesiredStateSyncerConfig{AllowConsoleInstalls: true}
	cfg.CoreDesiredStateURL = srv.URL
	syncer := NewDesiredStateSyncer(k8sClient, logr.Discard(), cfg)

	reconciler := &MattermostPluginReconciler{
		Client:             k8sClient,
		Log:                logr.Discard(),
		Scheme:             scheme,
		DefaultLoaderImage: mmv2alpha1.DefaultLoaderImage,
	}

	ctx := context.Background()
	crName := mmv2alpha1.ResourceName("com.mattermost.priv")
	crKey := types.NamespacedName{Name: crName, Namespace: mm.Namespace}

	require.NoError(t, syncer.SyncInstallation(ctx, mm))
	cr := &mmv2alpha1.MattermostPlugin{}
	require.NoError(t, k8sClient.Get(ctx, crKey, cr))
	assert.Equal(t, mmv2alpha1.PluginDatabaseAccessAllTables, cr.Spec.Database.Access)
	assert.False(t, cr.Spec.PrivilegedApproved, "Syncer must never auto-approve privileged plugins")

	_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: crKey})
	require.NoError(t, err)
	require.NoError(t, k8sClient.Get(ctx, crKey, cr))
	assert.Equal(t, mmv2alpha1.PluginStateApprovalRequired, cr.Status.State)

	privCond := meta.FindStatusCondition(cr.Status.Conditions, ConditionPrivilegedApprovalRequired)
	require.NotNil(t, privCond)
	assert.Equal(t, metav1.ConditionTrue, privCond.Status)
	assert.Contains(t, privCond.Message, "all_tables")

	err = k8sClient.Get(ctx, crKey, &appsv1.Deployment{})
	assert.True(t, k8sErrors.IsNotFound(err), "Unapproved privileged plugin must not deploy pods")

	approved.Store(true)
	require.NoError(t, syncer.SyncInstallation(ctx, mm))
	require.NoError(t, k8sClient.Get(ctx, crKey, cr))
	assert.True(t, cr.Spec.PrivilegedApproved)

	_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: crKey})
	require.NoError(t, err)
	require.NoError(t, k8sClient.Get(ctx, crKey, cr))
	privCond = meta.FindStatusCondition(cr.Status.Conditions, ConditionPrivilegedApprovalRequired)
	require.NotNil(t, privCond)
	assert.Equal(t, metav1.ConditionFalse, privCond.Status)

	dep := &appsv1.Deployment{}
	require.NoError(t, k8sClient.Get(ctx, crKey, dep))
	assert.Equal(t, int32(1), *dep.Spec.Replicas)
}

func TestDesiredStateSyncerV1AndV2RuntimeRouting(t *testing.T) {
	scheme := newTestScheme(t)
	mm, caSecret, caBundle := setupSyncerTestFixtures(t)
	external, dbSecret := newExternalDatabase(mm.Namespace, "postgres://mm@db/mm")
	mm.Spec = external.Spec
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&mmv2alpha1.MattermostPlugin{}).WithObjects(mm, caSecret, dbSecret).Build()

	sha := strings.Repeat("c", 64)
	srv := newMockMTLSCoreServer(t, caBundle, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(DesiredPluginsResponse{
			Plugins: []DesiredPlugin{
				{
					PluginID:           "com.mattermost.unmodified-v1",
					Enabled:            true,
					Source:             SourceBundle,
					ProtocolVersion:    1,
					BundleURL:          "https://mm-core-gateway.mattermost.svc:8444/v2/operator/bundles/v1.tar.gz",
					BundleSHA256:       sha,
					PrivilegedApproved: true,
					PermissionsSHA256:  sha,
					ConsentApproved:    true,
					Replicas:           1,
				},
				{
					PermissionsSHA256: sha,
					ConsentApproved:   true,
					PluginID:          "com.mattermost.native-v2",
					Enabled:           true,
					Source:            SourceBundle,
					ProtocolVersion:   2,
					BundleURL:         "https://mm-core-gateway.mattermost.svc:8444/v2/operator/bundles/v2.tar.gz",
					BundleSHA256:      sha,
					Replicas:          1,
				},
			},
		})
	}))

	cfg := mmv2alpha1.DesiredStateSyncerConfig{AllowConsoleInstalls: true}
	cfg.CoreDesiredStateURL = srv.URL
	syncer := NewDesiredStateSyncer(k8sClient, logr.Discard(), cfg)

	reconciler := &MattermostPluginReconciler{
		Client:             k8sClient,
		Log:                logr.Discard(),
		Scheme:             scheme,
		DefaultLoaderImage: mmv2alpha1.DefaultLoaderImage,
		DefaultRunnerImage: mmv2alpha1.DefaultRunnerImage,
	}

	ctx := context.Background()
	require.NoError(t, syncer.SyncInstallation(ctx, mm))

	v1Key := types.NamespacedName{Name: mmv2alpha1.ResourceName("com.mattermost.unmodified-v1"), Namespace: mm.Namespace}
	v1CR := &mmv2alpha1.MattermostPlugin{}
	require.NoError(t, k8sClient.Get(ctx, v1Key, v1CR))
	assert.Equal(t, mmv2alpha1.PluginRuntimeRunner, v1CR.Spec.Runtime)

	_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: v1Key})
	require.NoError(t, err)
	v1Dep := &appsv1.Deployment{}
	require.NoError(t, k8sClient.Get(ctx, v1Key, v1Dep))
	assert.Equal(t, mmv2alpha1.DefaultRunnerImage, v1Dep.Spec.Template.Spec.Containers[0].Image)
	v1Env := map[string]string{}
	for _, e := range v1Dep.Spec.Template.Spec.Containers[0].Env {
		v1Env[e.Name] = e.Value
	}
	assert.Equal(t, "/run/plugin-bundle", v1Env["PLUGIN_BUNDLE_DIR"])
	assert.Equal(t, "true", v1Env["MM_PLUGIN_V1_SUPERVISE"])

	v2Key := types.NamespacedName{Name: mmv2alpha1.ResourceName("com.mattermost.native-v2"), Namespace: mm.Namespace}
	v2CR := &mmv2alpha1.MattermostPlugin{}
	require.NoError(t, k8sClient.Get(ctx, v2Key, v2CR))
	assert.Equal(t, mmv2alpha1.PluginRuntimeNative, v2CR.Spec.Runtime)

	_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: v2Key})
	require.NoError(t, err)
	v2Dep := &appsv1.Deployment{}
	require.NoError(t, k8sClient.Get(ctx, v2Key, v2Dep))
	assert.Equal(t, mmv2alpha1.DefaultLoaderImage, v2Dep.Spec.Template.Spec.Containers[0].Image)
	v2Env := map[string]string{}
	for _, e := range v2Dep.Spec.Template.Spec.Containers[0].Env {
		v2Env[e.Name] = e.Value
	}
	assert.NotContains(t, v2Env, "MM_PLUGIN_V1_SUPERVISE")
}

func TestDesiredStateSyncerRevokesApproval(t *testing.T) {
	mm, caSecret, caBundle := setupSyncerTestFixtures(t)
	k8sClient := fake.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(mm, caSecret).Build()

	hash := strings.Repeat("a", 64)
	var consent atomic.Bool
	consent.Store(true)
	srv := newMockMTLSCoreServer(t, caBundle, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(DesiredPluginsResponse{Plugins: []DesiredPlugin{{
			PluginID:          "com.mattermost.demo",
			Enabled:           true,
			Image:             "mattermost/demo@sha256:" + hash,
			PermissionsSHA256: hash,
			ConsentApproved:   consent.Load(),
			Hooks:             []string{"MessageHasBeenPosted"},
		}}})
	}))
	cfg := mmv2alpha1.DesiredStateSyncerConfig{AllowConsoleInstalls: true}
	cfg.CoreDesiredStateURL = srv.URL
	syncer := NewDesiredStateSyncer(k8sClient, logr.Discard(), cfg)

	ctx := context.Background()
	cr := &mmv2alpha1.MattermostPlugin{}
	sync := func() {
		require.NoError(t, syncer.SyncInstallation(ctx, mm))
		require.NoError(t, k8sClient.Get(ctx, types.NamespacedName{Name: mmv2alpha1.ResourceName("com.mattermost.demo"), Namespace: mm.Namespace}, cr))
	}

	sync()
	assert.Equal(t, hash, cr.Annotations[pluginres.AnnotationCoreApprovedPermissionsSHA256])
	assert.Equal(t, []string{"MessageHasBeenPosted"}, cr.Spec.Hooks)
	consent.Store(false)
	sync()
	assert.NotContains(t, cr.Annotations, pluginres.AnnotationCoreApprovedPermissionsSHA256)
}

func TestDesiredStateSyncerClosesConnections(t *testing.T) {
	mm, caSecret, caBundle := setupSyncerTestFixtures(t)
	k8sClient := fake.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(mm, caSecret).Build()
	srv := newMockMTLSCoreServer(t, caBundle, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.True(t, r.Close, "the connection must not stay open after the request")
		_ = json.NewEncoder(w).Encode(DesiredPluginsResponse{})
	}))
	cfg := mmv2alpha1.DesiredStateSyncerConfig{AllowConsoleInstalls: true}
	cfg.CoreDesiredStateURL = srv.URL
	syncer := NewDesiredStateSyncer(k8sClient, logr.Discard(), cfg)

	require.NoError(t, syncer.SyncInstallation(context.Background(), mm))
}

func TestSyncAllSkipsInstallationsWithoutPluginV2(t *testing.T) {
	mm, caSecret, caBundle := setupSyncerTestFixtures(t)
	mm.Spec.PluginV2 = nil
	k8sClient := fake.NewClientBuilder().WithScheme(newTestScheme(t)).WithObjects(mm, caSecret).Build()
	var requests atomic.Int32
	srv := newMockMTLSCoreServer(t, caBundle, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_ = json.NewEncoder(w).Encode(DesiredPluginsResponse{})
	}))
	cfg := mmv2alpha1.DesiredStateSyncerConfig{AllowConsoleInstalls: true}
	cfg.CoreDesiredStateURL = srv.URL
	syncer := NewDesiredStateSyncer(k8sClient, logr.Discard(), cfg)

	require.NoError(t, syncer.SyncAll(context.Background()))
	assert.Zero(t, requests.Load())

	mm.Spec.PluginV2 = &mmv1beta.PluginV2{Enabled: true}
	require.NoError(t, k8sClient.Update(context.Background(), mm))
	require.NoError(t, syncer.SyncAll(context.Background()))
	assert.Equal(t, int32(1), requests.Load())
}
