// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package v2alpha1

import "time"

const (
	DefaultDesiredStateSyncInterval   = 30 * time.Second
	DefaultDesiredStateRequestTimeout = 10 * time.Second
)

// DesiredStateSyncerConfig configures the Operator's mTLS pull syncer for
// System Console-driven Mode 4 dynamic plugin installs (Option A).
type DesiredStateSyncerConfig struct {
	// AllowConsoleInstalls enables syncing MattermostPlugin CRs from Core's
	// desired-plugins endpoint. Defaults to true; set to false for locked-down
	// GitOps environments where only manually/GitOps-created CRs are reconciled.
	AllowConsoleInstalls bool `json:"allowConsoleInstalls"`

	// CoreDesiredStateURL is the Core :8444 mTLS URL serving GET /v2/operator/desired-plugins.
	// When empty, defaults to https://mm-core-gateway.<namespace>.svc:8444/v2/operator/desired-plugins.
	CoreDesiredStateURL string `json:"coreDesiredStateURL,omitempty"`

	// DefaultLoaderImage is the default plugin-v2-loader initContainer image used
	// when spec.bundle.loaderImage is not explicitly specified.
	DefaultLoaderImage string `json:"defaultLoaderImage,omitempty"`

	// DefaultRunnerImage is the default plugin-runner main container image used
	// for unmodified v1 plugins (runtime: v1-runner).
	DefaultRunnerImage string `json:"defaultRunnerImage,omitempty"`

	// MaxReplicasCap clamps Console-requested replicas and maxReplicas when > 0.
	MaxReplicasCap int32 `json:"maxReplicasCap,omitempty"`

	// AllowedImageRegistries restricts OCI image registries for Console-synced plugins.
	// When empty, all registries are allowed.
	AllowedImageRegistries []string `json:"allowedImageRegistries,omitempty"`

	// SyncInterval controls how frequently the syncer polls Core (defaults to 30s).
	SyncInterval time.Duration `json:"syncInterval,omitempty"`

	// RequestTimeout controls the HTTP request timeout when calling Core (defaults to 10s).
	RequestTimeout time.Duration `json:"requestTimeout,omitempty"`
}

// DefaultDesiredStateSyncerConfig returns the default syncer configuration with
// Console installs enabled.
func DefaultDesiredStateSyncerConfig() DesiredStateSyncerConfig {
	return DesiredStateSyncerConfig{
		AllowConsoleInstalls: true,
		DefaultLoaderImage:   DefaultLoaderImage,
		DefaultRunnerImage:   DefaultRunnerImage,
		SyncInterval:         DefaultDesiredStateSyncInterval,
		RequestTimeout:       DefaultDesiredStateRequestTimeout,
	}
}
