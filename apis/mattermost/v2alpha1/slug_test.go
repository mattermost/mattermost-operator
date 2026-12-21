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
	pgSlugRe := regexp.MustCompile(`^[a-z][a-z0-9_]{0,19}$`)

	// SaaS installation namespace: 26 chars; PG namespace: id_<26> = 29 bytes.
	saasK8sNS := "a1b2c3d4e5f6g7h8i9j0k1l2m3"
	saasPGNS := "id_" + saasK8sNS
	require.Len(t, saasK8sNS, 26)
	require.Len(t, saasPGNS, 29)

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
	seenPG := make(map[string]string)

	for _, id := range cases {
		t.Run(id, func(t *testing.T) {
			dns := DNSSlug(id)
			pg := PGSlug(id)

			assert.LessOrEqual(t, len(dns), MaxDNSSlugLen, "DNS slug length")
			assert.True(t, dnsLabelRe.MatchString(dns), "DNS slug %q must be valid RFC 1123 label", dns)

			resName := ResourceName(id)
			assert.LessOrEqual(t, len(resName), 43, "Service/Deployment name <= 43 chars")
			assert.True(t, dnsLabelRe.MatchString(resName))

			dbSecret := DBSecretName(id)
			assert.LessOrEqual(t, len(dbSecret), 46, "DB Secret name <= 46 chars")

			san := PluginSAN(id, saasK8sNS)
			assert.LessOrEqual(t, len(san), 74, "SAN on 26-char SaaS ns <= 74 chars")
			assert.True(t, strings.HasSuffix(san, "."+saasK8sNS+".svc"))

			assert.LessOrEqual(t, len(pg), MaxPGSlugLen, "PG slug length <= 20 bytes")
			assert.True(t, pgSlugRe.MatchString(pg), "PG slug %q must match ^[a-z][a-z0-9_]{0,19}$", pg)

			// Verify SaaS Postgres identifiers fit comfortably inside 63-byte NAMEDATALEN.
			schemaName := saasPGNS + "_p_" + pg
			ownerRole := schemaName + "_o"
			loginRole := schemaName + "_a"
			assert.LessOrEqual(t, len(schemaName), 52)
			assert.LessOrEqual(t, len(ownerRole), 54)
			assert.LessOrEqual(t, len(loginRole), 54)
			assert.Less(t, len(ownerRole), 63)

			// Determinism and collision checks.
			assert.Equal(t, dns, DNSSlug(id))
			assert.Equal(t, pg, PGSlug(id))
			assert.NotContains(t, seenDNS, dns)
			assert.NotContains(t, seenPG, pg)
			seenDNS[dns] = id
			seenPG[pg] = id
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
	assert.Equal(t, int32(1), p.EffectiveMaxReplicas())
	assert.Equal(t, PluginPlacementRemote, p.EffectivePlacement())
	assert.Equal(t, PluginRuntimeRunner, p.EffectiveRuntime())
	assert.Equal(t, PluginDatabaseTierNone, p.EffectiveDatabaseTier())
	assert.False(t, p.RequiresDatabase())

	// LegacySharedOptIn enables DB only for Mode 2 runner.
	p.Spec.Database.LegacySharedOptIn = true
	assert.True(t, p.RequiresDatabase())

	p.Spec.Runtime = PluginRuntimeNative
	assert.False(t, p.RequiresDatabase())

	p.Spec.Database.Tier = PluginDatabaseTierOwnTables
	assert.True(t, p.RequiresDatabase())
}
