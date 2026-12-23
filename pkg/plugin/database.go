// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"

	pluginv2contract "github.com/mattermost/mattermost/server/public/pluginv2/contract"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
	"github.com/mattermost/mattermost-operator/pkg/database"
)

// The database contract with Core. A plugin with all_tables gets one file, PrimaryDSNFile, with
// Core's own DSN or the pooler's, plus EnvPluginDBDSNFile and EnvPluginDBAccess. Any other plugin
// gets none of them.
const (
	MountPathDB    = "/var/run/secrets/mattermost/db"
	primaryDSNName = "primary.dsn"
	PrimaryDSNFile = MountPathDB + "/" + primaryDSNName

	EnvPluginDBDSNFile = pluginv2contract.EnvDBDSNFile
	EnvPluginDBAccess  = pluginv2contract.EnvDBAccess
	// EnvPluginDBConnLimit caps the connections of one replica.
	EnvPluginDBConnLimit = "MM_PLUGIN_DB_CONN_LIMIT"

	// AnnotationDatabaseSecretVersion restarts the plugin pods when the Secret changes. It holds the
	// Secret's resourceVersion, because a hash of the DSN would reveal something about the DSN.
	AnnotationDatabaseSecretVersion = "installation.mattermost.com/database-secret-version"

	// coreDatasource is Core's datasource variable, and its key in an external database Secret.
	coreDatasource = "MM_SQLSETTINGS_DATASOURCE"

	databaseVolumeName = "db-dsn"
)

// Reasons for refusing how a plugin uses the database.
const (
	ReasonDatabaseAccessNotSupported = "DatabaseAccessNotSupported"
	ReasonDatabaseSecretReferenced   = "DatabaseSecretReferenced"
)

// ErrDatabaseUnavailable means that Core's DSN can't be given to a plugin until someone changes
// the Mattermost resource or its Secret.
var ErrDatabaseUnavailable = errors.New("database access is unavailable")

// DatabaseError returns an ErrDatabaseUnavailable. Never pass a value from a Secret to it: the
// message goes to the plugin's status.
func DatabaseError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrDatabaseUnavailable, fmt.Sprintf(format, args...))
}

// DatabaseSource says where a DSN is stored.
type DatabaseSource struct {
	SecretName string
	// Keys are the possible keys of the DSN. The first one that exists is used.
	Keys []string
}

// DatabaseSecret is the part of a database Secret that a plugin pod mounts.
type DatabaseSecret struct {
	Name    string
	Key     string
	Version string
}

// PluginDatabaseSource returns where the DSN of a plugin with database access is stored.
func PluginDatabaseSource(p *mmv2alpha1.MattermostPlugin, mm *mmv1beta.Mattermost) (DatabaseSource, error) {
	if ref := p.Spec.Database.PoolerSecretRef; ref != nil {
		return DatabaseSource{SecretName: ref.Name, Keys: []string{ref.Key}}, nil
	}
	return CoreDatabaseSource(mm)
}

// CoreDatabaseSource returns where the given Mattermost reads its DSN.
func CoreDatabaseSource(mm *mmv1beta.Mattermost) (DatabaseSource, error) {
	// spec.mattermostEnv overrides what the operator sets, and the last entry wins.
	for _, env := range slices.Backward(mm.Spec.MattermostEnv) {
		if env.Name != coreDatasource {
			continue
		}
		if env.ValueFrom == nil || env.ValueFrom.SecretKeyRef == nil {
			return DatabaseSource{}, DatabaseError("Mattermost %q sets %s without a Secret; use valueFrom.secretKeyRef in spec.mattermostEnv", mm.Name, coreDatasource)
		}
		ref := env.ValueFrom.SecretKeyRef
		return DatabaseSource{SecretName: ref.Name, Keys: []string{ref.Key}}, nil
	}

	db := mm.Spec.Database
	switch {
	case db.IsUnmanaged():
		return DatabaseSource{}, DatabaseError("the database of Mattermost %q is unmanaged; set %s from a Secret in spec.mattermostEnv", mm.Name, coreDatasource)
	case db.IsExternal():
		return DatabaseSource{
			SecretName: db.External.Secret,
			Keys:       []string{coreDatasource, cmp.Or(db.External.ConnectionStringKey, database.DefaultConnectionStringKey)},
		}, nil
	default:
		return DatabaseSource{}, DatabaseError("Mattermost %q uses the operator-managed MySQL database; a plugin with database access needs an external PostgreSQL database", mm.Name)
	}
}

// Select picks the DSN's key in secret.
func (s DatabaseSource) Select(secret *corev1.Secret) (*DatabaseSecret, error) {
	selected := ""
	for _, key := range s.Keys {
		value, ok := secret.Data[key]
		if !ok {
			continue
		}
		if database.GetTypeFromConnectionString(string(bytes.TrimSpace(value))) == database.MySQLDatabase {
			return nil, DatabaseError("key %q of Secret %q is a MySQL connection string; plugins support only PostgreSQL", key, s.SecretName)
		}
		if selected == "" {
			if len(bytes.TrimSpace(value)) == 0 {
				return nil, DatabaseError("key %q of database Secret %q is empty", key, s.SecretName)
			}
			selected = key
		}
	}
	if selected == "" {
		return nil, DatabaseError("database Secret %q has none of the keys %q", s.SecretName, s.Keys)
	}
	return &DatabaseSecret{Name: s.SecretName, Key: selected, Version: secret.ResourceVersion}, nil
}

// RefusedDatabaseUse returns why the plugin must not run because of how it uses the database, or
// "" if nothing is wrong.
func RefusedDatabaseUse(p *mmv2alpha1.MattermostPlugin, mm *mmv1beta.Mattermost) (reason, message string) {
	if p.Spec.Database.Access == mmv2alpha1.PluginDatabaseAccessOwnTables {
		return ReasonDatabaseAccessNotSupported, "database.access own_tables is not supported yet; remove it, or use all_tables if you trust the plugin with all of Mattermost's data"
	}
	if p.RequiresDatabase() {
		return "", ""
	}
	source, err := CoreDatabaseSource(mm)
	if err != nil {
		return "", ""
	}
	if field := secretReference(p, source.SecretName); field != "" {
		return ReasonDatabaseSecretReferenced, fmt.Sprintf(
			"%s refers to Mattermost's database Secret %q, but the plugin has no database access; remove the reference or request database.access all_tables", field, source.SecretName)
	}
	return "", ""
}

// secretReference returns the field of p that puts the named Secret in the plugin pod, if any.
func secretReference(p *mmv2alpha1.MattermostPlugin, name string) string {
	switch {
	case slices.ContainsFunc(p.Spec.SecretRefs, func(ref corev1.LocalObjectReference) bool { return ref.Name == name }):
		return "spec.secretRefs"
	case slices.ContainsFunc(p.Spec.Env, func(env corev1.EnvVar) bool {
		return env.ValueFrom != nil && env.ValueFrom.SecretKeyRef != nil && env.ValueFrom.SecretKeyRef.Name == name
	}):
		return "spec.env"
	case p.Spec.TLS.Mode == mmv2alpha1.PluginTLSModeExistingSecret && p.Spec.TLS.ExistingSecret == name:
		return "spec.tls.existingSecret"
	}
	return ""
}

func (s *DatabaseSecret) volume() corev1.Volume {
	mode := secretFileMode
	return corev1.Volume{
		Name: databaseVolumeName,
		VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{
				SecretName:  s.Name,
				Items:       []corev1.KeyToPath{{Key: s.Key, Path: primaryDSNName}},
				DefaultMode: &mode,
			},
		},
	}
}

func (s *DatabaseSecret) volumeMount() corev1.VolumeMount {
	return corev1.VolumeMount{Name: databaseVolumeName, MountPath: MountPathDB, ReadOnly: true}
}

func (s *DatabaseSecret) env() []corev1.EnvVar {
	return []corev1.EnvVar{
		{Name: EnvPluginDBDSNFile, Value: PrimaryDSNFile},
		{Name: EnvPluginDBAccess, Value: string(mmv2alpha1.PluginDatabaseAccessAllTables)},
	}
}
