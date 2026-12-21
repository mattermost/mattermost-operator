// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package provisioner

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pluginres "github.com/mattermost/mattermost-operator/pkg/plugin"
)

type fakeGatekeeper struct {
	calls           []string
	ownerRole       string
	loginRole       string
	lastVerifier    string
	adoptedLoginDSN string
	adoptedOwner    string
}

func (f *fakeGatekeeper) Ensure(_ context.Context, slug string, connLimit int) (string, error) {
	f.calls = append(f.calls, "ensure:"+slug)
	return f.ownerRole, nil
}

func (f *fakeGatekeeper) GrantPrivileged(_ context.Context, slug string) error {
	f.calls = append(f.calls, "grant_privileged:"+slug)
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

func (f *fakeGatekeeper) AdoptLoginRole(_ context.Context, loginDSN, ownerRole string) error {
	f.calls = append(f.calls, "adopt:"+ownerRole)
	f.adoptedLoginDSN = loginDSN
	f.adoptedOwner = ownerRole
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

func TestRunEnsureRotateDisable(t *testing.T) {
	ctx := context.Background()

	// 1. ensure with privileged tier calls Ensure -> GrantPrivileged -> SetLogin -> Adopt -> UpsertDSN.
	gk := &fakeGatekeeper{
		ownerRole: "mm_p_weave_12345678_o",
		loginRole: "mm_p_weave_12345678_a",
	}
	sw := &fakeSecretWriter{}
	cfg := Config{
		Action:          pluginres.ProvisionerActionEnsure,
		Slot:            "a",
		PluginID:        "com.mattermost.weave",
		PGSlug:          "weave_12345678",
		DBTier:          "privileged",
		TargetSecret:    "mm-plugin-weave-db",
		TargetNamespace: "mattermost",
		MaxOpenConns:    16,
		CoreDBDSN:       "postgres://mm_provisioner:secret@pg.svc:5432/mattermost?sslmode=require",
	}
	require.NoError(t, Run(ctx, cfg, gk, sw))
	assert.Equal(t, []string{
		"ensure:weave_12345678",
		"grant_privileged:weave_12345678",
		"set_login:weave_12345678:a",
		"adopt:mm_p_weave_12345678_o",
	}, gk.calls)
	assert.True(t, strings.HasPrefix(gk.lastVerifier, "SCRAM-SHA-256$4096:"))
	assert.Equal(t, "mattermost", sw.namespace)
	assert.Equal(t, "mm-plugin-weave-db", sw.name)
	assert.Contains(t, sw.dsn, "postgres://mm_p_weave_12345678_a:")
	assert.Contains(t, sw.dsn, "@pg.svc:5432/mattermost?sslmode=require")

	// 2. disable calls DisableLogin only.
	gkDisable := &fakeGatekeeper{}
	cfg.Action = pluginres.ProvisionerActionDisable
	require.NoError(t, Run(ctx, cfg, gkDisable, nil))
	assert.Equal(t, []string{"disable_login:weave_12345678:a"}, gkDisable.calls)
}
