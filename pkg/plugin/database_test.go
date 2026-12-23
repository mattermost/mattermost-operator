// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

func secretEnv(name, secret, key string) corev1.EnvVar {
	return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: secret}, Key: key,
	}}}
}

func TestCoreDatabaseSecret(t *testing.T) {
	const password = "s3cr3t-password"
	const postgres = "postgres://mm:" + password + "@db/mm"
	external := mmv1beta.Database{External: &mmv1beta.ExternalDatabase{Secret: "mm-db"}}
	customKey := mmv1beta.Database{External: &mmv1beta.ExternalDatabase{Secret: "mm-db", ConnectionStringKey: "uri"}}
	unmanaged := mmv1beta.Database{Unmanaged: true}

	for name, tc := range map[string]struct {
		db      mmv1beta.Database
		env     []corev1.EnvVar
		data    map[string]string
		secret  string
		key     string
		failure string
	}{
		"external": {db: external, data: map[string]string{"DB_CONNECTION_STRING": postgres}, secret: "mm-db", key: "DB_CONNECTION_STRING"},
		"external, custom key": {
			db: customKey, data: map[string]string{"uri": postgres, "DB_CONNECTION_STRING": "other"}, secret: "mm-db", key: "uri",
		},
		"external, separate datasource": {
			db:     customKey,
			data:   map[string]string{"uri": postgres, "MM_SQLSETTINGS_DATASOURCE": "host=db user=mm password=" + password},
			secret: "mm-db", key: "MM_SQLSETTINGS_DATASOURCE",
		},
		"external, overridden by mattermostEnv": {
			db:     external,
			env:    []corev1.EnvVar{secretEnv("MM_SQLSETTINGS_DATASOURCE", "first", "dsn"), secretEnv("MM_SQLSETTINGS_DATASOURCE", "last", "dsn")},
			data:   map[string]string{"dsn": postgres},
			secret: "last", key: "dsn",
		},
		"external, key missing": {db: external, data: map[string]string{"uri": postgres}, failure: "none of the keys"},
		"external, empty":       {db: external, data: map[string]string{"DB_CONNECTION_STRING": " \n"}, failure: "is empty"},
		"external MySQL": {
			db:      external,
			data:    map[string]string{"DB_CONNECTION_STRING": "mysql://mm:" + password + "@tcp(db)/mm", "MM_SQLSETTINGS_DATASOURCE": "mm:" + password + "@tcp(db)/mm"},
			failure: "only PostgreSQL",
		},
		"unmanaged with a Secret": {
			db: unmanaged, env: []corev1.EnvVar{secretEnv("MM_SQLSETTINGS_DATASOURCE", "own", "dsn")},
			data: map[string]string{"dsn": postgres}, secret: "own", key: "dsn",
		},
		"unmanaged with a literal": {
			db: unmanaged, env: []corev1.EnvVar{{Name: "MM_SQLSETTINGS_DATASOURCE", Value: postgres}}, failure: "without a Secret",
		},
		"unmanaged without a datasource": {db: unmanaged, failure: "unmanaged"},
		"operator-managed":               {db: mmv1beta.Database{OperatorManaged: &mmv1beta.OperatorManagedDatabase{Type: "mysql"}}, failure: "external PostgreSQL"},
	} {
		t.Run(name, func(t *testing.T) {
			mm := &mmv1beta.Mattermost{
				ObjectMeta: metav1.ObjectMeta{Name: "mm"},
				Spec:       mmv1beta.MattermostSpec{Database: tc.db, MattermostEnv: tc.env},
			}
			secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{ResourceVersion: "42"}, Data: map[string][]byte{}}
			for key, value := range tc.data {
				secret.Data[key] = []byte(value)
			}

			source, err := CoreDatabaseSource(mm)
			var got *DatabaseSecret
			if err == nil {
				got, err = source.Select(secret)
			}
			if tc.failure != "" {
				require.ErrorIs(t, err, ErrDatabaseUnavailable)
				assert.ErrorContains(t, err, tc.failure)
				assert.NotContains(t, err.Error(), password)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, &DatabaseSecret{Name: tc.secret, Key: tc.key, Version: "42"}, got)
		})
	}
}

func TestRefusedDatabaseUse(t *testing.T) {
	mm := &mmv1beta.Mattermost{Spec: mmv1beta.MattermostSpec{
		Database: mmv1beta.Database{External: &mmv1beta.ExternalDatabase{Secret: "mm-db"}},
	}}
	for name, tc := range map[string]struct {
		edit   func(p *mmv2alpha1.MattermostPlugin)
		access mmv2alpha1.PluginDatabaseAccess
		want   string
	}{
		"no access":         {},
		"all_tables":        {access: mmv2alpha1.PluginDatabaseAccessAllTables},
		"own_tables runner": {access: mmv2alpha1.PluginDatabaseAccessOwnTables, want: ReasonDatabaseAccessNotSupported},
		"own_tables native": {
			access: mmv2alpha1.PluginDatabaseAccessOwnTables, want: ReasonDatabaseAccessNotSupported,
			edit: func(p *mmv2alpha1.MattermostPlugin) { p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative },
		},
		"secretRefs": {want: ReasonDatabaseSecretReferenced, edit: func(p *mmv2alpha1.MattermostPlugin) {
			p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
			p.Spec.SecretRefs = []corev1.LocalObjectReference{{Name: "own"}, {Name: "mm-db"}}
		}},
		"env": {want: ReasonDatabaseSecretReferenced, edit: func(p *mmv2alpha1.MattermostPlugin) {
			p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
			p.Spec.Env = []corev1.EnvVar{{Name: "A", Value: "b"}, secretEnv("DSN", "mm-db", "DB_CONNECTION_STRING")}
		}},
		"tls": {want: ReasonDatabaseSecretReferenced, edit: func(p *mmv2alpha1.MattermostPlugin) {
			p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
			p.Spec.TLS = mmv2alpha1.PluginTLSSpec{Mode: mmv2alpha1.PluginTLSModeExistingSecret, ExistingSecret: "mm-db"}
		}},
		"secretRefs, runner": {edit: func(p *mmv2alpha1.MattermostPlugin) {
			p.Spec.SecretRefs = []corev1.LocalObjectReference{{Name: "mm-db"}}
		}},
		"other Secret": {edit: func(p *mmv2alpha1.MattermostPlugin) {
			p.Spec.SecretRefs = []corev1.LocalObjectReference{{Name: "own"}}
			p.Spec.Env = []corev1.EnvVar{secretEnv("KEY", "own", "key")}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			p := samplePlugin("com.example.demo")
			p.Spec.Database.Access = tc.access
			if tc.edit != nil {
				tc.edit(p)
			}
			reason, message := RefusedDatabaseUse(p, mm)
			assert.Equal(t, tc.want, reason)
			assert.Equal(t, tc.want == "", message == "")
		})
	}
}

func TestConnectionLimit(t *testing.T) {
	limits := func(p *mmv2alpha1.MattermostPlugin, db *DatabaseSecret) []string {
		var values []string
		for _, env := range BuildDeployment(p, "tls", db).Spec.Template.Spec.Containers[0].Env {
			if env.Name == "MM_PLUGIN_DB_CONN_LIMIT" {
				values = append(values, env.Value)
			}
		}
		return values
	}
	p := samplePlugin("com.example.demo")
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeNative
	p.Spec.Database.Access = mmv2alpha1.PluginDatabaseAccessAllTables
	db := &DatabaseSecret{Name: "mm-db", Key: "uri"}
	assert.Empty(t, limits(p, db))

	p.Spec.Env = []corev1.EnvVar{{Name: "MM_PLUGIN_DB_CONN_LIMIT", Value: "3"}}
	assert.Empty(t, limits(p, db), "only the field sets the limit of a native plugin")

	p.Spec.Database.ConnectionLimit = 8
	assert.Equal(t, []string{"8"}, limits(p, db))

	p.Spec.Database.ConnectionLimit = 0
	p.Spec.Runtime = mmv2alpha1.PluginRuntimeRunner
	assert.Equal(t, []string{"3"}, limits(p, db), "spec.env keeps working for a runner")
}
