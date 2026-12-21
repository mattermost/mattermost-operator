// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

const (
	// RegistryYAMLKey is the ConfigMap data key read by Core's PluginRegistry.
	RegistryYAMLKey = "registry.yaml"
	// AnnotationAPIScopes declares comma-separated (or JSON array) Core Gateway API scopes
	// granted to a MattermostPlugin in registry.yaml.
	AnnotationAPIScopes = "installation.mattermost.com/api-scopes"
)

// RegistryStaticFilter matches Core's snake_case StaticFilter schema in registry.yaml.
type RegistryStaticFilter struct {
	ChannelIDs      []string `json:"channel_ids,omitempty"`
	TeamIDs         []string `json:"team_ids,omitempty"`
	ChannelTypes    []string `json:"channel_types,omitempty"`
	PostTypes       []string `json:"post_types,omitempty"`
	MessageContains []string `json:"message_contains,omitempty"`
}

// RegistryEntry matches Core's registry.PluginEntry YAML schema so Operator-rendered
// registry.yaml ConfigMaps unmarshal losslessly into Core's StaticYAMLRegistry.
type RegistryEntry struct {
	PluginID                           string                          `json:"plugin_id"`
	Placement                          mmv2alpha1.PluginPlacement      `json:"placement"`
	Runtime                            mmv2alpha1.PluginRuntime        `json:"runtime,omitempty"`
	ProtocolVersion                    int                             `json:"protocol_version,omitempty"`
	Namespace                          string                          `json:"namespace,omitempty"`
	ServiceName                        string                          `json:"service_name,omitempty"`
	Port                               int32                           `json:"port,omitempty"`
	Endpoints                          []string                        `json:"endpoints,omitempty"`
	BridgeSchemaVersion                string                          `json:"bridge_schema_version,omitempty"`
	StaticFilters                      map[string]RegistryStaticFilter `json:"static_filters,omitempty"`
	ConsentApproved                    bool                            `json:"consent_approved,omitempty"`
	LegacySharedDBOptIn                bool                            `json:"legacy_shared_db_opt_in,omitempty"`
	Privileged                         bool                            `json:"privileged,omitempty"`
	PrivilegedApproved                 bool                            `json:"privileged_approved,omitempty"`
	ManagedBy                          string                          `json:"managed_by,omitempty"`
	DatabaseTier                       string                          `json:"database_tier,omitempty"`
	PermissionsSHA256                  string                          `json:"permissions_sha256,omitempty"`
	Scopes                             []string                        `json:"scopes,omitempty"`
	AllowedFilestorePrefixes           []string                        `json:"allowed_filestore_prefixes,omitempty"`
	QPSLimit                           int                             `json:"qps_limit,omitempty"`
	Hooks                              []string                        `json:"hooks,omitempty"`
	DeclaredSecretKeys                 []string                        `json:"declared_secret_keys,omitempty"`
	SkipDeactivateOnPlacementMigration bool                            `json:"skip_deactivate_on_placement_migration,omitempty"`
}

// RegistryDocument is the top-level structure rendered into registry.yaml.
type RegistryDocument struct {
	SchemaVersion int             `json:"schema_version,omitempty"`
	Plugins       []RegistryEntry `json:"plugins"`
}

// BuildRegistryConfigMap renders the deterministic registry.yaml ConfigMap for all
// MattermostPlugin CRs belonging to the given Mattermost installation.
func BuildRegistryConfigMap(mm *mmv1beta.Mattermost, plugins []mmv2alpha1.MattermostPlugin) (*corev1.ConfigMap, error) {
	entries := make([]RegistryEntry, 0, len(plugins))
	for i := range plugins {
		p := &plugins[i]
		if p.DeletionTimestamp != nil {
			continue
		}
		placement := p.EffectivePlacement()
		skipDeactivate := false
		if p.Status.Cutover != nil && p.Status.Cutover.ActivePlacement != "" {
			placement = p.Status.Cutover.ActivePlacement
			skipDeactivate = p.Status.Cutover.SkipDeactivateOnPlacementMigration
		}
		runtime := p.EffectiveRuntime()
		protocolVersion := 1
		if runtime == mmv2alpha1.PluginRuntimeNative {
			protocolVersion = 2
		}
		managedBy := mmv2alpha1.ManagedByGitOps
		if p.Labels[mmv2alpha1.LabelManagedBy] == mmv2alpha1.ManagedByConsole {
			managedBy = mmv2alpha1.ManagedByConsole
		}
		var staticFilters map[string]RegistryStaticFilter
		if len(p.Spec.StaticFilters) > 0 {
			staticFilters = make(map[string]RegistryStaticFilter, len(p.Spec.StaticFilters))
			for hook, f := range p.Spec.StaticFilters {
				staticFilters[hook] = RegistryStaticFilter{
					ChannelTypes:    f.ChannelTypes,
					PostTypes:       f.PostTypes,
					MessageContains: f.MessageContains,
				}
			}
		}
		serviceName := fmt.Sprintf("%s.%s.svc", mmv2alpha1.ResourceName(p.Spec.PluginID), p.Namespace)
		var endpoints []string
		if placement == mmv2alpha1.PluginPlacementRemote {
			endpoints = []string{serviceName}
		}
		entries = append(entries, RegistryEntry{
			PluginID:                           p.Spec.PluginID,
			Placement:                          placement,
			Runtime:                            runtime,
			ProtocolVersion:                    protocolVersion,
			Namespace:                          p.Namespace,
			ServiceName:                        serviceName,
			Port:                               PortMTLS,
			Endpoints:                          endpoints,
			BridgeSchemaVersion:                p.Spec.BridgeSchemaVersion,
			StaticFilters:                      staticFilters,
			ConsentApproved:                    p.Status.State != mmv2alpha1.PluginStateApprovalRequired,
			LegacySharedDBOptIn:                p.Spec.Database.LegacySharedOptIn,
			Privileged:                         p.EffectiveDatabaseTier() == mmv2alpha1.PluginDatabaseTierPrivileged,
			PrivilegedApproved:                 p.Spec.PrivilegedApproved,
			ManagedBy:                          managedBy,
			DatabaseTier:                       string(p.EffectiveDatabaseTier()),
			PermissionsSHA256:                  p.Spec.PermissionsSHA256,
			Scopes:                             parseAPIScopes(p),
			SkipDeactivateOnPlacementMigration: skipDeactivate,
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].PluginID < entries[j].PluginID
	})

	doc := RegistryDocument{
		SchemaVersion: RegistrySchemaVersion,
		Plugins:       entries,
	}
	raw, err := yaml.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("marshal registry.yaml: %w", err)
	}

	labels := mmv1beta.MattermostResourceLabels(mm.Name)
	labels[LabelAppComponent] = "plugin-registry"
	labels[LabelAppManagedBy] = "mattermost-operator"

	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      mmv2alpha1.RegistryConfigMapName(mm.Name),
			Namespace: mm.Namespace,
			Labels:    labels,
		},
		Data: map[string]string{
			RegistryYAMLKey: string(raw),
		},
	}, nil
}

func parseAPIScopes(p *mmv2alpha1.MattermostPlugin) []string {
	raw := strings.TrimSpace(p.Annotations[AnnotationAPIScopes])

	var candidates []string
	if strings.HasPrefix(raw, "[") {
		var parsed []string
		if err := json.Unmarshal([]byte(raw), &parsed); err == nil {
			candidates = parsed
		}
	}
	if len(candidates) == 0 {
		candidates = strings.FieldsFunc(raw, func(r rune) bool {
			return r == ',' || r == '\n' || r == '\r' || r == ' ' || r == '\t'
		})
	}

	var out []string
	for _, c := range candidates {
		if c = strings.TrimSpace(c); c != "" {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
