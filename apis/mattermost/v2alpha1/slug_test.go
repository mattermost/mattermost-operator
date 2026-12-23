// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package v2alpha1

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSlugsAndIdentifiers(t *testing.T) {
	dnsLabelRe := regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

	// SaaS installation namespace: 26 chars.
	saasK8sNS := "a1b2c3d4e5f6g7h8i9j0k1l2m3"
	require.Len(t, saasK8sNS, 26)

	cases := []string{
		"github",
		"jira",
		"com.mattermost.weave",
		"com.mattermost.boardsv2",
		"com.mattermost.plugin-legal-hold",
		"com.mattermost.plugin-channel-export",
		"123-leading-digit",
		"-leading-hyphen",
		"_leading_underscore",
		"trailing.dot.",
		"...",
		"com.very-long-organization-name.extremely-long-plugin-identifier-v2",
	}

	seenDNS := make(map[string]string)

	for _, id := range cases {
		t.Run(id, func(t *testing.T) {
			dns := DNSSlug(id)

			assert.LessOrEqual(t, len(dns), MaxDNSSlugLen, "DNS slug length")
			assert.True(t, dnsLabelRe.MatchString(dns), "DNS slug %q must be valid RFC 1123 label", dns)

			resName := ResourceName(id)
			assert.LessOrEqual(t, len(resName), 43, "Service/Deployment name <= 43 chars")
			assert.True(t, dnsLabelRe.MatchString(resName))

			san := PluginSAN(id, saasK8sNS)
			assert.LessOrEqual(t, len(san), 74, "SAN on 26-char SaaS ns <= 74 chars")
			assert.True(t, strings.HasSuffix(san, "."+saasK8sNS+".svc"))

			assert.Equal(t, dns, DNSSlug(id))
			assert.NotContains(t, seenDNS, dns)
			seenDNS[dns] = id
		})
	}
}

func TestMattermostPluginHelpers(t *testing.T) {
	p := &MattermostPlugin{
		Spec: MattermostPluginSpec{
			PluginID: "github",
		},
	}
	assert.Equal(t, int32(1), p.EffectiveReplicas())
	assert.Equal(t, PluginPlacementRemote, p.EffectivePlacement())
	assert.Equal(t, PluginRuntimeRunner, p.EffectiveRuntime())
	assert.True(t, p.RequiresDatabase(), "a runner always gets the database")

	p.Spec.Runtime = PluginRuntimeNative
	assert.False(t, p.RequiresDatabase())

	p.Spec.Database.Access = PluginDatabaseAccessOwnTables
	assert.False(t, p.RequiresDatabase())

	p.Spec.Database.Access = PluginDatabaseAccessAllTables
	assert.True(t, p.RequiresDatabase())
}
