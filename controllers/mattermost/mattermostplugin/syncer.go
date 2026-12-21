// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package mattermostplugin

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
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
	PluginID           string                        `json:"plugin_id"`
	Version            string                        `json:"version,omitempty"`
	Enabled            bool                          `json:"enabled"`
	Source             BundleSource                  `json:"source,omitempty"`
	BundleSHA256       string                        `json:"bundle_sha256,omitempty"`
	BundleURL          string                        `json:"bundle_url,omitempty"`
	Image              string                        `json:"image,omitempty"`
	PermissionsSHA256  string                        `json:"permissions_sha256,omitempty"`
	ConsentApproved    bool                          `json:"consent_approved,omitempty"`
	Revision           int64                         `json:"revision,omitempty"`
	ProtocolVersion    int                           `json:"protocol_version,omitempty"`
	Runtime            mmv2alpha1.PluginRuntime      `json:"runtime,omitempty"`
	DatabaseTier       mmv2alpha1.PluginDatabaseTier `json:"database_tier,omitempty"`
	PrivilegedApproved bool                          `json:"privileged_approved,omitempty"`
	Replicas           int32                         `json:"replicas,omitempty"`
	MaxReplicas        int32                         `json:"max_replicas,omitempty"`

	// Optional Operator-only overrides (not required from Core gateway.DesiredPlugin).
	Placement                mmv2alpha1.PluginPlacement `json:"placement,omitempty"`
	AllowUnpinnedImage       bool                       `json:"allow_unpinned_image,omitempty"`
	LoaderImage              string                     `json:"loader_image,omitempty"`
	RunnerImage              string                     `json:"runner_image,omitempty"`
	AcknowledgedCapabilities []string                   `json:"acknowledged_capabilities,omitempty"`
}

// DesiredStateSyncer pulls desired plugin state from Core over mTLS and reconciles
// console-managed MattermostPlugin CRs while enforcing GitOps precedence and policy caps.
type DesiredStateSyncer struct {
	Client     client.Client
	Log        logr.Logger
	Config     mmv2alpha1.DesiredStateSyncerConfig
	Clock      func() time.Time
	TLSConfig  *tls.Config
	HTTPClient *http.Client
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
		Client: c,
		Log:    log,
		Config: cfg,
		Clock:  time.Now,
	}
}

// Start implements controller-runtime manager.Runnable for periodic desired-state polling.
func (s *DesiredStateSyncer) Start(ctx context.Context) error {
	if !s.Config.AllowConsoleInstalls {
		s.Log.Info("Console plugin sync disabled (AllowConsoleInstalls=false); locked-down GitOps mode active")
		<-ctx.Done()
		return nil
	}

	interval := s.Config.SyncInterval
	if interval <= 0 {
		interval = mmv2alpha1.DefaultDesiredStateSyncInterval
	}

	if err := s.SyncAll(ctx); err != nil {
		s.Log.Error(err, "Initial desired plugin state sync failed; existing CRs preserved")
	}

	ticker := time.NewTicker(interval)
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

// SyncAll syncs desired plugin state for every Mattermost installation in the cluster.
func (s *DesiredStateSyncer) SyncAll(ctx context.Context) error {
	if !s.Config.AllowConsoleInstalls {
		return nil
	}

	mmList := &mmv1beta.MattermostList{}
	if err := s.Client.List(ctx, mmList); err != nil {
		return fmt.Errorf("list Mattermost installations: %w", err)
	}

	var firstErr error
	for i := range mmList.Items {
		mm := &mmList.Items[i]
		if err := s.SyncInstallation(ctx, mm); err != nil {
			s.Log.Error(err, "Failed to sync desired plugins for Mattermost installation",
				"namespace", mm.Namespace, "name", mm.Name)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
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
		// Failure safety: Core unreachable, 5xx, timeout, or bad payload is a strict no-op.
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
		// If duplicate CRs somehow exist for a pluginID, prefer keeping a non-console CR in the map
		// so GitOps precedence is always respected.
		if prev, ok := byPluginID[item.Spec.PluginID]; !ok || IsConsoleManaged(prev) {
			byPluginID[item.Spec.PluginID] = item
		}
	}

	activeDesiredIDs := make(map[string]struct{}, len(resp.Plugins))

	for _, dp := range resp.Plugins {
		if strings.TrimSpace(dp.PluginID) == "" {
			s.Log.Info("Skipping desired plugin entry with empty plugin_id")
			continue
		}
		if !dp.Enabled {
			continue
		}

		activeDesiredIDs[dp.PluginID] = struct{}{}
		crName := mmv2alpha1.ResourceName(dp.PluginID)

		// GitOps precedence: never modify or delete any existing CR that does not carry
		// mattermost.com/managed-by=console (matching either by pluginID or resource name).
		existing := byPluginID[dp.PluginID]
		if existing == nil {
			existing = byName[crName]
		}
		if existing != nil && !IsConsoleManaged(existing) {
			s.Log.Info("Skipping Console desired plugin due to GitOps precedence conflict",
				"pluginID", dp.PluginID,
				"existingCR", existing.Name,
				"managedBy", existing.Labels[mmv2alpha1.LabelManagedBy],
				"namespace", mm.Namespace)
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
			if err := s.Client.Create(ctx, newCR); err != nil {
				return fmt.Errorf("create console MattermostPlugin %q: %w", crName, err)
			}
			s.Log.Info("Created console-managed MattermostPlugin CR",
				"pluginID", dp.PluginID, "name", crName, "namespace", mm.Namespace)
			continue
		}

		if !apiequality.Semantic.DeepEqual(existing.Spec, desiredSpec) {
			updated := existing.DeepCopy()
			updated.Spec = desiredSpec
			if err := s.Client.Update(ctx, updated); err != nil {
				return fmt.Errorf("update console MattermostPlugin %q: %w", existing.Name, err)
			}
			s.Log.Info("Updated console-managed MattermostPlugin CR",
				"pluginID", dp.PluginID, "name", existing.Name, "namespace", mm.Namespace)
		}
	}

	// Prune console-managed CRs removed or disabled in Core; never delete GitOps/manual CRs.
	for _, existing := range ownedByMM {
		if !IsConsoleManaged(existing) {
			continue
		}
		if _, stillDesired := activeDesiredIDs[existing.Spec.PluginID]; !stillDesired {
			if err := s.Client.Delete(ctx, existing); err != nil && !k8sErrors.IsNotFound(err) {
				return fmt.Errorf("delete console MattermostPlugin %q: %w", existing.Name, err)
			}
			s.Log.Info("Deleted removed console-managed MattermostPlugin CR",
				"pluginID", existing.Spec.PluginID, "name", existing.Name, "namespace", mm.Namespace)
		}
	}

	return nil
}

// IsConsoleManaged reports whether a MattermostPlugin CR carries mattermost.com/managed-by=console.
func IsConsoleManaged(p *mmv2alpha1.MattermostPlugin) bool {
	if p == nil || p.Labels == nil {
		return false
	}
	return p.Labels[mmv2alpha1.LabelManagedBy] == mmv2alpha1.ManagedByConsole
}

func (s *DesiredStateSyncer) buildDesiredSpec(mm *mmv1beta.Mattermost, dp DesiredPlugin) (mmv2alpha1.MattermostPluginSpec, error) {
	bundleURL := strings.TrimSpace(dp.BundleURL)
	if bundleURL == "" && dp.Source == SourceBundle && strings.TrimSpace(dp.BundleSHA256) != "" {
		bundleURL = fmt.Sprintf("%s%s/%s", OperatorBundlesPathPrefix, dp.PluginID, strings.TrimSpace(dp.BundleSHA256))
	}
	if strings.HasPrefix(bundleURL, "/") {
		bundleURL = fmt.Sprintf("https://%s:%d%s", mmv2alpha1.CoreGatewayHost(mm.Namespace), pluginres.PortCoreGateway, bundleURL)
	}
	hasBundle := bundleURL != ""
	hasImage := strings.TrimSpace(dp.Image) != ""
	if !hasBundle && !hasImage {
		return mmv2alpha1.MattermostPluginSpec{}, fmt.Errorf("desired plugin %q must specify either image or bundle_url", dp.PluginID)
	}
	if hasBundle && strings.TrimSpace(dp.BundleSHA256) == "" {
		return mmv2alpha1.MattermostPluginSpec{}, fmt.Errorf("desired plugin %q with bundle_url requires bundle_sha256", dp.PluginID)
	}

	if hasImage && !IsImageRegistryAllowed(dp.Image, s.Config.AllowedImageRegistries) {
		return mmv2alpha1.MattermostPluginSpec{}, fmt.Errorf("image %q is not from an allowed registry (%s)",
			dp.Image, strings.Join(s.Config.AllowedImageRegistries, ", "))
	}
	if dp.LoaderImage != "" && !IsImageRegistryAllowed(dp.LoaderImage, s.Config.AllowedImageRegistries) {
		return mmv2alpha1.MattermostPluginSpec{}, fmt.Errorf("loader image %q is not from an allowed registry (%s)",
			dp.LoaderImage, strings.Join(s.Config.AllowedImageRegistries, ", "))
	}
	if dp.RunnerImage != "" && !IsImageRegistryAllowed(dp.RunnerImage, s.Config.AllowedImageRegistries) {
		return mmv2alpha1.MattermostPluginSpec{}, fmt.Errorf("runner image %q is not from an allowed registry (%s)",
			dp.RunnerImage, strings.Join(s.Config.AllowedImageRegistries, ", "))
	}

	replicas := dp.Replicas
	if replicas < 1 {
		replicas = 1
	}
	maxReplicas := dp.MaxReplicas
	if s.Config.MaxReplicasCap > 0 {
		if replicas > s.Config.MaxReplicasCap {
			s.Log.Info("Clamping Console-requested replicas to MaxReplicasCap",
				"pluginID", dp.PluginID, "requested", replicas, "cap", s.Config.MaxReplicasCap)
			replicas = s.Config.MaxReplicasCap
		}
		if maxReplicas > s.Config.MaxReplicasCap {
			s.Log.Info("Clamping Console-requested maxReplicas to MaxReplicasCap",
				"pluginID", dp.PluginID, "requested", maxReplicas, "cap", s.Config.MaxReplicasCap)
			maxReplicas = s.Config.MaxReplicasCap
		}
	}

	runtimeMode := dp.Runtime
	if runtimeMode == "" {
		if dp.ProtocolVersion == 1 {
			runtimeMode = mmv2alpha1.PluginRuntimeRunner
		} else {
			runtimeMode = mmv2alpha1.PluginRuntimeNative
		}
	}
	placement := dp.Placement
	if placement == "" {
		placement = mmv2alpha1.PluginPlacementRemote
	}
	dbTier := dp.DatabaseTier
	if dbTier == "" {
		dbTier = mmv2alpha1.PluginDatabaseTierNone
	}
	switch dbTier {
	case mmv2alpha1.PluginDatabaseTierNone, mmv2alpha1.PluginDatabaseTierOwnTables, mmv2alpha1.PluginDatabaseTierPrivileged:
	default:
		return mmv2alpha1.MattermostPluginSpec{}, fmt.Errorf("desired plugin %q has unsupported database_tier %q", dp.PluginID, dbTier)
	}

	spec := mmv2alpha1.MattermostPluginSpec{
		PluginID:                 dp.PluginID,
		MattermostRef:            corev1.LocalObjectReference{Name: mm.Name},
		Placement:                placement,
		Runtime:                  runtimeMode,
		Image:                    dp.Image,
		AllowUnpinnedImage:       dp.AllowUnpinnedImage,
		Replicas:                 &replicas,
		ConfigSource:             mmv2alpha1.PluginConfigSourceConsole,
		PermissionsSHA256:        dp.PermissionsSHA256,
		AcknowledgedCapabilities: dp.AcknowledgedCapabilities,
		PrivilegedApproved:       dp.PrivilegedApproved,
		Database: mmv2alpha1.PluginDatabaseSpec{
			Tier: dbTier,
		},
	}
	if maxReplicas > 0 {
		if maxReplicas < replicas {
			maxReplicas = replicas
		}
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
	if s.HTTPClient != nil {
		return s.HTTPClient, nil
	}

	timeout := s.Config.RequestTimeout
	if timeout <= 0 {
		timeout = mmv2alpha1.DefaultDesiredStateRequestTimeout
	}

	var tlsCfg *tls.Config
	if s.TLSConfig != nil {
		tlsCfg = s.TLSConfig.Clone()
	} else {
		var err error
		tlsCfg, err = s.buildInternalMTLSConfig(ctx, mm)
		if err != nil {
			return nil, err
		}
	}

	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			TLSClientConfig: tlsCfg,
		},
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

	now := time.Now().UTC()
	if s.Clock != nil {
		now = s.Clock().UTC()
	}
	operatorSAN := fmt.Sprintf("mm-operator.%s.svc", mm.Namespace)
	leaf, err := plugintls.MintLeaf(caBundle, operatorSAN, now, 24*time.Hour)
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
	ref := strings.TrimSpace(image)
	if idx := strings.Index(ref, "@"); idx >= 0 {
		ref = ref[:idx]
	}
	parts := strings.Split(ref, "/")
	if len(parts) == 1 {
		repo := strings.Split(parts[0], ":")[0]
		return "docker.io", strings.ToLower("docker.io/" + repo)
	}
	first := parts[0]
	if strings.Contains(first, ".") || strings.Contains(first, ":") || first == "localhost" {
		// Strip tag from the final path segment.
		last := parts[len(parts)-1]
		if colon := strings.Index(last, ":"); colon >= 0 {
			parts[len(parts)-1] = last[:colon]
		}
		return strings.ToLower(first), strings.ToLower(strings.Join(parts, "/"))
	}
	last := parts[len(parts)-1]
	if colon := strings.Index(last, ":"); colon >= 0 {
		parts[len(parts)-1] = last[:colon]
	}
	return "docker.io", strings.ToLower("docker.io/" + strings.Join(parts, "/"))
}
