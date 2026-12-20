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

// RegistryEntry matches Core's PluginRegistry schema so both Operator CR and CRD-free
// static ConfigMap paths consume the identical registry.yaml representation.
type RegistryEntry struct {
	PluginID                           string                                   `json:"pluginId"`
	DNSSlug                            string                                   `json:"dnsSlug"`
	PGSlug                             string                                   `json:"pgSlug"`
	Placement                          mmv2alpha1.PluginPlacement               `json:"placement"`
	SkipDeactivateOnPlacementMigration bool                                     `json:"skipDeactivateOnPlacementMigration,omitempty"`
	Runtime                            mmv2alpha1.PluginRuntime                 `json:"runtime"`
	Service                            string                                   `json:"service"`
	Port                               int32                                    `json:"port"`
	SAN                                string                                   `json:"san"`
	ConfigSource                       mmv2alpha1.PluginConfigSource            `json:"configSource"`
	ApprovedPermissionsSha256          string                                   `json:"approvedPermissionsSha256,omitempty"`
	AcknowledgedCapabilities           []string                                 `json:"acknowledgedCapabilities,omitempty"`
	StaticFilters                      map[string]mmv2alpha1.PluginStaticFilter `json:"staticFilters,omitempty"`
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
		entries = append(entries, RegistryEntry{
			PluginID:                           p.Spec.PluginID,
			DNSSlug:                            mmv2alpha1.DNSSlug(p.Spec.PluginID),
			PGSlug:                             mmv2alpha1.PGSlug(p.Spec.PluginID),
			Placement:                          placement,
			SkipDeactivateOnPlacementMigration: skipDeactivate,
			Runtime:                            p.EffectiveRuntime(),
			Service:                            fmt.Sprintf("%s.%s.svc", mmv2alpha1.ResourceName(p.Spec.PluginID), p.Namespace),
			Port:                               PortMTLS,
			SAN:                                mmv2alpha1.PluginSAN(p.Spec.PluginID, p.Namespace),
			ConfigSource:                       configSource,
			ApprovedPermissionsSha256:          p.Spec.PermissionsSHA256,
			AcknowledgedCapabilities:           append([]string(nil), p.Spec.AcknowledgedCapabilities...),
			StaticFilters:                      p.Spec.StaticFilters,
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
