// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package provisioner

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
	pluginres "github.com/mattermost/mattermost-operator/pkg/plugin"
)

type fakeGatekeeper struct {
	calls        []string
	ownerRole    string
	grantedRole  string
	loginRole    string
	lastVerifier string
	ownSchema    bool
}

func (f *fakeGatekeeper) Ensure(_ context.Context, slug string, _ int, ownSchema bool) (string, error) {
	f.ownSchema = ownSchema
	f.calls = append(f.calls, "ensure:"+slug)
	return f.ownerRole, nil
}

func (f *fakeGatekeeper) GrantPrivileged(_ context.Context, slug string) (string, error) {
	f.calls = append(f.calls, "grant_privileged:"+slug)
	return f.grantedRole, nil
}

func (f *fakeGatekeeper) RevokePrivileged(_ context.Context, slug, _ string) error {
	f.calls = append(f.calls, "revoke_privileged:"+slug)
	return nil
}

func (f *fakeGatekeeper) SetLogin(_ context.Context, slug, slot, scramVerifier string, _ int) (string, error) {
	f.calls = append(f.calls, "set_login:"+slug+":"+slot)
	f.lastVerifier = scramVerifier
	return f.loginRole, nil
}

func (f *fakeGatekeeper) DisableLogin(_ context.Context, slug, slot string) error {
	f.calls = append(f.calls, "disable_login:"+slug+":"+slot)
	return nil
}

func (f *fakeGatekeeper) AdoptLoginRole(_ context.Context, _, role string) error {
	f.calls = append(f.calls, "adopt:"+role)
	return nil
}

type fakeSecretWriter struct {
	namespace string
	name      string
	dsn       string
}

func (f *fakeSecretWriter) UpsertDSN(_ context.Context, namespace, name, primaryDSN string) error {
	f.namespace = namespace
	f.name = name
	f.dsn = primaryDSN
	return nil
}

func TestSCRAMSHA256Verifier(t *testing.T) {
	v, err := SCRAMSHA256Verifier("s3cret-password")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(v, "SCRAM-SHA-256$4096:"))
	assert.Equal(t, 2, strings.Count(v, "$"))
}

func testConfig(action, slot string, access mmv2alpha1.PluginDatabaseAccess, ownSchema bool) Config {
	return Config{
		Action:          action,
		Slot:            slot,
		PluginID:        "com.mattermost.weave",
		PGSlug:          "weave_12345678",
		DBAccess:        access,
		OwnSchema:       ownSchema,
		TargetSecret:    "mm-plugin-weave-db",
		TargetNamespace: "mattermost",
		MaxOpenConns:    16,
		CoreDBDSN:       "postgres://mmuser:secret@pg.svc:5432/mattermost?sslmode=require",
	}
}

func TestRunEnsureAndRotate(t *testing.T) {
	const (
		slug  = "weave_12345678"
		owner = "mm_p_weave_12345678_o"
	)
	for name, tc := range map[string]struct {
		access    mmv2alpha1.PluginDatabaseAccess
		ownSchema bool
		granted   string
		want      []string
	}{
		"own_tables": {
			access: mmv2alpha1.PluginDatabaseAccessOwnTables, ownSchema: true,
			want: []string{"ensure:" + slug, "revoke_privileged:" + slug, "set_login:" + slug + ":", "adopt:" + owner},
		},
		"all_tables with own schema": {
			access: mmv2alpha1.PluginDatabaseAccessAllTables, ownSchema: true, granted: owner,
			want: []string{"ensure:" + slug, "grant_privileged:" + slug, "set_login:" + slug + ":", "adopt:" + owner},
		},
		"all_tables without own schema": {
			access: mmv2alpha1.PluginDatabaseAccessAllTables, granted: "mmuser",
			want: []string{"ensure:" + slug, "grant_privileged:" + slug, "set_login:" + slug + ":", "adopt:mmuser"},
		},
	} {
		for action, slot := range map[string]string{pluginres.ProvisionerActionEnsure: "a", pluginres.ProvisionerActionRotate: "b"} {
			t.Run(name+" "+action, func(t *testing.T) {
				gk := &fakeGatekeeper{ownerRole: owner, loginRole: "mm_p_weave_12345678_" + slot, grantedRole: tc.granted}
				sw := &fakeSecretWriter{}
				require.NoError(t, Run(context.Background(), testConfig(action, slot, tc.access, tc.ownSchema), gk, sw))

				want := append([]string(nil), tc.want...)
				want[2] += slot
				assert.Equal(t, want, gk.calls)
				assert.Equal(t, tc.ownSchema, gk.ownSchema)
				assert.True(t, strings.HasPrefix(gk.lastVerifier, "SCRAM-SHA-256$4096:"))
				assert.Equal(t, "mattermost", sw.namespace)
				assert.Equal(t, "mm-plugin-weave-db", sw.name)
				assert.Contains(t, sw.dsn, "postgres://mm_p_weave_12345678_"+slot+":")
				assert.Contains(t, sw.dsn, "@pg.svc:5432/mattermost?sslmode=require")
			})
		}
	}
}

func TestRunDisable(t *testing.T) {
	gk := &fakeGatekeeper{}
	cfg := testConfig(pluginres.ProvisionerActionDisable, "a", mmv2alpha1.PluginDatabaseAccessOwnTables, true)
	require.NoError(t, Run(context.Background(), cfg, gk, nil))
	assert.Equal(t, []string{"disable_login:weave_12345678:a"}, gk.calls)
}

func TestConfigValidateDatabaseAccess(t *testing.T) {
	ensure := pluginres.ProvisionerActionEnsure
	assert.NoError(t, testConfig(ensure, "a", mmv2alpha1.PluginDatabaseAccessAllTables, false).Validate())
	assert.Error(t, testConfig(ensure, "a", mmv2alpha1.PluginDatabaseAccessOwnTables, false).Validate())
	assert.Error(t, testConfig(ensure, "a", "", true).Validate())
	assert.Error(t, testConfig(ensure, "a", "privileged", true).Validate())
}
