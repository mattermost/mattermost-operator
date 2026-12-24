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
	PluginID                 string                          `json:"plugin_id"`
	Placement                mmv2alpha1.PluginPlacement      `json:"placement"`
	Runtime                  mmv2alpha1.PluginRuntime        `json:"runtime,omitempty"`
	ProtocolVersion          int                             `json:"protocol_version,omitempty"`
	Namespace                string                          `json:"namespace,omitempty"`
	ServiceName              string                          `json:"service_name,omitempty"`
	Port                     int32                           `json:"port,omitempty"`
	Endpoints                []string                        `json:"endpoints,omitempty"`
	StaticFilters            map[string]RegistryStaticFilter `json:"static_filters,omitempty"`
	ConsentApproved          bool                            `json:"consent_approved,omitempty"`
	Privileged               bool                            `json:"privileged,omitempty"`
	PrivilegedApproved       bool                            `json:"privileged_approved,omitempty"`
	ManagedBy                string                          `json:"managed_by,omitempty"`
	DatabaseAccess           string                          `json:"database_access,omitempty"`
	PermissionsSHA256        string                          `json:"permissions_sha256,omitempty"`
	Scopes                   []string                        `json:"scopes,omitempty"`
	AllowedFilestorePrefixes []string                        `json:"allowed_filestore_prefixes,omitempty"`
	DeclaredCommandTriggers  []string                        `json:"declared_command_triggers,omitempty"`
	QPSLimit                 int                             `json:"qps_limit,omitempty"`
	Hooks                    []string                        `json:"hooks,omitempty"`
	HookFailPolicies         map[string]string               `json:"hook_fail_policies,omitempty"`
	DeclaredSecretKeys       []string                        `json:"declared_secret_keys,omitempty"`
	EgressHosts              []string                        `json:"egress_hosts,omitempty"`
	CoreMetrics              bool                            `json:"core_metrics,omitempty"`
	MaxReplicas              int                             `json:"max_replicas,omitempty"`
}

// ValidateRegistryEntry reports whether a MattermostPlugin CR would produce a registry.yaml
// entry that Core accepts. Core refuses the entire registry file if any single entry is invalid.
func ValidateRegistryEntry(p *mmv2alpha1.MattermostPlugin) error {
	if strings.TrimSpace(p.Spec.PluginID) == "" {
		return fmt.Errorf("plugin_id is empty")
	}
	placement := p.EffectivePlacement()
	if placement != mmv2alpha1.PluginPlacementRemote && placement != mmv2alpha1.PluginPlacementInProcess {
		return fmt.Errorf("unsupported placement %q", placement)
	}
	runtime := p.EffectiveRuntime()
	if placement == mmv2alpha1.PluginPlacementRemote && runtime != mmv2alpha1.PluginRuntimeRunner && runtime != mmv2alpha1.PluginRuntimeNative {
		return fmt.Errorf("unsupported remote runtime %q", runtime)
	}
	if p.Spec.Database.Access != "" && p.Spec.Database.Access != mmv2alpha1.PluginDatabaseAccessAllTables {
		return fmt.Errorf("unsupported database_access %q", p.Spec.Database.Access)
	}
	if hash := strings.TrimSpace(p.Spec.PermissionsSHA256); hash != "" && !sha256HexRe.MatchString(hash) {
		return fmt.Errorf("invalid permissions_sha256 %q", hash)
	}
	for hook, policy := range p.Spec.HookFailPolicies {
		if hook != "OnSAMLLogin" && hook != "ConfigurationWillBeSaved" {
			return fmt.Errorf("hook_fail_policies does not apply to hook %q", hook)
		}
		if policy != "fail_closed" && policy != "fail_open" {
			return fmt.Errorf("invalid hook_fail_policies value %q for hook %q", policy, hook)
		}
	}
	for _, host := range sortedUnique(p.Spec.EgressHosts) {
		if !validEgressHost(host) {
			return fmt.Errorf("invalid egress_hosts value %q: use a lowercase public host name with a dot, \"*.\" and such a name, or \"*\"", host)
		}
	}
	if p.Spec.QPSLimit < 0 {
		return fmt.Errorf("negative qps_limit %d", p.Spec.QPSLimit)
	}
	return nil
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
		if p.DeletionTimestamp != nil || p.Spec.Disabled {
			continue
		}
		if err := ValidateRegistryEntry(p); err != nil {
			continue
		}
		placement := p.EffectivePlacement()
		databaseAccess := p.Spec.Database.Access
		if p.RequiresDatabase() {
			databaseAccess = mmv2alpha1.PluginDatabaseAccessAllTables
		}
		runtime := p.EffectiveRuntime()
		protocolVersion := 1
		if runtime == mmv2alpha1.PluginRuntimeNative {
			protocolVersion = 2
		}
		managedBy := mmv2alpha1.ManagedByGitOps
		if p.IsConsoleManaged() {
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
			PluginID:                 p.Spec.PluginID,
			Placement:                placement,
			Runtime:                  runtime,
			ProtocolVersion:          protocolVersion,
			Namespace:                p.Namespace,
			ServiceName:              serviceName,
			Port:                     HooksPort(p),
			Endpoints:                endpoints,
			StaticFilters:            staticFilters,
			ConsentApproved:          HasRecordedApproval(p),
			Privileged:               p.Spec.Privileged || p.RequiresDatabase(),
			PrivilegedApproved:       p.Spec.PrivilegedApproved,
			ManagedBy:                managedBy,
			DatabaseAccess:           string(databaseAccess),
			PermissionsSHA256:        strings.TrimSpace(p.Spec.PermissionsSHA256),
			Scopes:                   effectiveScopes(p),
			AllowedFilestorePrefixes: sortedUnique(p.Spec.AllowedFilestorePrefixes),
			DeclaredCommandTriggers:  sortedUnique(p.Spec.DeclaredCommandTriggers),
			QPSLimit:                 p.Spec.QPSLimit,
			Hooks:                    sortedUnique(p.Spec.Hooks),
			HookFailPolicies:         p.Spec.HookFailPolicies,
			DeclaredSecretKeys:       sortedUnique(p.Spec.DeclaredSecretKeys),
			EgressHosts:              sortedUnique(p.Spec.EgressHosts),
			CoreMetrics:              p.Spec.CoreMetrics,
			MaxReplicas:              maxReplicas(p),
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

// maxReplicas ignores spec.maxReplicas, which has no effect on the number of pods.
func maxReplicas(p *mmv2alpha1.MattermostPlugin) int {
	replicas := p.EffectiveReplicas()
	if hpa := BuildHPA(p); hpa != nil {
		replicas = max(replicas, hpa.Spec.MaxReplicas)
	}
	return int(replicas)
}

func effectiveScopes(p *mmv2alpha1.MattermostPlugin) []string {
	if len(p.Spec.Scopes) == 0 {
		return parseAPIScopes(p)
	}
	combined := make([]string, 0, len(p.Spec.Scopes)+4)
	combined = append(combined, p.Spec.Scopes...)
	combined = append(combined, parseAPIScopes(p)...)
	return sortedUnique(combined)
}

func parseAPIScopes(p *mmv2alpha1.MattermostPlugin) []string {
	raw := strings.TrimSpace(p.Annotations[AnnotationAPIScopes])

	var candidates []string
	if err := json.Unmarshal([]byte(raw), &candidates); err != nil {
		candidates = strings.FieldsFunc(raw, func(r rune) bool {
			return r == ',' || r == '\n' || r == '\r' || r == ' ' || r == '\t'
		})
	}

	return sortedUnique(candidates)
}

func sortedUnique(in []string) []string {
	var out []string
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
