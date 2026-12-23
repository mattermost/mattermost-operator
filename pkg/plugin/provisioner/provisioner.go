// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package provisioner

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/lib/pq"
	corev1 "k8s.io/api/core/v1"
	k8sErrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
	pluginres "github.com/mattermost/mattermost-operator/pkg/plugin"
)

const (
	scramIterations   = 4096
	defaultConnLimit  = 10
	primaryDSNSecKey  = "primary.dsn"
	generatedPassSize = 32
)

var pgSlugPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,19}$`)

// Config holds the MM_PROVISION_* inputs injected by BuildProvisionerActionJob.
type Config struct {
	Action          string
	Slot            string
	PluginID        string
	PGSlug          string
	DBAccess        mmv2alpha1.PluginDatabaseAccess
	OwnSchema       bool // false for v1 plugins, whose tables are in Core's schema
	TargetSecret    string
	TargetNamespace string
	MaxOpenConns    int
	CoreDBDSN       string
}

// ConfigFromEnv loads and validates Config from MM_PROVISION_* environment variables.
func ConfigFromEnv() (Config, error) {
	maxConns := defaultConnLimit
	if raw := strings.TrimSpace(os.Getenv("MM_PROVISION_MAX_OPEN_CONNS")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			return Config{}, fmt.Errorf("invalid MM_PROVISION_MAX_OPEN_CONNS %q: %w", raw, err)
		}
		if n > 0 {
			maxConns = n
		}
	}

	env := func(key string) string { return strings.TrimSpace(os.Getenv(key)) }
	ownSchema, err := strconv.ParseBool(env("MM_PROVISION_OWN_SCHEMA"))
	if err != nil {
		return Config{}, fmt.Errorf("invalid MM_PROVISION_OWN_SCHEMA: %w", err)
	}
	cfg := Config{
		Action:          env("MM_PROVISION_ACTION"),
		Slot:            env("MM_PROVISION_SLOT"),
		PluginID:        env("MM_PROVISION_PLUGIN_ID"),
		PGSlug:          env("MM_PROVISION_PG_SLUG"),
		DBAccess:        mmv2alpha1.PluginDatabaseAccess(env("MM_PROVISION_DB_ACCESS")),
		OwnSchema:       ownSchema,
		TargetSecret:    env("MM_PROVISION_TARGET_SECRET"),
		TargetNamespace: env("MM_PROVISION_TARGET_NAMESPACE"),
		MaxOpenConns:    maxConns,
		CoreDBDSN:       env("MM_PROVISION_CORE_DB_DSN"),
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate rejects bad identifiers before anything touches Postgres or Kubernetes.
func (c Config) Validate() error {
	switch c.Action {
	case pluginres.ProvisionerActionEnsure, pluginres.ProvisionerActionRotate, pluginres.ProvisionerActionDisable:
	default:
		return fmt.Errorf("unsupported MM_PROVISION_ACTION %q (expected ensure, rotate, or disable)", c.Action)
	}
	if c.Slot != "a" && c.Slot != "b" {
		return fmt.Errorf("invalid MM_PROVISION_SLOT %q (expected a or b)", c.Slot)
	}
	if !pgSlugPattern.MatchString(c.PGSlug) {
		return fmt.Errorf("invalid MM_PROVISION_PG_SLUG %q", c.PGSlug)
	}
	switch c.DBAccess {
	case mmv2alpha1.PluginDatabaseAccessOwnTables:
		if !c.OwnSchema {
			return errors.New("MM_PROVISION_DB_ACCESS own_tables requires MM_PROVISION_OWN_SCHEMA=true")
		}
	case mmv2alpha1.PluginDatabaseAccessAllTables:
	default:
		return fmt.Errorf("unsupported MM_PROVISION_DB_ACCESS %q (expected own_tables or all_tables)", c.DBAccess)
	}
	if c.CoreDBDSN == "" {
		return errors.New("MM_PROVISION_CORE_DB_DSN is required")
	}
	if c.Action != pluginres.ProvisionerActionDisable {
		if c.TargetSecret == "" || c.TargetNamespace == "" {
			return errors.New("MM_PROVISION_TARGET_SECRET and MM_PROVISION_TARGET_NAMESPACE are required")
		}
	}
	return nil
}

// Gatekeeper abstracts the mm_provision SQL calls and role adoption for testability.
type Gatekeeper interface {
	Ensure(ctx context.Context, slug string, connLimit int, ownSchema bool) (ownerRole string, err error)
	// GrantPrivileged returns the role that the plugin's logins must adopt.
	GrantPrivileged(ctx context.Context, slug string) (role string, err error)
	// RevokePrivileged does nothing if the plugin does not have Core's role.
	RevokePrivileged(ctx context.Context, slug, ownerRole string) error
	SetLogin(ctx context.Context, slug, slot, scramVerifier string, connLimit int) (loginRole string, err error)
	DisableLogin(ctx context.Context, slug, slot string) error
	AdoptLoginRole(ctx context.Context, loginDSN, role string) error
}

// SecretWriter persists the provisioned primary.dsn into the plugin's K8s Secret.
type SecretWriter interface {
	UpsertDSN(ctx context.Context, namespace, name, primaryDSN string) error
}

// Run executes a single gatekeeper action (ensure, rotate, or disable).
func Run(ctx context.Context, cfg Config, gk Gatekeeper, secrets SecretWriter) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	connLimit := cfg.MaxOpenConns
	if connLimit <= 0 {
		connLimit = defaultConnLimit
	}

	if cfg.Action == pluginres.ProvisionerActionDisable {
		return gk.DisableLogin(ctx, cfg.PGSlug, cfg.Slot)
	}

	ownerRole, err := gk.Ensure(ctx, cfg.PGSlug, connLimit, cfg.OwnSchema)
	if err != nil {
		return fmt.Errorf("mm_provision.plugin_ensure: %w", err)
	}
	// Rotation grants again too, because each new login must adopt the role that the grant returns.
	role := ownerRole
	if cfg.DBAccess == mmv2alpha1.PluginDatabaseAccessAllTables {
		if role, err = gk.GrantPrivileged(ctx, cfg.PGSlug); err != nil {
			return fmt.Errorf("mm_provision.plugin_grant_privileged: %w", err)
		}
	} else if err = gk.RevokePrivileged(ctx, cfg.PGSlug, ownerRole); err != nil {
		return fmt.Errorf("mm_provision.plugin_revoke_privileged: %w", err)
	}

	password, err := generatePassword()
	if err != nil {
		return fmt.Errorf("generate login password: %w", err)
	}
	verifier, err := SCRAMSHA256Verifier(password)
	if err != nil {
		return fmt.Errorf("compute SCRAM-SHA-256 verifier: %w", err)
	}

	loginRole, err := gk.SetLogin(ctx, cfg.PGSlug, cfg.Slot, verifier, connLimit)
	if err != nil {
		return fmt.Errorf("mm_provision.plugin_set_login: %w", err)
	}

	loginDSN, err := ReplaceDSNCredentials(cfg.CoreDBDSN, loginRole, password)
	if err != nil {
		return fmt.Errorf("build plugin login DSN: %w", err)
	}

	if err := gk.AdoptLoginRole(ctx, loginDSN, role); err != nil {
		return fmt.Errorf("adopt login role: %w", err)
	}

	if err := secrets.UpsertDSN(ctx, cfg.TargetNamespace, cfg.TargetSecret, loginDSN); err != nil {
		return fmt.Errorf("upsert target DB secret %s/%s: %w", cfg.TargetNamespace, cfg.TargetSecret, err)
	}
	return nil
}

// SCRAMSHA256Verifier computes a PostgreSQL SCRAM-SHA-256 verifier matching Core's dbprov.SCRAMSHA256Verifier.
func SCRAMSHA256Verifier(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	salted, err := pbkdf2.Key(sha256.New, password, salt, scramIterations, sha256.Size)
	if err != nil {
		return "", err
	}

	clientMAC := hmac.New(sha256.New, salted)
	clientMAC.Write([]byte("Client Key"))
	storedKey := sha256.Sum256(clientMAC.Sum(nil))

	serverMAC := hmac.New(sha256.New, salted)
	serverMAC.Write([]byte("Server Key"))
	serverKey := serverMAC.Sum(nil)

	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s",
		scramIterations,
		base64.StdEncoding.EncodeToString(salt),
		base64.StdEncoding.EncodeToString(storedKey[:]),
		base64.StdEncoding.EncodeToString(serverKey),
	), nil
}

func generatePassword() (string, error) {
	buf := make([]byte, generatedPassSize)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// ReplaceDSNCredentials substitutes the username and password in a postgres:// URI.
func ReplaceDSNCredentials(coreDSN, username, password string) (string, error) {
	u, err := url.Parse(coreDSN)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Host == "" {
		return "", fmt.Errorf("expected postgres:// or postgresql:// URI")
	}
	u.User = url.UserPassword(username, password)
	return u.String(), nil
}

// PostgresGatekeeper executes mm_provision gatekeeper functions against PostgreSQL.
type PostgresGatekeeper struct {
	db *sql.DB
}

func NewPostgresGatekeeper(db *sql.DB) *PostgresGatekeeper {
	return &PostgresGatekeeper{db: db}
}

func (g *PostgresGatekeeper) Ensure(ctx context.Context, slug string, connLimit int, ownSchema bool) (string, error) {
	var ownerRole string
	err := g.db.QueryRowContext(ctx, `SELECT mm_provision.plugin_ensure($1, $2, p_own_schema => $3)`, slug, connLimit, ownSchema).Scan(&ownerRole)
	return ownerRole, err
}

func (g *PostgresGatekeeper) GrantPrivileged(ctx context.Context, slug string) (string, error) {
	var role string
	if err := g.db.QueryRowContext(ctx, `SELECT mm_provision.plugin_grant_privileged($1)`, slug).Scan(&role); err != nil {
		return "", err
	}
	if role == "" {
		return "", errors.New("no role returned; run Core's current mm_provision_bootstrap.sql again")
	}
	return role, nil
}

func (g *PostgresGatekeeper) RevokePrivileged(ctx context.Context, slug, ownerRole string) error {
	// The owner role is a member of no role but Core's.
	var granted bool
	if err := g.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM pg_auth_members m JOIN pg_roles r ON r.oid = m.member WHERE r.rolname = $1)`,
		ownerRole,
	).Scan(&granted); err != nil || !granted {
		return err
	}
	_, err := g.db.ExecContext(ctx, `SELECT mm_provision.plugin_revoke_privileged($1)`, slug)
	return err
}

func (g *PostgresGatekeeper) SetLogin(ctx context.Context, slug, slot, scramVerifier string, connLimit int) (string, error) {
	var loginRole string
	err := g.db.QueryRowContext(ctx,
		`SELECT mm_provision.plugin_set_login($1, $2, $3, $4)`,
		slug, slot, scramVerifier, connLimit,
	).Scan(&loginRole)
	return loginRole, err
}

func (g *PostgresGatekeeper) DisableLogin(ctx context.Context, slug, slot string) error {
	_, err := g.db.ExecContext(ctx, `SELECT mm_provision.plugin_disable_login($1, $2)`, slug, slot)
	return err
}

// AdoptLoginRole binds the login role to role in the current database and verifies
// on a fresh connection that current_user resolves to role (matching Core's dbprov.AdoptLoginRole).
func (g *PostgresGatekeeper) AdoptLoginRole(ctx context.Context, loginDSN, role string) error {
	db, err := sql.Open("postgres", loginDSN)
	if err != nil {
		return err
	}
	defer db.Close()

	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	// RESET ROLE would go back to the role adopted before.
	if _, execErr := conn.ExecContext(ctx, `SET ROLE NONE`); execErr != nil {
		return execErr
	}
	if _, execErr := conn.ExecContext(ctx, `SET default_transaction_read_only = off`); execErr != nil {
		return execErr
	}
	var dbName string
	if scanErr := conn.QueryRowContext(ctx, `SELECT current_database()`).Scan(&dbName); scanErr != nil {
		return scanErr
	}
	if _, execErr := conn.ExecContext(ctx, fmt.Sprintf(
		`ALTER ROLE CURRENT_USER IN DATABASE %s SET role = %s`,
		pq.QuoteIdentifier(dbName),
		pq.QuoteIdentifier(role),
	)); execErr != nil {
		return execErr
	}
	_ = conn.Close()

	verifyDB, err := sql.Open("postgres", loginDSN)
	if err != nil {
		return err
	}
	defer verifyDB.Close()

	var curUser string
	if err := verifyDB.QueryRowContext(ctx, `SELECT current_user`).Scan(&curUser); err != nil {
		return err
	}
	if curUser != role {
		return fmt.Errorf("adopt verification failed: current_user=%q expected=%q", curUser, role)
	}
	return nil
}

// K8sSecretWriter writes primary.dsn to the plugin's Kubernetes Secret using in-cluster config.
type K8sSecretWriter struct {
	clientset kubernetes.Interface
}

func NewInClusterSecretWriter() (*K8sSecretWriter, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("load in-cluster kubeconfig: %w", err)
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("create kubernetes client: %w", err)
	}
	return &K8sSecretWriter{clientset: cs}, nil
}

func (w *K8sSecretWriter) UpsertDSN(ctx context.Context, namespace, name, primaryDSN string) error {
	secretsClient := w.clientset.CoreV1().Secrets(namespace)
	existing, err := secretsClient.Get(ctx, name, metav1.GetOptions{})
	if err == nil {
		if existing.Data == nil {
			existing.Data = map[string][]byte{}
		}
		existing.Data[primaryDSNSecKey] = []byte(primaryDSN)
		_, err = secretsClient.Update(ctx, existing, metav1.UpdateOptions{})
		return err
	}
	if !k8sErrors.IsNotFound(err) {
		return err
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			primaryDSNSecKey: []byte(primaryDSN),
		},
	}
	_, err = secretsClient.Create(ctx, secret, metav1.CreateOptions{})
	return err
}
