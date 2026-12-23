// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

func TestBuildHPA(t *testing.T) {
	p := samplePlugin("github")
	assert.Nil(t, BuildHPA(p))

	p.Spec.Autoscaling = &mmv2alpha1.PluginAutoscalingSpec{
		Enabled:     true,
		MinReplicas: int32Ptr(2),
		MaxReplicas: 6,
	}
	hpa := BuildHPA(p)
	require.NotNil(t, hpa)
	assert.Equal(t, int32(2), *hpa.Spec.MinReplicas)
	assert.Equal(t, int32(6), hpa.Spec.MaxReplicas)
	assert.Equal(t, mmv2alpha1.ResourceName("github"), hpa.Spec.ScaleTargetRef.Name)
	require.Len(t, hpa.Spec.Metrics, 1)
	assert.Equal(t, defaultHPACPUUtilization, *hpa.Spec.Metrics[0].Resource.Target.AverageUtilization)
}

func TestBuildOnInstallAndSelfTestJobs(t *testing.T) {
	p := samplePlugin("com.mattermost.weave")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	assert.Nil(t, BuildOnInstallJob(p, "tls", nil, nil, "", ""))
	assert.Nil(t, BuildNetworkPolicySelfTestJob(p))

	p.Spec.OnInstall = &mmv2alpha1.PluginOnInstallSpec{
		Enabled:  true,
		Revision: "r1",
	}
	installJob := BuildOnInstallJob(p, mmv2alpha1.TLSSecretName(p.Spec.PluginID), nil, nil, "", "")
	require.NotNil(t, installJob)
	assert.Contains(t, installJob.Name, "-install-")
	assert.Nil(t, installJob.Spec.Template.Spec.Containers[0].LivenessProbe)

	bundled := p.DeepCopy()
	bundled.Spec.Image = ""
	bundled.Spec.Bundle = &mmv2alpha1.PluginBundleSource{BundleURL: "https://core/bundle", BundleSHA256: "abc"}
	bundledJob := BuildOnInstallJob(bundled, "tls", nil, nil, "mirror/loader:1", "mirror/runner:1")
	assert.Equal(t, "mirror/loader:1", bundledJob.Spec.Template.Spec.Containers[0].Image, "a mirrored image set on the operator must be used")

	foundHookEnv := false
	for _, e := range installJob.Spec.Template.Spec.Containers[0].Env {
		if e.Name == EnvPluginLifecycleHook && e.Value == "on_install" {
			foundHookEnv = true
		}
	}
	assert.True(t, foundHookEnv)

	runner := p.DeepCopy()
	runner.Spec.Runtime = mmv2alpha1.PluginRuntimeRunner
	assert.Nil(t, BuildOnInstallJob(runner, "tls", nil, nil, "", ""))
	runner.Spec.OnInstall.Command = []string{"/migrate"}
	assert.NotNil(t, BuildOnInstallJob(runner, "tls", nil, nil, "", ""))

	p.Spec.NetworkPolicy.SelfTest = &mmv2alpha1.PluginNetworkPolicySelfTestSpec{
		Enabled:        true,
		Image:          "mattermost/netpol-probe:v1",
		BlockedTargets: []string{"10.10.1.5:5432", "10.10.2.8:6379"},
	}
	stJob := BuildNetworkPolicySelfTestJob(p)
	require.NotNil(t, stJob)
	assert.Equal(t, mmv2alpha1.ResourceName(p.Spec.PluginID)+"-netpol-selftest", stJob.Name)
	// Self-test pod must carry all SelectorLabels(p) so NetworkPolicy applies to it.
	for k, v := range SelectorLabels(p) {
		assert.Equal(t, v, stJob.Spec.Template.Labels[k])
	}
}
