// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"fmt"
	"sort"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

const (
	// RegistryYAMLKey is the ConfigMap data key read by Core's PluginRegistry.
	RegistryYAMLKey = "registry.yaml"
)

// RegistryStaticFilter matches Core's snake_case StaticFilter schema in registry.yaml.
type RegistryStaticFilter struct {
	MessageContains []string `json:"message_contains,omitempty"`
	ChannelTypes    []string `json:"channel_types,omitempty"`
	PostTypes       []string `json:"post_types,omitempty"`
}

// RegistryEntry matches Core's PluginRegistry schema so both Operator CR and CRD-free
// static ConfigMap paths consume the identical registry.yaml representation.
type RegistryEntry struct {
	PluginID                           string                          `json:"plugin_id"`
	Namespace                          string                          `json:"namespace,omitempty"`
	DNSSlug                            string                          `json:"dns_slug"`
	PGSlug                             string                          `json:"pg_slug"`
	Placement                          mmv2alpha1.PluginPlacement      `json:"placement"`
	SkipDeactivateOnPlacementMigration bool                            `json:"skip_deactivate_on_placement_migration,omitempty"`
	Runtime                            mmv2alpha1.PluginRuntime        `json:"runtime"`
	ServiceName                        string                          `json:"service_name"`
	Port                               int32                           `json:"port"`
	SAN                                string                          `json:"san"`
	ConfigSource                       mmv2alpha1.PluginConfigSource   `json:"config_source"`
	ConsentApproved                    bool                            `json:"consent_approved,omitempty"`
	ApprovedPermissionsSha256          string                          `json:"approved_permissions_sha256,omitempty"`
	AcknowledgedCapabilities           []string                        `json:"acknowledged_capabilities,omitempty"`
	StaticFilters                      map[string]RegistryStaticFilter `json:"static_filters,omitempty"`
}

// RegistryDocument is the top-level structure rendered into registry.yaml.
type RegistryDocument struct {
	Version string          `json:"version"`
	Plugins []RegistryEntry `json:"plugins"`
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
		configSource := p.Spec.ConfigSource
		if configSource == "" {
			configSource = mmv2alpha1.PluginConfigSourceCR
		}
		placement := p.EffectivePlacement()
		skipDeactivate := false
		if p.Status.Cutover != nil && p.Status.Cutover.ActivePlacement != "" {
			placement = p.Status.Cutover.ActivePlacement
			skipDeactivate = p.Status.Cutover.SkipDeactivateOnPlacementMigration
		}
		var staticFilters map[string]RegistryStaticFilter
		if len(p.Spec.StaticFilters) > 0 {
			staticFilters = make(map[string]RegistryStaticFilter, len(p.Spec.StaticFilters))
			for hook, f := range p.Spec.StaticFilters {
				staticFilters[hook] = RegistryStaticFilter{
					MessageContains: append([]string(nil), f.MessageContains...),
					ChannelTypes:    append([]string(nil), f.ChannelTypes...),
					PostTypes:       append([]string(nil), f.PostTypes...),
				}
			}
		}
		entries = append(entries, RegistryEntry{
			PluginID:                           p.Spec.PluginID,
			Namespace:                          p.Namespace,
			DNSSlug:                            mmv2alpha1.DNSSlug(p.Spec.PluginID),
			PGSlug:                             mmv2alpha1.PGSlug(p.Spec.PluginID),
			Placement:                          placement,
			SkipDeactivateOnPlacementMigration: skipDeactivate,
			Runtime:                            p.EffectiveRuntime(),
			ServiceName:                        fmt.Sprintf("%s.%s.svc", mmv2alpha1.ResourceName(p.Spec.PluginID), p.Namespace),
			Port:                               PortMTLS,
			SAN:                                mmv2alpha1.PluginSAN(p.Spec.PluginID, p.Namespace),
			ConfigSource:                       configSource,
			ConsentApproved:                    p.Status.State != mmv2alpha1.PluginStateApprovalRequired,
			ApprovedPermissionsSha256:          p.Spec.PermissionsSHA256,
			AcknowledgedCapabilities:           append([]string(nil), p.Spec.AcknowledgedCapabilities...),
			StaticFilters:                      staticFilters,
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].PluginID < entries[j].PluginID
	})

	doc := RegistryDocument{
		Version: "v2alpha1",
		Plugins: entries,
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
