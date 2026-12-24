// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package mattermostplugin

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	k8sErrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
	pluginres "github.com/mattermost/mattermost-operator/pkg/plugin"
	plugintls "github.com/mattermost/mattermost-operator/pkg/plugin/tls"
)

const (
	// DesiredPluginsPath is Core's mTLS endpoint returning System Console desired plugin state.
	DesiredPluginsPath = "/v2/operator/desired-plugins"
	// OperatorBundlesPathPrefix is Core's mTLS endpoint prefix serving plugin .tar.gz bundles.
	OperatorBundlesPathPrefix = "/v2/operator/bundles/"

	maxDesiredStateResponseBytes = 10 << 20 // 10 MiB safety cap
)

// BundleSource matches Core gateway.BundleSource ("bundle" or "oci").
type BundleSource string

const (
	SourceBundle BundleSource = "bundle"
	SourceOCI    BundleSource = "oci"
)

// DesiredPluginsResponse matches Core's gateway.DesiredPluginsResponse JSON payload
// returned by GET /v2/operator/desired-plugins.
type DesiredPluginsResponse struct {
	Revision int64           `json:"revision"`
	Plugins  []DesiredPlugin `json:"plugins"`
}

// DesiredPlugin matches Core's gateway.DesiredPlugin JSON contract, plus optional
// Operator-side overrides for forward compatibility.
type DesiredPlugin struct {
	PluginID                 string                          `json:"plugin_id"`
	Version                  string                          `json:"version,omitempty"`
	Enabled                  bool                            `json:"enabled"`
	Source                   BundleSource                    `json:"source,omitempty"`
	BundleSHA256             string                          `json:"bundle_sha256,omitempty"`
	BundleURL                string                          `json:"bundle_url,omitempty"`
	Image                    string                          `json:"image,omitempty"`
	PermissionsSHA256        string                          `json:"permissions_sha256,omitempty"`
	ConsentApproved          bool                            `json:"consent_approved,omitempty"`
	Revision                 int64                           `json:"revision,omitempty"`
	ProtocolVersion          int                             `json:"protocol_version,omitempty"`
	Runtime                  mmv2alpha1.PluginRuntime        `json:"runtime,omitempty"`
	DatabaseAccess           mmv2alpha1.PluginDatabaseAccess `json:"database_access,omitempty"`
	Privileged               bool                            `json:"privileged,omitempty"`
	PrivilegedApproved       bool                            `json:"privileged_approved,omitempty"`
	Scopes                   []string                        `json:"scopes,omitempty"`
	Hooks                    []string                        `json:"hooks,omitempty"`
	HookFailPolicies         map[string]string               `json:"hook_fail_policies,omitempty"`
	AllowedFilestorePrefixes []string                        `json:"allowed_filestore_prefixes,omitempty"`
	DeclaredCommandTriggers  []string                        `json:"declared_command_triggers,omitempty"`
	DeclaredSecretKeys       []string                        `json:"declared_secret_keys,omitempty"`
	EgressHosts              []string                        `json:"egress_hosts,omitempty"`
	CoreMetrics              bool                            `json:"core_metrics,omitempty"`
	QPSLimit                 int                             `json:"qps_limit,omitempty"`
	Replicas                 int32                           `json:"replicas,omitempty"`
	MaxReplicas              int32                           `json:"max_replicas,omitempty"`

	// Optional Operator-only overrides (not required from Core gateway.DesiredPlugin).
	Placement          mmv2alpha1.PluginPlacement `json:"placement,omitempty"`
	AllowUnpinnedImage bool                       `json:"allow_unpinned_image,omitempty"`
	LoaderImage        string                     `json:"loader_image,omitempty"`
	RunnerImage        string                     `json:"runner_image,omitempty"`
}

// DesiredStateSyncer pulls desired plugin state from Core over mTLS and reconciles
// console-managed MattermostPlugin CRs while enforcing GitOps precedence and policy caps.
type DesiredStateSyncer struct {
	Client             client.Client
	Log                logr.Logger
	Config             mmv2alpha1.DesiredStateSyncerConfig
	Clock              func() time.Time
	MaxConcurrentSyncs int
}

// NewDesiredStateSyncer constructs a DesiredStateSyncer with default timing if unset.
func NewDesiredStateSyncer(c client.Client, log logr.Logger, cfg mmv2alpha1.DesiredStateSyncerConfig) *DesiredStateSyncer {
	if cfg.SyncInterval <= 0 {
		cfg.SyncInterval = mmv2alpha1.DefaultDesiredStateSyncInterval
	}
	if cfg.RequestTimeout <= 0 {
		cfg.RequestTimeout = mmv2alpha1.DefaultDesiredStateRequestTimeout
	}
	if cfg.DefaultLoaderImage == "" {
		cfg.DefaultLoaderImage = mmv2alpha1.DefaultLoaderImage
	}
	if cfg.DefaultRunnerImage == "" {
		cfg.DefaultRunnerImage = mmv2alpha1.DefaultRunnerImage
	}
	return &DesiredStateSyncer{
		Client:             c,
		Log:                log,
		Config:             cfg,
		Clock:              time.Now,
		MaxConcurrentSyncs: defaultMaxConcurrentReconciles,
	}
}

// Start implements controller-runtime manager.Runnable for periodic desired-state polling.
func (s *DesiredStateSyncer) Start(ctx context.Context) error {
	if !s.Config.AllowConsoleInstalls {
		s.Log.Info("Console plugin sync disabled (AllowConsoleInstalls=false); locked-down GitOps mode active")
		<-ctx.Done()
		return nil
	}

	if err := s.SyncAll(ctx); err != nil {
		s.Log.Error(err, "Initial desired plugin state sync failed; existing CRs preserved")
	}

	ticker := time.NewTicker(s.Config.SyncInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := s.SyncAll(ctx); err != nil {
				s.Log.Error(err, "Periodic desired plugin state sync failed; existing CRs preserved")
			}
		}
	}
}

// SyncAll syncs desired plugin state for every Mattermost installation in the cluster
// using a bounded parallel worker pool so one unreachable tenant cannot stall the fleet.
func (s *DesiredStateSyncer) SyncAll(ctx context.Context) error {
	if !s.Config.AllowConsoleInstalls {
		return nil
	}

	mmList := &mmv1beta.MattermostList{}
	if err := s.Client.List(ctx, mmList); err != nil {
		return fmt.Errorf("list Mattermost installations: %w", err)
	}
	if len(mmList.Items) == 0 {
		return nil
	}

	workers := s.MaxConcurrentSyncs
	if workers <= 0 {
		workers = defaultMaxConcurrentReconciles
	}
	if workers > len(mmList.Items) {
		workers = len(mmList.Items)
	}

	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	var errMu sync.Mutex
	var firstErr error

	for i := range mmList.Items {
		mm := &mmList.Items[i]
		if !mm.PluginV2Enabled() {
			continue
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(inst *mmv1beta.Mattermost) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := s.SyncInstallation(ctx, inst); err != nil {
				s.Log.Error(err, "Failed to sync desired plugins for Mattermost installation",
					"namespace", inst.Namespace, "name", inst.Name)
				errMu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				errMu.Unlock()
			}
		}(mm)
	}
	wg.Wait()
	return firstErr
}

// SyncInstallation pulls desired plugin state from Core for a single Mattermost installation
// and reconciles only mattermost.com/managed-by=console MattermostPlugin CRs.
func (s *DesiredStateSyncer) SyncInstallation(ctx context.Context, mm *mmv1beta.Mattermost) error {
	if !s.Config.AllowConsoleInstalls {
		return nil
	}

	resp, err := s.fetchDesiredPlugins(ctx, mm)
	if err != nil {
		// A failed fetch must never prune or change existing CRs.
		s.Log.Error(err, "Core desired-plugins fetch failed; treating as no-op and preserving existing CRs",
			"namespace", mm.Namespace, "installation", mm.Name)
		return err
	}

	existingList := &mmv2alpha1.MattermostPluginList{}
	if err := s.Client.List(ctx, existingList, client.InNamespace(mm.Namespace)); err != nil {
		return fmt.Errorf("list MattermostPlugins in %s: %w", mm.Namespace, err)
	}

	byPluginID := make(map[string]*mmv2alpha1.MattermostPlugin, len(existingList.Items))
	byName := make(map[string]*mmv2alpha1.MattermostPlugin, len(existingList.Items))
	ownedByMM := make([]*mmv2alpha1.MattermostPlugin, 0, len(existingList.Items))
	for i := range existingList.Items {
		item := &existingList.Items[i]
		byName[item.Name] = item
		if item.Spec.MattermostRef.Name != mm.Name {
			continue
		}
		ownedByMM = append(ownedByMM, item)
		// With duplicate CRs for a pluginID, a non-console one wins so GitOps keeps precedence.
		if prev, ok := byPluginID[item.Spec.PluginID]; !ok || prev.IsConsoleManaged() {
			byPluginID[item.Spec.PluginID] = item
		}
	}

	installedIDs := make(map[string]struct{}, len(resp.Plugins))

	for _, dp := range resp.Plugins {
		if strings.TrimSpace(dp.PluginID) == "" {
			s.Log.Info("Skipping desired plugin entry with empty plugin_id")
			continue
		}
		installedIDs[dp.PluginID] = struct{}{}
		crName := mmv2alpha1.ResourceName(dp.PluginID)

		// GitOps precedence: never modify a CR without managed-by=console, whether it matches
		// by pluginID or by resource name.
		existing := byPluginID[dp.PluginID]
		if existing == nil {
			existing = byName[crName]
		}
		if existing != nil && !existing.IsConsoleManaged() {
			s.Log.Info("Skipping Console desired plugin due to GitOps precedence conflict",
				"pluginID", dp.PluginID,
				"existingCR", existing.Name,
				"managedBy", existing.Labels[mmv2alpha1.LabelManagedBy],
				"namespace", mm.Namespace)
			continue
		}
		if !dp.Enabled {
			if err := s.disablePlugin(ctx, byPluginID[dp.PluginID]); err != nil {
				return err
			}
			continue
		}

		desiredSpec, policyErr := s.buildDesiredSpec(mm, dp)
		if policyErr != nil {
			s.Log.Info("Rejecting Console desired plugin due to policy violation",
				"pluginID", dp.PluginID,
				"reason", policyErr.Error(),
				"namespace", mm.Namespace)
			continue
		}

		approvedHash := ""
		if dp.ConsentApproved {
			approvedHash = dp.PermissionsSHA256
		}

		if existing == nil {
			newCR := &mmv2alpha1.MattermostPlugin{
				ObjectMeta: metav1.ObjectMeta{
					Name:      crName,
					Namespace: mm.Namespace,
					Labels: map[string]string{
						mmv2alpha1.LabelManagedBy: mmv2alpha1.ManagedByConsole,
					},
				},
				Spec: desiredSpec,
			}
			if approvedHash != "" {
				metav1.SetMetaDataAnnotation(&newCR.ObjectMeta, pluginres.AnnotationCoreApprovedPermissionsSHA256, approvedHash)
			}
			if err := s.Client.Create(ctx, newCR); err != nil {
				return fmt.Errorf("create console MattermostPlugin %q: %w", crName, err)
			}
			s.Log.Info("Created console-managed MattermostPlugin CR",
				"pluginID", dp.PluginID, "name", crName, "namespace", mm.Namespace)
			continue
		}

		keepAdminSettings(&desiredSpec, &existing.Spec)
		specChanged := !apiequality.Semantic.DeepEqual(existing.Spec, desiredSpec)
		approvedHashChanged := existing.Annotations[pluginres.AnnotationCoreApprovedPermissionsSHA256] != approvedHash
		if specChanged || approvedHashChanged {
			updated := existing.DeepCopy()
			updated.Spec = desiredSpec
			if approvedHash != "" {
				metav1.SetMetaDataAnnotation(&updated.ObjectMeta, pluginres.AnnotationCoreApprovedPermissionsSHA256, approvedHash)
			} else {
				delete(updated.Annotations, pluginres.AnnotationCoreApprovedPermissionsSHA256)
			}
			if err := s.Client.Update(ctx, updated); err != nil {
				return fmt.Errorf("update console MattermostPlugin %q: %w", existing.Name, err)
			}
			s.Log.Info("Updated console-managed MattermostPlugin CR",
				"pluginID", dp.PluginID, "name", existing.Name, "namespace", mm.Namespace)
		}
	}

	// Prune console CRs of plugins that were removed. Other CRs are never deleted.
	for _, existing := range ownedByMM {
		if !existing.IsConsoleManaged() {
			continue
		}
		if _, installed := installedIDs[existing.Spec.PluginID]; !installed {
			if err := s.Client.Delete(ctx, existing); err != nil && !k8sErrors.IsNotFound(err) {
				return fmt.Errorf("delete console MattermostPlugin %q: %w", existing.Name, err)
			}
			s.Log.Info("Deleted removed console-managed MattermostPlugin CR",
				"pluginID", existing.Spec.PluginID, "name", existing.Name, "namespace", mm.Namespace)
		}
	}

	return nil
}

// disablePlugin keeps the CR, because it holds the settings of the cluster admin.
func (s *DesiredStateSyncer) disablePlugin(ctx context.Context, existing *mmv2alpha1.MattermostPlugin) error {
	if existing == nil || existing.Spec.Disabled {
		return nil
	}
	updated := existing.DeepCopy()
	updated.Spec.Disabled = true
	if err := s.Client.Update(ctx, updated); err != nil {
		return fmt.Errorf("disable console MattermostPlugin %q: %w", existing.Name, err)
	}
	s.Log.Info("Disabled console-managed MattermostPlugin CR",
		"pluginID", existing.Spec.PluginID, "name", existing.Name, "namespace", existing.Namespace)
	return nil
}

// keepAdminSettings copies the settings that Core never sends, which are the cluster admin's.
func keepAdminSettings(desired, existing *mmv2alpha1.MattermostPluginSpec) {
	desired.ImagePullPolicy = existing.ImagePullPolicy
	desired.ImagePullSecrets = existing.ImagePullSecrets
	desired.Autoscaling = existing.Autoscaling
	desired.OnInstall = existing.OnInstall
	desired.HasClosedGuard = existing.HasClosedGuard
	desired.Resources = existing.Resources
	desired.StaticFilters = existing.StaticFilters
	desired.NetworkPolicy = existing.NetworkPolicy
	desired.TLS = existing.TLS
	desired.Proxy = existing.Proxy
	desired.SecretRefs = existing.SecretRefs
	desired.Env = existing.Env
	// The API server refuses these for any other plugin.
	if desired.Runtime == mmv2alpha1.PluginRuntimeNative && desired.Database.Access == mmv2alpha1.PluginDatabaseAccessAllTables {
		desired.Database.ConnectionLimit = existing.Database.ConnectionLimit
		desired.Database.PoolerSecretRef = existing.Database.PoolerSecretRef
	}
}

func (s *DesiredStateSyncer) buildDesiredSpec(mm *mmv1beta.Mattermost, dp DesiredPlugin) (mmv2alpha1.MattermostPluginSpec, error) {
	bundleSHA := strings.TrimSpace(dp.BundleSHA256)
	bundleURL := strings.TrimSpace(dp.BundleURL)
	if bundleURL == "" && dp.Source == SourceBundle && bundleSHA != "" {
		bundleURL = fmt.Sprintf("%s%s/%s", OperatorBundlesPathPrefix, dp.PluginID, bundleSHA)
	}
	if strings.HasPrefix(bundleURL, "/") {
		bundleURL = fmt.Sprintf("https://%s:%d%s", mmv2alpha1.CoreGatewayHost(mm.Namespace), pluginres.PortCoreGateway, bundleURL)
	}
	hasBundle := bundleURL != ""
	hasImage := strings.TrimSpace(dp.Image) != ""
	if !hasBundle && !hasImage {
		return mmv2alpha1.MattermostPluginSpec{}, fmt.Errorf("desired plugin %q must specify either image or bundle_url", dp.PluginID)
	}
	if hasBundle && bundleSHA == "" {
		return mmv2alpha1.MattermostPluginSpec{}, fmt.Errorf("desired plugin %q with bundle_url requires bundle_sha256", dp.PluginID)
	}

	image := ""
	if hasImage {
		image = dp.Image
	}
	for _, ref := range []struct{ kind, image string }{
		{"image", image},
		{"loader image", dp.LoaderImage},
		{"runner image", dp.RunnerImage},
	} {
		if ref.image != "" && !IsImageRegistryAllowed(ref.image, s.Config.AllowedImageRegistries) {
			return mmv2alpha1.MattermostPluginSpec{}, fmt.Errorf("%s %q is not from an allowed registry (%s)",
				ref.kind, ref.image, strings.Join(s.Config.AllowedImageRegistries, ", "))
		}
	}

	clamp := func(field string, requested int32) int32 {
		limit := s.Config.MaxReplicasCap
		if limit <= 0 || requested <= limit {
			return requested
		}
		s.Log.Info("Clamping Console-requested "+field+" to MaxReplicasCap",
			"pluginID", dp.PluginID, "requested", requested, "cap", limit)
		return limit
	}
	replicas := clamp("replicas", max(dp.Replicas, 1))
	maxReplicas := clamp("maxReplicas", dp.MaxReplicas)

	runtimeMode := dp.Runtime
	if runtimeMode == "" {
		if dp.ProtocolVersion == 1 {
			runtimeMode = mmv2alpha1.PluginRuntimeRunner
		} else {
			runtimeMode = mmv2alpha1.PluginRuntimeNative
		}
	}
	placement := cmp.Or(dp.Placement, mmv2alpha1.PluginPlacementRemote)
	switch dp.DatabaseAccess {
	case "", mmv2alpha1.PluginDatabaseAccessOwnTables, mmv2alpha1.PluginDatabaseAccessAllTables:
	default:
		return mmv2alpha1.MattermostPluginSpec{}, fmt.Errorf("desired plugin %q has unsupported database_access %q", dp.PluginID, dp.DatabaseAccess)
	}

	spec := mmv2alpha1.MattermostPluginSpec{
		PluginID:                 dp.PluginID,
		Version:                  dp.Version,
		MattermostRef:            corev1.LocalObjectReference{Name: mm.Name},
		Placement:                placement,
		Runtime:                  runtimeMode,
		Image:                    dp.Image,
		AllowUnpinnedImage:       dp.AllowUnpinnedImage,
		Replicas:                 &replicas,
		ConfigSource:             mmv2alpha1.PluginConfigSourceConsole,
		PermissionsSHA256:        dp.PermissionsSHA256,
		Privileged:               dp.Privileged,
		PrivilegedApproved:       dp.PrivilegedApproved,
		Scopes:                   dp.Scopes,
		Hooks:                    dp.Hooks,
		HookFailPolicies:         dp.HookFailPolicies,
		AllowedFilestorePrefixes: dp.AllowedFilestorePrefixes,
		DeclaredCommandTriggers:  dp.DeclaredCommandTriggers,
		DeclaredSecretKeys:       dp.DeclaredSecretKeys,
		EgressHosts:              dp.EgressHosts,
		CoreMetrics:              dp.CoreMetrics,
		QPSLimit:                 dp.QPSLimit,
		// The API server fills in the CRD's defaults. Without them here, every sync would see a
		// difference and update the CR.
		Database: mmv2alpha1.PluginDatabaseSpec{
			Access: dp.DatabaseAccess,
		},
		TLS: mmv2alpha1.PluginTLSSpec{
			Mode:             mmv2alpha1.PluginTLSModeOperatorCA,
			RotateBeforeDays: 30,
		},
	}
	if maxReplicas > 0 {
		maxReplicas = max(maxReplicas, replicas)
		spec.MaxReplicas = &maxReplicas
	}
	if hasBundle {
		spec.Bundle = &mmv2alpha1.PluginBundleSource{
			BundleURL:    bundleURL,
			BundleSHA256: dp.BundleSHA256,
			LoaderImage:  dp.LoaderImage,
			RunnerImage:  dp.RunnerImage,
		}
	}

	return spec, nil
}

func (s *DesiredStateSyncer) fetchDesiredPlugins(ctx context.Context, mm *mmv1beta.Mattermost) (*DesiredPluginsResponse, error) {
	httpClient, err := s.httpClientForInstallation(ctx, mm)
	if err != nil {
		return nil, err
	}

	endpoint := desiredPluginsEndpoint(s.Config.CoreDesiredStateURL, mm.Namespace)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("build desired-plugins request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("call Core desired-plugins endpoint %q: %w", endpoint, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("Core desired-plugins endpoint %q returned HTTP %d: %s",
			endpoint, resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed DesiredPluginsResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxDesiredStateResponseBytes)).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("decode Core desired-plugins response: %w", err)
	}
	return &parsed, nil
}

func (s *DesiredStateSyncer) httpClientForInstallation(ctx context.Context, mm *mmv1beta.Mattermost) (*http.Client, error) {
	tlsCfg, err := s.buildInternalMTLSConfig(ctx, mm)
	if err != nil {
		return nil, err
	}
	return &http.Client{
		Timeout: s.Config.RequestTimeout,
		// The client is used for one request, so an idle connection would never be closed.
		Transport: &http.Transport{TLSClientConfig: tlsCfg, DisableKeepAlives: true},
	}, nil
}

func (s *DesiredStateSyncer) buildInternalMTLSConfig(ctx context.Context, mm *mmv1beta.Mattermost) (*tls.Config, error) {
	caSecret := &corev1.Secret{}
	caKey := types.NamespacedName{Name: mmv2alpha1.CASecretName(mm.Name), Namespace: mm.Namespace}
	if err := s.Client.Get(ctx, caKey, caSecret); err != nil {
		return nil, fmt.Errorf("load plugin internal CA secret %s/%s: %w", caKey.Namespace, caKey.Name, err)
	}

	caBundle, err := plugintls.ParseCABundle(caSecret.Data)
	if err != nil {
		return nil, fmt.Errorf("parse plugin internal CA secret: %w", err)
	}

	operatorSAN := fmt.Sprintf("mm-operator.%s.svc", mm.Namespace)
	leaf, err := plugintls.MintLeaf(caBundle, operatorSAN, s.Clock().UTC(), 24*time.Hour)
	if err != nil {
		return nil, fmt.Errorf("mint operator mTLS client cert: %w", err)
	}

	clientCert, err := tls.X509KeyPair(leaf.CertPEM, leaf.KeyPEM)
	if err != nil {
		return nil, fmt.Errorf("load operator mTLS client keypair: %w", err)
	}

	rootPool := x509.NewCertPool()
	if !rootPool.AppendCertsFromPEM(caBundle.TrustBundlePEM()) {
		return nil, fmt.Errorf("append internal CA trust bundle")
	}

	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{clientCert},
		RootCAs:      rootPool,
	}, nil
}

func desiredPluginsEndpoint(configuredURL, namespace string) string {
	trimmed := strings.TrimSpace(configuredURL)
	if trimmed == "" {
		return fmt.Sprintf("https://%s:%d%s", mmv2alpha1.CoreGatewayHost(namespace), pluginres.PortCoreGateway, DesiredPluginsPath)
	}
	trimmed = strings.TrimRight(trimmed, "/")
	if strings.HasSuffix(trimmed, DesiredPluginsPath) {
		return trimmed
	}
	return trimmed + DesiredPluginsPath
}

// IsImageRegistryAllowed checks whether an OCI image reference matches at least one
// allowed registry host or registry/repository prefix. Empty allowlist permits all registries.
func IsImageRegistryAllowed(image string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	registry, canonicalPath := parseImageRegistry(image)
	for _, entry := range allowed {
		norm := strings.ToLower(strings.TrimRight(strings.TrimSpace(entry), "/"))
		if norm == "" {
			continue
		}
		if registry == norm || canonicalPath == norm || strings.HasPrefix(canonicalPath, norm+"/") {
			return true
		}
	}
	return false
}

func parseImageRegistry(image string) (registry string, canonicalPath string) {
	ref, _, _ := strings.Cut(strings.TrimSpace(image), "@")
	parts := strings.Split(ref, "/")
	last := len(parts) - 1
	parts[last], _, _ = strings.Cut(parts[last], ":")
	path := strings.ToLower(strings.Join(parts, "/"))
	if last > 0 && (strings.ContainsAny(parts[0], ".:") || parts[0] == "localhost") {
		return strings.ToLower(parts[0]), path
	}
	return "docker.io", "docker.io/" + path
}
