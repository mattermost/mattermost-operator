// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

func TestBuildCiliumFQDNPolicy(t *testing.T) {
	p := samplePlugin("github")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	assert.Nil(t, BuildCiliumFQDNPolicy(p))

	p.Spec.NetworkPolicy.Egress = &mmv2alpha1.PluginEgressSpec{
		FQDNEngine:      FQDNEngineCilium,
		AdditionalHosts: []string{"api.github.com", "*.githubusercontent.com"},
	}
	pol := BuildCiliumFQDNPolicy(p)
	require.NotNil(t, pol)
	assert.Equal(t, mmv2alpha1.ResourceName("github")+"-fqdn", pol.GetName())

	egress, found, err := unstructured.NestedSlice(pol.Object, "spec", "egress")
	require.NoError(t, err)
	require.True(t, found)
	require.Len(t, egress, 2)

	fqdnRule := egress[1].(map[string]interface{})
	toFQDNs := fqdnRule["toFQDNs"].([]interface{})
	assert.Equal(t, map[string]interface{}{"matchName": "api.github.com"}, toFQDNs[0])
	assert.Equal(t, map[string]interface{}{"matchPattern": "*.githubusercontent.com"}, toFQDNs[1])

	p.Spec.Runtime = mmv2alpha1.PluginRuntimeRunner
	assert.Nil(t, BuildCiliumFQDNPolicy(p), "a runner's egress is not restricted")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative

	// ExistingPolicy suppresses Operator-generated Cilium policy.
	p.Spec.NetworkPolicy.ExistingPolicy = "corp-policy"
	assert.Nil(t, BuildCiliumFQDNPolicy(p))
}
