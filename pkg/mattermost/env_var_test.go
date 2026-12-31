package mattermost

import (
	"testing"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
)

func envVarNames(envs []corev1.EnvVar) []string {
	names := make([]string, 0, len(envs))
	for _, env := range envs {
		names = append(names, env.Name)
	}
	return names
}

// The env var order is part of the pod template, so a reorder rolls every
// Mattermost pod on upgrade. These tests pin the exact order.
func TestGeneralMattermostEnvVarsForReplicasOrder(t *testing.T) {
	tests := []struct {
		name             string
		siteURL          string
		enableClustering bool
		want             []string
	}{
		{
			name:             "clustering enabled keeps the order from before clustering was conditional",
			siteURL:          "https://mm.example.com",
			enableClustering: true,
			want: []string{
				"MM_PLUGINSETTINGS_ENABLEUPLOADS",
				"MM_METRICSSETTINGS_ENABLE",
				"MM_METRICSSETTINGS_LISTENADDRESS",
				"MM_CLUSTERSETTINGS_ENABLE",
				"MM_CLUSTERSETTINGS_CLUSTERNAME",
				"MM_INSTALL_TYPE",
				"MM_SERVICESETTINGS_SITEURL",
			},
		},
		{
			name:             "clustering disabled omits only the cluster vars",
			siteURL:          "https://mm.example.com",
			enableClustering: false,
			want: []string{
				"MM_PLUGINSETTINGS_ENABLEUPLOADS",
				"MM_METRICSSETTINGS_ENABLE",
				"MM_METRICSSETTINGS_LISTENADDRESS",
				"MM_INSTALL_TYPE",
				"MM_SERVICESETTINGS_SITEURL",
			},
		},
		{
			name:             "clustering enabled without site URL",
			enableClustering: true,
			want: []string{
				"MM_PLUGINSETTINGS_ENABLEUPLOADS",
				"MM_METRICSSETTINGS_ENABLE",
				"MM_METRICSSETTINGS_LISTENADDRESS",
				"MM_CLUSTERSETTINGS_ENABLE",
				"MM_CLUSTERSETTINGS_CLUSTERNAME",
				"MM_INSTALL_TYPE",
			},
		},
		{
			name:             "clustering disabled without site URL",
			enableClustering: false,
			want: []string{
				"MM_PLUGINSETTINGS_ENABLEUPLOADS",
				"MM_METRICSSETTINGS_ENABLE",
				"MM_METRICSSETTINGS_LISTENADDRESS",
				"MM_INSTALL_TYPE",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := generalMattermostEnvVarsForReplicas(tt.siteURL, tt.enableClustering)
			assert.Equal(t, tt.want, envVarNames(got))
		})
	}
}

func TestGeneralMattermostEnvVarsKeepsClustering(t *testing.T) {
	assert.Equal(t,
		generalMattermostEnvVarsForReplicas("https://mm.example.com", true),
		generalMattermostEnvVars("https://mm.example.com"),
	)
}
