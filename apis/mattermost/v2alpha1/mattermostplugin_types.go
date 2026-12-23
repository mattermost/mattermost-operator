// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package v2alpha1

import (
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// PluginPlacement selects whether a plugin runs in-process on Core or as a remote pod.
// +kubebuilder:validation:Enum=inProcess;remote
type PluginPlacement string

const (
	PluginPlacementInProcess PluginPlacement = "inProcess"
	PluginPlacementRemote    PluginPlacement = "remote"
)

// PluginRuntime selects the remote pod runtime mode, matching Core's registry.Runtime* constants.
// +kubebuilder:validation:Enum=runner;native
type PluginRuntime string

const (
	// PluginRuntimeRunner runs an unmodified v1 plugin inside the plugin-runner bridge (Mode 2 / bundle-loaded v1).
	PluginRuntimeRunner PluginRuntime = "runner"
	// PluginRuntimeNative runs a standalone Plugin v2 binary directly (Mode 4).
	PluginRuntimeNative PluginRuntime = "native"
)

// PluginConfigSource declares the authoritative owner of plugin settings.
// +kubebuilder:validation:Enum=cr;console
type PluginConfigSource string

const (
	PluginConfigSourceCR      PluginConfigSource = "cr"
	PluginConfigSourceConsole PluginConfigSource = "console"
)

// PluginDatabaseAccess selects a plugin's direct database access. Empty means none.
// +kubebuilder:validation:Enum="";own_tables;all_tables
type PluginDatabaseAccess string

const (
	// PluginDatabaseAccessOwnTables gives the plugin its own schema. It requires runtime native.
	PluginDatabaseAccessOwnTables PluginDatabaseAccess = "own_tables"
	// PluginDatabaseAccessAllTables lets the plugin do everything Core's database role can do.
	PluginDatabaseAccessAllTables PluginDatabaseAccess = "all_tables"
)

// PluginPoolerMode selects the database connection pooler mode.
// +kubebuilder:validation:Enum=direct;transaction
type PluginPoolerMode string

const (
	PluginPoolerModeDirect      PluginPoolerMode = "direct"
	PluginPoolerModeTransaction PluginPoolerMode = "transaction"
)

// PluginTLSMode selects how mTLS certificates are issued for the plugin pod.
// +kubebuilder:validation:Enum=operator-ca;cert-manager;existing-secret
type PluginTLSMode string

const (
	PluginTLSModeOperatorCA     PluginTLSMode = "operator-ca"
	PluginTLSModeCertManager    PluginTLSMode = "cert-manager"
	PluginTLSModeExistingSecret PluginTLSMode = "existing-secret"
)

// PluginState describes the lifecycle state of a MattermostPlugin.
type PluginState string

const (
	PluginStateReconciling      PluginState = "reconciling"
	PluginStateReady            PluginState = "ready"
	PluginStateFailed           PluginState = "failed"
	PluginStateApprovalRequired PluginState = "approvalRequired"
	PluginStateSkewRejected     PluginState = "skewRejected"
)

// RotationState tracks paired-role database credential rotation in CR status.
// +kubebuilder:validation:Enum=idle;overlapping;converged
type RotationState string

const (
	RotationStateIdle        RotationState = "idle"
	RotationStateOverlapping RotationState = "overlapping"
	RotationStateConverged   RotationState = "converged"
)

// CutoverPhase tracks live Mode 1 -> Mode 2/4 placement cutover and rollback (§4.2).
// +kubebuilder:validation:Enum=idle;predeploying;active;rolling_back
type CutoverPhase string

const (
	CutoverPhaseIdle         CutoverPhase = "idle"
	CutoverPhasePredeploying CutoverPhase = "predeploying"
	CutoverPhaseActive       CutoverPhase = "active"
	CutoverPhaseRollingBack  CutoverPhase = "rolling_back"
)

// PluginCutoverSpec configures zero-downtime live Mode 1 -> Mode 2/4 cutover and rollback (§4.2).
type PluginCutoverSpec struct {
	// Enabled pre-deploys remote pods while keeping registry placement at inProcess
	// (with skipDeactivateOnPlacementMigration=true) until remote pods report Ready.
	// +optional
	Enabled bool `json:"enabled,omitempty"`
	// Rollback flips registry placement back to inProcess before draining remote pods.
	// +optional
	Rollback bool `json:"rollback,omitempty"`
}

// PluginCutoverStatus records the live cutover phase and effective registry placement.
type PluginCutoverStatus struct {
	Phase                              CutoverPhase    `json:"phase,omitempty"`
	ActivePlacement                    PluginPlacement `json:"activePlacement,omitempty"`
	SkipDeactivateOnPlacementMigration bool            `json:"skipDeactivateOnPlacementMigration,omitempty"`
}

const (
	// AnnotationServerSHA is set on the parent Mattermost CR to declare the Core
	// server git SHA for Mode 2 plugin-runner version-skew verification.
	AnnotationServerSHA = "mattermost.com/server-sha"

	// AnnotationBridgeSchemaVersion is set on the parent Mattermost CR to declare
	// the expected Mode 2 bridge schema version.
	AnnotationBridgeSchemaVersion = "mattermost.com/bridge-schema-version"

	// LabelManagedBy identifies the authoritative owner of a MattermostPlugin CR.
	LabelManagedBy = "mattermost.com/managed-by"
	// ManagedByConsole marks a MattermostPlugin CR synced from Core's System Console.
	ManagedByConsole = "console"
	// ManagedByGitOps marks a MattermostPlugin CR managed via GitOps or manual apply.
	ManagedByGitOps = "gitops"

	// DefaultLoaderImage is the default initContainer image used to fetch and unpack
	// System Console .tar.gz plugin bundles over mTLS.
	DefaultLoaderImage = "mattermost/plugin-v2-loader:latest"

	// DefaultRunnerImage is the default main container image used to supervise unmodified
	// v1 plugin bundles when runtime is runner.
	DefaultRunnerImage = "mattermost/plugin-runner:latest"
)

// PluginBundleSource configures a System Console .tar.gz plugin bundle fetched over mTLS
// by the plugin-v2-loader initContainer as an alternative to a pre-baked OCI image.
type PluginBundleSource struct {
	// BundleURL is the Core mTLS URL serving the .tar.gz plugin bundle.
	// +kubebuilder:validation:MinLength=1
	BundleURL string `json:"bundleURL"`
	// BundleSHA256 is the expected 64-character lowercase hex SHA-256 digest of the bundle.
	// +kubebuilder:validation:Pattern=`^[a-f0-9]{64}$`
	BundleSHA256 string `json:"bundleSHA256"`
	// LoaderImage optionally overrides the default plugin-v2-loader initContainer image.
	// +optional
	LoaderImage string `json:"loaderImage,omitempty"`
	// RunnerImage optionally overrides the default plugin-runner main container image
	// when runtime is v1-runner.
	// +optional
	RunnerImage string `json:"runnerImage,omitempty"`
}

// PluginStaticFilter defines CR-level static hook filter predicates (e.g. Mode 2 github).
type PluginStaticFilter struct {
	// MessageContains matches posts whose message contains any of the listed substrings.
	// +optional
	MessageContains []string `json:"messageContains,omitempty"`
	// ChannelTypes restricts hook dispatch to specific channel types (O, P, D, G).
	// +optional
	ChannelTypes []string `json:"channelTypes,omitempty"`
	// PostTypes restricts hook dispatch to specific post types.
	// +optional
	PostTypes []string `json:"postTypes,omitempty"`
}

// PluginProvisionerSpec configures the Mode 4 Operator Provisioner Job.
type PluginProvisionerSpec struct {
	// Image is the container image used for the short-lived DB provisioner Job.
	// +optional
	Image string `json:"image,omitempty"`
	// CoreDBSecretName references the installation's scoped DB Secret used to call mm_provision.
	// +optional
	CoreDBSecretName string `json:"coreDBSecretName,omitempty"`
	// ServiceAccountName optionally overrides the Provisioner Job ServiceAccount.
	// +optional
	ServiceAccountName string `json:"serviceAccountName,omitempty"`
}

// PluginCredentialHelperSpec configures the standalone IAM/Entra token sidecar (§3.2).
type PluginCredentialHelperSpec struct {
	// Provider selects the cloud token provider ("aws-iam", "gcp-iam", or "azure-entra").
	// +kubebuilder:validation:Enum=aws-iam;gcp-iam;azure-entra
	Provider string `json:"provider"`
	// Image is the standalone credential-helper container image.
	// +kubebuilder:validation:MinLength=1
	Image string `json:"image"`
	// RefreshIntervalSeconds overrides the token refresh cadence (default 600s for 15m RDS tokens).
	// +optional
	RefreshIntervalSeconds int32 `json:"refreshIntervalSeconds,omitempty"`
}

// PluginDatabaseSpec configures database access and provisioning for a plugin.
type PluginDatabaseSpec struct {
	// Access selects direct database access: "own_tables" (runtime native only), "all_tables"
	// (everything Core's database role can do), or empty for no database credentials.
	// The provisioner can grant all_tables only if Core connects to PostgreSQL with a role that
	// is neither a superuser nor the master user of a managed database such as Amazon RDS.
	// +optional
	Access PluginDatabaseAccess `json:"access,omitempty"`

	// LegacySharedOptIn explicitly opts a Mode 2 plugin-runner into Core's shared DB, like access all_tables.
	// Disabled by default (Mode 2 pilots receive zero DB credentials).
	// +optional
	LegacySharedOptIn bool `json:"legacySharedOptIn,omitempty"`

	// ExistingSecret references a DBA/Vault/CNPG pre-provisioned Secret containing primary.dsn.
	// +optional
	ExistingSecret string `json:"existingSecret,omitempty"`

	// ExternalDsnSecret references an external Postgres DSN Secret (legal only for pure own_tables).
	// +optional
	ExternalDsnSecret string `json:"externalDsnSecret,omitempty"`

	// PoolerMode selects SDK pooler-safe mode ("direct" or "transaction").
	// +kubebuilder:default=direct
	// +optional
	PoolerMode PluginPoolerMode `json:"poolerMode,omitempty"`

	// MaxOpenConns is the aggregate connection budget across all replicas.
	// Budgets exceeding MaxConnCeiling (default 32; DEC-9) are rejected explicitly, never clamped.
	// +optional
	MaxOpenConns int32 `json:"maxOpenConns,omitempty"`

	// MaxConnCeiling optionally overrides the default connection ceiling (32; DEC-9).
	// +optional
	MaxConnCeiling int32 `json:"maxConnCeiling,omitempty"`

	// ReplicaDsnEnabled exposes MM_PLUGIN_DB_REPLICA_DSN_FILE=/var/run/secrets/mattermost/db/replica.dsn.
	// +optional
	ReplicaDsnEnabled bool `json:"replicaDsnEnabled,omitempty"`

	// SessionDsnEnabled exposes MM_PLUGIN_DB_SESSION_DSN_FILE=/var/run/secrets/mattermost/db/session.dsn.
	// +optional
	SessionDsnEnabled bool `json:"sessionDsnEnabled,omitempty"`

	// RotationGeneration triggers a paired-role credential rotation when incremented above status.database.dsnGeneration.
	// +optional
	RotationGeneration int64 `json:"rotationGeneration,omitempty"`

	// RotationAbort aborts an in-progress overlapping rotation back to idle and disables the inactive slot.
	// +optional
	RotationAbort bool `json:"rotationAbort,omitempty"`

	// RotationEmergency bypasses the convergence grace wait during an emergency credential revocation.
	// +optional
	RotationEmergency bool `json:"rotationEmergency,omitempty"`

	// CredentialHelper configures an optional IAM/Entra sidecar writing primary.dsn to an in-memory volume.
	// +optional
	CredentialHelper *PluginCredentialHelperSpec `json:"credentialHelper,omitempty"`

	// Provisioner configures the Operator-managed Provisioner Job for Mode 4 dynamic DB provisioning.
	// +optional
	Provisioner *PluginProvisionerSpec `json:"provisioner,omitempty"`
}

// PluginEgressSpec configures allow-only egress rules for Operator-generated NetworkPolicy.
type PluginEgressSpec struct {
	// AdditionalCIDRs lists external CIDRs the plugin is allowed to reach (always excluding Core PG/Valkey).
	// +optional
	AdditionalCIDRs []string `json:"additionalCIDRs,omitempty"`

	// AdditionalHosts lists external hostnames declared for FQDN-capable CNIs and config validation.
	// +optional
	AdditionalHosts []string `json:"additionalHosts,omitempty"`

	// FQDNEngine selects optional FQDN policy emission ("none" or "cilium") for AdditionalHosts.
	// +kubebuilder:validation:Enum=none;cilium
	// +kubebuilder:default=none
	// +optional
	FQDNEngine string `json:"fqdnEngine,omitempty"`

	// BlockPrivateDefault blocks RFC1918/link-local CIDRs by default when true.
	// +optional
	BlockPrivateDefault *bool `json:"blockPrivateDefault,omitempty"`

	// CorePostgresCIDRs lists Core's Postgres CIDRs explicitly excluded via ipBlock.except.
	// +optional
	CorePostgresCIDRs []string `json:"corePostgresCIDRs,omitempty"`

	// CoreValkeyCIDRs lists Core's Valkey/Redis CIDRs explicitly excluded via ipBlock.except.
	// +optional
	CoreValkeyCIDRs []string `json:"coreValkeyCIDRs,omitempty"`

	// DatabaseCIDRs lists the plugin's own DB endpoint CIDRs (permitted only when the plugin has database access).
	// +optional
	DatabaseCIDRs []string `json:"databaseCIDRs,omitempty"`

	// DatabasePort overrides the plugin DB port (defaults to 5432).
	// +kubebuilder:default=5432
	// +optional
	DatabasePort int32 `json:"databasePort,omitempty"`

	// CoreGatewayPort overrides the Core Connect API Gateway port (defaults to 8444).
	// +kubebuilder:default=8444
	// +optional
	CoreGatewayPort int32 `json:"coreGatewayPort,omitempty"`
}

// PluginNetworkPolicySelfTestSpec configures an optional egress self-test Job verifying CNI enforcement (§1 Mode 4).
type PluginNetworkPolicySelfTestSpec struct {
	// Enabled spawns a short-lived self-test Job carrying the plugin's pod labels.
	// +optional
	Enabled bool `json:"enabled,omitempty"`
	// Image is the probe container image used for the self-test Job.
	// +optional
	Image string `json:"image,omitempty"`
	// BlockedTargets lists host:port endpoints (e.g. Core PG :5432, Valkey :6379) that MUST fail to connect.
	// +optional
	BlockedTargets []string `json:"blockedTargets,omitempty"`
}

// PluginNetworkPolicySpec configures Layer 3 NetworkPolicy enforcement.
type PluginNetworkPolicySpec struct {
	// ExistingPolicy names a customer-supplied NetworkPolicy; when set, the Operator does not generate one.
	// +optional
	ExistingPolicy string `json:"existingPolicy,omitempty"`

	// CustomPolicy supplies a complete NetworkPolicySpec rendered by the Operator in place of the default policy.
	// +optional
	CustomPolicy *networkingv1.NetworkPolicySpec `json:"customPolicy,omitempty"`

	// Egress configures allow-only egress rules for the Operator-generated default-deny NetworkPolicy.
	// +optional
	Egress *PluginEgressSpec `json:"egress,omitempty"`

	// SelfTest configures an optional CNI egress self-test Job.
	// +optional
	SelfTest *PluginNetworkPolicySelfTestSpec `json:"selfTest,omitempty"`
}

// PluginAutoscalingSpec configures an Operator-managed autoscaling/v2 HorizontalPodAutoscaler.
// Scale-to-zero (minReplicas: 0) is forbidden in v2.0.
type PluginAutoscalingSpec struct {
	// Enabled toggles Operator-managed HPA creation.
	// +optional
	Enabled bool `json:"enabled,omitempty"`
	// MinReplicas is the lower scaling bound (minimum 1; scale-to-zero forbidden).
	// +kubebuilder:validation:Minimum=1
	// +optional
	MinReplicas *int32 `json:"minReplicas,omitempty"`
	// MaxReplicas is the upper scaling bound (also used for MM_PLUGIN_POOL_DIVISOR and DB budget preflight).
	// +kubebuilder:validation:Minimum=1
	MaxReplicas int32 `json:"maxReplicas"`
	// TargetCPUUtilizationPercentage sets the default CPU target when CustomMetrics is empty (defaults to 75).
	// +optional
	TargetCPUUtilizationPercentage *int32 `json:"targetCPUUtilizationPercentage,omitempty"`
	// CustomMetrics optionally overrides HPA metrics (e.g. SDK v2 mm_plugin_inflight_hooks, mm_plugin_event_lag).
	// +optional
	CustomMetrics []autoscalingv2.MetricSpec `json:"customMetrics,omitempty"`
}

// PluginOnInstallSpec configures the cluster-once OnInstall Job (expand-and-contract migrations + webapp assets).
type PluginOnInstallSpec struct {
	// Enabled runs a cluster-once OnInstall Job before rolling the Deployment.
	// +optional
	Enabled bool `json:"enabled,omitempty"`
	// Command optionally overrides the container command for the OnInstall Job.
	// +optional
	Command []string `json:"command,omitempty"`
	// Revision optionally forces a new OnInstall Job run when bumped. A new image or bundle always runs it.
	// +optional
	Revision string `json:"revision,omitempty"`
}

// CertManagerIssuerRef references a namespaced cert-manager Issuer (never a shared ClusterIssuer).
type CertManagerIssuerRef struct {
	Name string `json:"name"`
	// +kubebuilder:default=Issuer
	// +optional
	Kind string `json:"kind,omitempty"`
	// +kubebuilder:default=cert-manager.io
	// +optional
	Group string `json:"group,omitempty"`
}

// PluginTLSSpec configures mTLS certificate issuance and rotation.
type PluginTLSSpec struct {
	// Mode selects operator-ca (default airgap ECDSA P-256 CA), cert-manager, or existing-secret.
	// +kubebuilder:default=operator-ca
	// +optional
	Mode PluginTLSMode `json:"mode,omitempty"`

	// ExistingSecret references a pre-created TLS Secret when Mode is "existing-secret".
	// +optional
	ExistingSecret string `json:"existingSecret,omitempty"`

	// CertManagerIssuerRef references a dedicated namespaced Issuer when Mode is "cert-manager".
	// +optional
	CertManagerIssuerRef *CertManagerIssuerRef `json:"certManagerIssuerRef,omitempty"`

	// RotateBeforeDays triggers automatic leaf renewal when remaining validity falls below this threshold.
	// Defaults to 30 days (renewing 90-day leaves at day 60).
	// +kubebuilder:default=30
	// +optional
	RotateBeforeDays int32 `json:"rotateBeforeDays,omitempty"`
}

// PluginProxySpec configures deployment-time cooperative proxy environment variables.
type PluginProxySpec struct {
	// +optional
	HTTPProxy string `json:"httpProxy,omitempty"`
	// +optional
	HTTPSProxy string `json:"httpsProxy,omitempty"`
	// +optional
	NoProxy string `json:"noProxy,omitempty"`
}

// MattermostPluginSpec defines the desired state of a MattermostPlugin.
type MattermostPluginSpec struct {
	// PluginID is the canonical Mattermost plugin identifier (e.g. "github", "com.mattermost.weave").
	// +kubebuilder:validation:MinLength=1
	PluginID string `json:"pluginID"`

	// Version is the semantic plugin version injected via MM_PLUGIN_VERSION for Mode 4 RegisterReplica.
	// +optional
	Version string `json:"version,omitempty"`

	// MattermostRef references the parent Mattermost installation in the same namespace.
	MattermostRef corev1.LocalObjectReference `json:"mattermostRef"`

	// Placement selects per-plugin placement ("remote" or "inProcess").
	// +kubebuilder:default=remote
	// +optional
	Placement PluginPlacement `json:"placement,omitempty"`

	// Runtime selects "runner" (Mode 2 v1 bridge) or "native" (Mode 4 standalone pod).
	// +kubebuilder:default=runner
	// +optional
	Runtime PluginRuntime `json:"runtime,omitempty"`

	// Image is the container image for the plugin or plugin-runner pod.
	// Mode 4 (runtime: native) requires digest-pinned @sha256: references unless allowUnpinnedImage is true.
	// Optional when spec.bundle is configured for System Console .tar.gz installs.
	// +optional
	Image string `json:"image,omitempty"`

	// Bundle configures a System Console .tar.gz plugin bundle fetched over mTLS
	// by the plugin-v2-loader initContainer as an alternative to spec.image.
	// +optional
	Bundle *PluginBundleSource `json:"bundle,omitempty"`

	// AllowUnpinnedImage opts out of Mode 4 @sha256: digest pinning for local/dev testing only.
	// +optional
	AllowUnpinnedImage bool `json:"allowUnpinnedImage,omitempty"`

	// ImagePullPolicy overrides the container image pull policy.
	// +optional
	ImagePullPolicy corev1.PullPolicy `json:"imagePullPolicy,omitempty"`

	// ImagePullSecrets lists image pull secrets attached to the plugin pod.
	// +optional
	ImagePullSecrets []corev1.LocalObjectReference `json:"imagePullSecrets,omitempty"`

	// ServerVersionSHA declares the Core server git SHA this Mode 2 plugin-runner was built against.
	// If the parent Mattermost CR declares a different SHA, the Operator rejects the rollout and keeps old replicas serving.
	// +optional
	ServerVersionSHA string `json:"serverVersionSHA,omitempty"`

	// BridgeSchemaVersion declares the Mode 2 bridge schema version for compatibility checks.
	// +optional
	BridgeSchemaVersion string `json:"bridgeSchemaVersion,omitempty"`

	// Replicas is the desired pod count. Scale-to-zero (0) is forbidden in v2.0.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:default=1
	// +optional
	Replicas *int32 `json:"replicas,omitempty"`

	// MaxReplicas bounds autoscaling and sets MM_PLUGIN_POOL_DIVISOR. Defaults to Replicas.
	// +kubebuilder:validation:Minimum=1
	// +optional
	MaxReplicas *int32 `json:"maxReplicas,omitempty"`

	// Autoscaling configures an Operator-managed autoscaling/v2 HorizontalPodAutoscaler.
	// +optional
	Autoscaling *PluginAutoscalingSpec `json:"autoscaling,omitempty"`

	// Hooks lists the hooks that the plugin's manifest declares. Mattermost calls only these hooks,
	// and they are part of the permissions hash.
	// +optional
	Hooks []string `json:"hooks,omitempty"`

	// OnInstall configures a cluster-once OnInstall Job executed before rolling the Deployment (§4.2).
	// +optional
	OnInstall *PluginOnInstallSpec `json:"onInstall,omitempty"`

	// HasClosedGuard marks that this plugin registers fail-closed hooks (requires replicas >= 2 in Mode 4; §4.2).
	// +optional
	HasClosedGuard bool `json:"hasClosedGuard,omitempty"`

	// Cutover orchestrates zero-downtime live Mode 1 -> Mode 2/4 cutover and rollback (§4.2).
	// +optional
	Cutover *PluginCutoverSpec `json:"cutover,omitempty"`

	// Resources specifies CPU/memory requests and limits for the plugin container.
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`

	// ConfigSource declares whether plugin configuration is owned by GitOps CR or System Console.
	// +kubebuilder:default=cr
	// +optional
	ConfigSource PluginConfigSource `json:"configSource,omitempty"`

	// PermissionsSHA256 is the approved manifest permissions hash for GitOps consent enforcement.
	// +optional
	PermissionsSHA256 string `json:"permissionsSha256,omitempty"`

	// AcknowledgedCapabilities lists explicitly acknowledged Elevated/Privileged capabilities.
	// +optional
	AcknowledgedCapabilities []string `json:"acknowledgedCapabilities,omitempty"`

	// PrivilegedApproved explicitly approves a plugin in Core's Privileged risk tier. That is every
	// plugin with runtime runner, database access all_tables, or a Privileged API scope.
	// Must be true before the Operator deploys pods.
	// +optional
	PrivilegedApproved bool `json:"privilegedApproved,omitempty"`

	// StaticFilters declares CR-level static hook filters (e.g. MessageWillBePosted message_contains).
	// +optional
	StaticFilters map[string]PluginStaticFilter `json:"staticFilters,omitempty"`

	// Database configures database access, opt-out secrets, and provisioning.
	// +optional
	Database PluginDatabaseSpec `json:"database,omitempty"`

	// NetworkPolicy configures Layer 3 allow-only ingress/egress enforcement.
	// +optional
	NetworkPolicy PluginNetworkPolicySpec `json:"networkPolicy,omitempty"`

	// TLS configures mTLS certificate issuance and rotation.
	// +optional
	TLS PluginTLSSpec `json:"tls,omitempty"`

	// Proxy configures deployment-time HTTP_PROXY/HTTPS_PROXY/NO_PROXY env vars.
	// +optional
	Proxy *PluginProxySpec `json:"proxy,omitempty"`

	// SecretRefs mounts external Secrets at /var/run/secrets/mattermost/plugin-secrets (0400).
	// +optional
	SecretRefs []corev1.LocalObjectReference `json:"secretRefs,omitempty"`

	// Env appends additional non-reserved environment variables to the plugin container.
	// +optional
	Env []corev1.EnvVar `json:"env,omitempty"`
}

// PluginTLSStatus reports mTLS certificate lifecycle status.
type PluginTLSStatus struct {
	// ActiveCAGeneration is the generation counter of the active internal CA.
	ActiveCAGeneration int64 `json:"activeCAGeneration,omitempty"`
	// LeafNotAfter is the expiry timestamp of the active plugin leaf certificate.
	LeafNotAfter *metav1.Time `json:"leafNotAfter,omitempty"`
	// DualRootActive is true while both the old and new CA roots are present in the trust bundle.
	DualRootActive bool `json:"dualRootActive,omitempty"`
	// SecretName is the name of the TLS Secret mounted by the plugin pod.
	SecretName string `json:"secretName,omitempty"`
}

// PluginDatabaseStatus tracks DB provisioning and paired-role rotation state owned by CR status.
type PluginDatabaseStatus struct {
	// RotationState is the paired-role rotation state machine ("idle", "overlapping", "converged").
	RotationState RotationState `json:"rotationState,omitempty"`
	// ActiveSlot is the currently active paired login slot ("a" or "b").
	ActiveSlot string `json:"activeSlot,omitempty"`
	// InactiveSlot is the target slot being prepared during an overlapping rotation.
	InactiveSlot string `json:"inactiveSlot,omitempty"`
	// DSNGeneration is incremented on each completed credential rotation.
	DSNGeneration int64 `json:"dsnGeneration,omitempty"`
	// RotationStartedAt records when the current overlapping rotation began (20m grace window).
	// +optional
	RotationStartedAt *metav1.Time `json:"rotationStartedAt,omitempty"`
	// SecretName is the active DB Secret mounted by the plugin pod (empty without database access).
	SecretName string `json:"secretName,omitempty"`
	// ProvisionedFor is the runtime and database access that the plugin's roles were last
	// provisioned for, such as "native/own_tables". Empty while provisioning is pending.
	ProvisionedFor string `json:"provisionedFor,omitempty"`
	// ProvisionerJobName is the most recent Provisioner Job created for this plugin.
	ProvisionerJobName string `json:"provisionerJobName,omitempty"`
	// DisableJobName is the most recent disable-old-slot Provisioner Job created during rotation cleanup.
	DisableJobName string `json:"disableJobName,omitempty"`
	// IsolationLevel records the expected/measured DB isolation level ("isolated", "shared", "external-unverified").
	IsolationLevel string `json:"isolationLevel,omitempty"`
}

// MattermostPluginStatus defines the observed state of a MattermostPlugin.
type MattermostPluginStatus struct {
	// State is the high-level reconciliation state.
	State PluginState `json:"state,omitempty"`
	// ObservedGeneration is the most recent spec.generation observed by the controller.
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// DNSSlug is the deterministic <= 33-char Kubernetes DNS slug derived from pluginID.
	DNSSlug string `json:"dnsSlug,omitempty"`
	// PGSlug is the deterministic <= 20-byte PostgreSQL slug derived from pluginID.
	PGSlug string `json:"pgSlug,omitempty"`
	// ServiceName is the headless Service name (mm-plugin-<dns_slug>).
	ServiceName string `json:"serviceName,omitempty"`
	// SAN is the plugin mTLS DNS Subject Alternative Name (mm-plugin-<dns_slug>.<ns>.svc).
	SAN string `json:"san,omitempty"`
	// Replicas is the total number of non-terminated pods targeted by the Deployment.
	Replicas int32 `json:"replicas,omitempty"`
	// ReadyReplicas is the number of ready plugin pods.
	ReadyReplicas int32 `json:"readyReplicas,omitempty"`
	// TLS reports certificate and CA rollover status.
	// +optional
	TLS *PluginTLSStatus `json:"tls,omitempty"`
	// Database reports DB provisioning and rotation status.
	// +optional
	Database *PluginDatabaseStatus `json:"database,omitempty"`
	// OnInstallJobName records the most recent cluster-once OnInstall Job name.
	// +optional
	OnInstallJobName string `json:"onInstallJobName,omitempty"`
	// OnInstallCompletedJobName is the last OnInstall Job that succeeded. Its name identifies the
	// installed image or bundle and spec.onInstall.revision, so OnInstall runs once for each.
	// +optional
	OnInstallCompletedJobName string `json:"onInstallCompletedJobName,omitempty"`
	// SelfTestJobName records the most recent NetworkPolicy egress self-test Job name.
	// +optional
	SelfTestJobName string `json:"selfTestJobName,omitempty"`
	// Cutover tracks the live Mode 1 -> Mode 2/4 cutover/rollback state machine.
	// +optional
	Cutover *PluginCutoverStatus `json:"cutover,omitempty"`
	// Conditions represent the latest available observations of the plugin's state.
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=mmplugin
// +kubebuilder:printcolumn:name="PluginID",type="string",JSONPath=".spec.pluginID"
// +kubebuilder:printcolumn:name="Runtime",type="string",JSONPath=".spec.runtime"
// +kubebuilder:printcolumn:name="State",type="string",JSONPath=".status.state"
// +kubebuilder:printcolumn:name="Ready",type="integer",JSONPath=".status.readyReplicas"
// +kubebuilder:printcolumn:name="Replicas",type="integer",JSONPath=".status.replicas"
// +kubebuilder:printcolumn:name="Age",type="date",JSONPath=".metadata.creationTimestamp"

// MattermostPlugin is the Schema for the mattermostplugins API.
type MattermostPlugin struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   MattermostPluginSpec   `json:"spec,omitempty"`
	Status MattermostPluginStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// MattermostPluginList contains a list of MattermostPlugin.
type MattermostPluginList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []MattermostPlugin `json:"items"`
}

func init() {
	SchemeBuilder.Register(&MattermostPlugin{}, &MattermostPluginList{})
}

// IsConsoleManaged reports whether the plugin was installed from the System Console.
func (p *MattermostPlugin) IsConsoleManaged() bool {
	return p.Labels[LabelManagedBy] == ManagedByConsole
}

// EffectiveReplicas returns the desired replica count, defaulting to 1.
func (p *MattermostPlugin) EffectiveReplicas() int32 {
	if p.Spec.Replicas == nil || *p.Spec.Replicas < 1 {
		return 1
	}
	return *p.Spec.Replicas
}

// EffectiveMaxReplicas returns the upper scaling bound from Autoscaling.MaxReplicas or MaxReplicas.
func (p *MattermostPlugin) EffectiveMaxReplicas() int32 {
	rep := p.EffectiveReplicas()
	if p.Spec.Autoscaling != nil && p.Spec.Autoscaling.Enabled && p.Spec.Autoscaling.MaxReplicas >= rep {
		return p.Spec.Autoscaling.MaxReplicas
	}
	if p.Spec.MaxReplicas == nil || *p.Spec.MaxReplicas < rep {
		return rep
	}
	return *p.Spec.MaxReplicas
}

// EffectivePlacement returns the placement, defaulting to remote.
func (p *MattermostPlugin) EffectivePlacement() PluginPlacement {
	if p.Spec.Placement == "" {
		return PluginPlacementRemote
	}
	return p.Spec.Placement
}

// EffectiveRuntime returns the runtime, defaulting to runner.
func (p *MattermostPlugin) EffectiveRuntime() PluginRuntime {
	if p.Spec.Runtime == "" {
		return PluginRuntimeRunner
	}
	return p.Spec.Runtime
}

// DatabaseAccess returns the plugin's database access. As in Core, legacySharedOptIn gives a
// Mode 2 plugin all_tables.
func (p *MattermostPlugin) DatabaseAccess() PluginDatabaseAccess {
	if p.Spec.Database.Access == "" && p.Spec.Database.LegacySharedOptIn && p.EffectiveRuntime() == PluginRuntimeRunner {
		return PluginDatabaseAccessAllTables
	}
	return p.Spec.Database.Access
}

// RequiresDatabase returns true if the plugin receives database credentials and :5432 egress.
func (p *MattermostPlugin) RequiresDatabase() bool {
	return p.DatabaseAccess() != ""
}
