// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

func reachesAddress(np *networkingv1.NetworkPolicy, address string, port int32) bool {
	for _, rule := range np.Spec.Egress {
		for _, p := range rule.Ports {
			if p.Port.IntVal != port {
				continue
			}
			if len(rule.To) == 0 {
				return true
			}
			for _, peer := range rule.To {
				if peer.IPBlock == nil || !netip.MustParsePrefix(peer.IPBlock.CIDR).Contains(netip.MustParseAddr(address)) {
					continue
				}
				excluded := false
				for _, e := range peer.IPBlock.Except {
					excluded = excluded || netip.MustParsePrefix(e).Contains(netip.MustParseAddr(address))
				}
				if !excluded {
					return true
				}
			}
		}
	}
	return false
}

func TestUnrestrictedByDefault(t *testing.T) {
	native := func(edit func(*mmv2alpha1.MattermostPluginSpec)) *mmv2alpha1.MattermostPlugin {
		p := samplePlugin("github")
		p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
		p.Spec.EgressHosts = []string{"api.github.com"}
		edit(&p.Spec)
		return p
	}
	for name, tc := range map[string]struct {
		plugin *mmv2alpha1.MattermostPlugin
		open   bool
	}{
		"approved hosts": {native(func(*mmv2alpha1.MattermostPluginSpec) {}), true},
		"any host":       {native(func(s *mmv2alpha1.MattermostPluginSpec) { s.EgressHosts = []string{"*"} }), true},
		"no hosts":       {native(func(s *mmv2alpha1.MattermostPluginSpec) { s.EgressHosts = nil }), false},
		"only metrics": {native(func(s *mmv2alpha1.MattermostPluginSpec) {
			s.EgressHosts = nil
			s.CoreMetrics = true
		}), false},
		"admin's egress": {native(func(s *mmv2alpha1.MattermostPluginSpec) {
			s.NetworkPolicy.Egress = &mmv2alpha1.PluginEgressSpec{}
		}), false},
		"admin's policy": {native(func(s *mmv2alpha1.MattermostPluginSpec) {
			s.NetworkPolicy.CustomPolicy = &networkingv1.NetworkPolicySpec{
				PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeEgress},
			}
		}), false},
	} {
		t.Run(name, func(t *testing.T) {
			np := BuildNetworkPolicy(tc.plugin)
			assert.Equal(t, tc.open, UnrestrictedByDefault(tc.plugin))
			assert.Equal(t, !tc.open, slices.Contains(np.Spec.PolicyTypes, networkingv1.PolicyTypeEgress))
			if tc.open {
				assert.Len(t, np.Spec.Ingress, 2, "ingress stays limited")
			}
		})
	}
}

func TestEgressHostsWithAdminEgressWithoutFQDNEngine(t *testing.T) {
	const public = "140.82.121.6"
	p := samplePlugin("github")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	assert.False(t, reachesAddress(BuildNetworkPolicy(p), public, 443), "closed if nothing is approved")

	p.Spec.EgressHosts = []string{"api.github.com"}
	p.Spec.NetworkPolicy.Egress = &mmv2alpha1.PluginEgressSpec{}
	assert.Equal(t, []string{"api.github.com"}, UnenforcedEgressHosts(p))
	np := BuildNetworkPolicy(p)
	assert.True(t, reachesAddress(np, public, 443))
	assert.True(t, reachesAddress(np, public, 80))
	assert.False(t, reachesAddress(np, public, 5432))
	for _, private := range []string{"10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.169.254", "100.64.0.1"} {
		assert.False(t, reachesAddress(np, private, 443), private)
	}

	p.Spec.NetworkPolicy.Egress = &mmv2alpha1.PluginEgressSpec{
		CorePostgresCIDRs: []string{"203.0.113.5/32"},
		CoreValkeyCIDRs:   []string{"203.0.113.6/32"},
	}
	np = BuildNetworkPolicy(p)
	assert.True(t, reachesAddress(np, public, 443))
	assert.False(t, reachesAddress(np, "203.0.113.5", 443))
	assert.False(t, reachesAddress(np, "203.0.113.6", 443))

	p.Spec.EgressHosts = []string{"*"}
	assert.True(t, reachesAddress(BuildNetworkPolicy(p), public, 443))
	assert.Empty(t, UnenforcedEgressHosts(p), "every public address is what was approved")
}

func TestEgressHostsWithCilium(t *testing.T) {
	const public = "140.82.121.6"
	p := samplePlugin("jira")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	p.Spec.NetworkPolicy.Egress = &mmv2alpha1.PluginEgressSpec{
		FQDNEngine:      FQDNEngineCilium,
		AdditionalHosts: []string{"proxy.example.com"},
	}
	p.Spec.EgressHosts = []string{"api.atlassian.com", "*.atlassian.net"}

	assert.False(t, reachesAddress(BuildNetworkPolicy(p), public, 443), "the NetworkPolicy must not undo the limit to these hosts")
	assert.Empty(t, UnenforcedEgressHosts(p))
	egress, _, err := unstructured.NestedSlice(BuildCiliumFQDNPolicy(p).Object, "spec", "egress")
	require.NoError(t, err)
	assert.Equal(t, []any{
		map[string]any{"matchPattern": "**.atlassian.net"},
		map[string]any{"matchName": "api.atlassian.com"},
		map[string]any{"matchName": "proxy.example.com"},
	}, egress[1].(map[string]any)["toFQDNs"])

	p.Spec.EgressHosts = []string{"*"}
	p.Spec.NetworkPolicy.Egress.AdditionalHosts = nil
	assert.Nil(t, BuildCiliumFQDNPolicy(p))
	np := BuildNetworkPolicy(p)
	assert.True(t, reachesAddress(np, public, 443))
	assert.False(t, reachesAddress(np, "10.1.2.3", 443))
}

func TestAdditionalCIDRsGetOnlyValidExceptions(t *testing.T) {
	p := samplePlugin("github")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	p.Spec.Database.Access = mmv2alpha1.PluginDatabaseAccessAllTables
	p.Spec.NetworkPolicy.Egress = &mmv2alpha1.PluginEgressSpec{
		AdditionalCIDRs: []string{"140.82.112.0/20", "10.1.0.0/16", "2001:db8::/32"},
		CoreValkeyCIDRs: []string{"140.82.112.9/32", "10.2.0.0/16"},
		DatabaseCIDRs:   []string{"10.2.3.4/32"},
	}
	np := BuildNetworkPolicy(p)
	var peers []networkingv1.NetworkPolicyPeer
	for _, rule := range np.Spec.Egress {
		if rule.Ports[0].Port.IntVal == 443 {
			peers = rule.To
		}
	}
	assert.Equal(t, []networkingv1.NetworkPolicyPeer{
		{IPBlock: &networkingv1.IPBlock{CIDR: "140.82.112.0/20", Except: []string{"140.82.112.9/32"}}},
		{IPBlock: &networkingv1.IPBlock{CIDR: "2001:db8::/32"}},
	}, peers)
	assert.False(t, reachesAddress(np, "10.9.9.9", 5432), "an excluded database CIDR must not open every address")

	p.Spec.NetworkPolicy.Egress.BlockPrivateDefault = boolPtr(false)
	assert.True(t, reachesAddress(BuildNetworkPolicy(p), "10.1.2.3", 443))
}

func TestApprovedCoreMetrics(t *testing.T) {
	p := samplePlugin("com.mattermost.mattermost-plugin-metrics")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	p.Spec.PermissionsSHA256 = strings.Repeat("a", 64)
	p.Spec.PrivilegedApproved = false
	reason, _ := MissingApproval(p)
	assert.Empty(t, reason)

	p.Spec.CoreMetrics = true
	reason, _ = MissingApproval(p)
	assert.Equal(t, ReasonPrivilegedApprovalRequired, reason)

	egress := BuildNetworkPolicy(p).Spec.Egress
	last := egress[len(egress)-1]
	assert.Equal(t, int32(8067), last.Ports[0].Port.IntVal)
	require.Len(t, last.To, 1)
	assert.NotNil(t, last.To[0].PodSelector, "only the Mattermost pods")
}

func TestEgressHostsThatCoreRefuses(t *testing.T) {
	p := samplePlugin("github")
	for host, valid := range map[string]bool{
		"api.github.com":         true,
		"*.atlassian.net":        true,
		"*":                      true,
		"internal.example.com":   true,
		"mm.svc.example.com":     true,
		"postgres":               false,
		"localhost":              false,
		"app.localhost":          false,
		"metadata.internal":      false,
		"db.default.svc":         false,
		"*.default.svc":          false,
		"db.svc.cluster.local":   false,
		"*.local":                false,
		"API.github.com":         false,
		"https://api.github.com": false,
		"api.github.com:443":     false,
		"api.github.com/v3":      false,
		"api.*.com":              false,
		"*.*.com":                false,
		"140.82.121.6":           false,
		"140.82.112.0/20":        false,
	} {
		p.Spec.EgressHosts = []string{host}
		assert.Equal(t, valid, ValidateRegistryEntry(p) == nil, host)
	}
}
