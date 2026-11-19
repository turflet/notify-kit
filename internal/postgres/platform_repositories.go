package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	domain "github.com/vishalyadav0987/notifykit/notification"
)

// ErrSlugTaken is returned when a project slug already exists.
var ErrSlugTaken = errors.New("project slug already exists")

// ------------------------------------------------------------------ projects

type ProjectRepository struct{ db *sql.DB }

var _ domain.ProjectRepository = (*ProjectRepository)(nil)

func NewProjectRepository(db *sql.DB) *ProjectRepository { return &ProjectRepository{db: db} }

const projectColumns = `id, slug, name, status, metadata, created_at, updated_at`

func scanProject(row rowScanner) (*domain.Project, error) {
	p := &domain.Project{}
	var status string
	var meta []byte
	if err := row.Scan(&p.ID, &p.Slug, &p.Name, &status, &meta, &p.CreatedAt, &p.UpdatedAt); err != nil {
		return nil, err
	}
	p.Status = domain.ProjectStatus(status)
	if err := json.Unmarshal(meta, &p.Metadata); err != nil {
		return nil, err
	}
	return p, nil
}

func (r *ProjectRepository) Create(ctx context.Context, p *domain.Project) error {
	meta, err := jsonParam(p.Metadata, "{}")
	if err != nil {
		return err
	}
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO projects (id, slug, name, status, metadata) VALUES ($1, $2, $3, $4, $5::jsonb)
		ON CONFLICT (slug) DO NOTHING`, p.ID, p.Slug, p.Name, p.Status, meta)
	if err != nil {
		return fmt.Errorf("create project: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrSlugTaken
	}
	created, err := r.Get(ctx, p.ID)
	if err != nil {
		return err
	}
	*p = *created
	return nil
}

func (r *ProjectRepository) Get(ctx context.Context, id string) (*domain.Project, error) {
	p, err := scanProject(r.db.QueryRowContext(ctx, `SELECT `+projectColumns+` FROM projects WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrProjectNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get project: %w", err)
	}
	return p, nil
}

func (r *ProjectRepository) List(ctx context.Context, limit, offset int) ([]*domain.Project, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+projectColumns+` FROM projects ORDER BY created_at, id LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	defer rows.Close()
	out := []*domain.Project{}
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (r *ProjectRepository) UpdateStatus(ctx context.Context, id string, status domain.ProjectStatus) (*domain.Project, error) {
	p, err := scanProject(r.db.QueryRowContext(ctx, `
		UPDATE projects SET status = $2, updated_at = NOW() WHERE id = $1 RETURNING `+projectColumns, id, status))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrProjectNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("update project status: %w", err)
	}
	return p, nil
}

// ------------------------------------------------------------------- API keys

type APIKeyRepository struct{ db *sql.DB }

var _ domain.APIKeyRepository = (*APIKeyRepository)(nil)

func NewAPIKeyRepository(db *sql.DB) *APIKeyRepository { return &APIKeyRepository{db: db} }

const apiKeyColumns = `k.id, k.project_id, k.name, k.key_prefix, k.key_last4, k.key_hash, k.scopes::text,
	k.environment, k.expires_at, k.last_used_at, k.revoked_at, COALESCE(k.rotated_from_key_id, ''),
	k.created_by, k.created_at`

func scanAPIKey(row rowScanner, extra ...any) (*domain.APIKey, error) {
	k := &domain.APIKey{}
	var scopes string
	var exp, used, revoked sql.NullTime
	dest := append([]any{&k.ID, &k.ProjectID, &k.Name, &k.Prefix, &k.Last4, &k.Hash, &scopes,
		&k.Environment, &exp, &used, &revoked, &k.RotatedFromKeyID, &k.CreatedBy, &k.CreatedAt}, extra...)
	if err := row.Scan(dest...); err != nil {
		return nil, err
	}
	for _, s := range parseTextArray(scopes) {
		k.Scopes = append(k.Scopes, domain.Scope(s))
	}
	k.ExpiresAt, k.LastUsedAt, k.RevokedAt = nullTime(exp), nullTime(used), nullTime(revoked)
	return k, nil
}

func (r *APIKeyRepository) Create(ctx context.Context, k *domain.APIKey) error {
	scopes := make([]string, len(k.Scopes))
	for i, s := range k.Scopes {
		scopes[i] = string(s)
	}
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO project_api_keys (id, project_id, name, key_prefix, key_last4, key_hash, scopes,
		                              environment, expires_at, rotated_from_key_id, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7::text[], $8, $9, NULLIF($10, ''), $11)
		RETURNING created_at`,
		k.ID, k.ProjectID, k.Name, k.Prefix, k.Last4, k.Hash, textArray(scopes),
		k.Environment, k.ExpiresAt, k.RotatedFromKeyID, k.CreatedBy,
	).Scan(&k.CreatedAt)
	if err != nil {
		return fmt.Errorf("create api key: %w", err)
	}
	return nil
}

func (r *APIKeyRepository) FindByHash(ctx context.Context, hash []byte) (*domain.APIKey, *domain.Project, error) {
	p := &domain.Project{}
	var status string
	k, err := scanAPIKey(r.db.QueryRowContext(ctx, `
		SELECT `+apiKeyColumns+`, p.slug, p.status
		FROM project_api_keys k JOIN projects p ON p.id = k.project_id
		WHERE k.key_hash = $1`, hash), &p.Slug, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, domain.ErrAPIKeyNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("find api key: %w", err)
	}
	p.ID, p.Status = k.ProjectID, domain.ProjectStatus(status)
	return k, p, nil
}

func (r *APIKeyRepository) List(ctx context.Context, projectID string) ([]*domain.APIKey, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+apiKeyColumns+` FROM project_api_keys k
		WHERE k.project_id = $1 ORDER BY k.created_at DESC, k.id`, projectID)
	if err != nil {
		return nil, fmt.Errorf("list api keys: %w", err)
	}
	defer rows.Close()
	out := []*domain.APIKey{}
	for rows.Next() {
		k, err := scanAPIKey(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (r *APIKeyRepository) Get(ctx context.Context, projectID, keyID string) (*domain.APIKey, error) {
	k, err := scanAPIKey(r.db.QueryRowContext(ctx, `SELECT `+apiKeyColumns+` FROM project_api_keys k
		WHERE k.project_id = $1 AND k.id = $2`, projectID, keyID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrAPIKeyNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get api key: %w", err)
	}
	return k, nil
}

func (r *APIKeyRepository) Revoke(ctx context.Context, projectID, keyID string, at time.Time) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE project_api_keys
		SET revoked_at = CASE WHEN revoked_at IS NULL OR revoked_at > $3 THEN $3 ELSE revoked_at END
		WHERE project_id = $1 AND id = $2`, projectID, keyID, at.UTC())
	if err != nil {
		return fmt.Errorf("revoke api key: %w", err)
	}
	return requireOne(res, domain.ErrAPIKeyNotFound)
}

// TouchLastUsed writes at most once a minute per key.
func (r *APIKeyRepository) TouchLastUsed(ctx context.Context, keyID string, at time.Time) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE project_api_keys SET last_used_at = $2
		WHERE id = $1 AND (last_used_at IS NULL OR last_used_at < $2::timestamptz - INTERVAL '1 minute')`, keyID, at.UTC())
	return err
}

// ---------------------------------------------------------------------- types

type TypeRepository struct{ db *sql.DB }

var _ domain.TypeRepository = (*TypeRepository)(nil)

func NewTypeRepository(db *sql.DB) *TypeRepository { return &TypeRepository{db: db} }

func (r *TypeRepository) Get(ctx context.Context, projectID string) (domain.TypeSet, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT type, category, mandatory FROM project_notification_types
		WHERE project_id = $1 ORDER BY created_at, type`, projectID)
	if err != nil {
		return domain.TypeSet{}, fmt.Errorf("get types: %w", err)
	}
	defer rows.Close()

	var defs []domain.TypeDefinition
	for rows.Next() {
		var d domain.TypeDefinition
		var t, c string
		if err := rows.Scan(&t, &c, &d.Mandatory); err != nil {
			return domain.TypeSet{}, err
		}
		d.Type, d.Category = domain.NotificationType(t), domain.TypeCategory(c)
		defs = append(defs, d)
	}
	if err := rows.Err(); err != nil {
		return domain.TypeSet{}, err
	}
	if len(defs) == 0 {
		return domain.DefaultTypeSet(), nil
	}
	return domain.NewTypeSet(defs)
}

func (r *TypeRepository) Replace(ctx context.Context, projectID string, types domain.TypeSet) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck

	if _, err := tx.ExecContext(ctx, `DELETE FROM project_notification_types WHERE project_id = $1`, projectID); err != nil {
		return fmt.Errorf("replace types: %w", err)
	}
	base := time.Now().UTC()
	for i, d := range types.Definitions() {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO project_notification_types (project_id, type, category, mandatory, created_at)
			VALUES ($1, $2, $3, $4, $5)`,
			projectID, string(d.Type), string(d.Category), d.Mandatory, base.Add(time.Duration(i)*time.Microsecond)); err != nil {
			return fmt.Errorf("insert type %s: %w", d.Type, err)
		}
	}
	return tx.Commit()
}

// ---------------------------------------------------------- provider configs

type ProviderConfigRepository struct{ db *sql.DB }

var _ domain.ProviderConfigRepository = (*ProviderConfigRepository)(nil)

func NewProviderConfigRepository(db *sql.DB) *ProviderConfigRepository {
	return &ProviderConfigRepository{db: db}
}

const providerColumns = `id, project_id, channel, provider, config, encrypted_credentials, encryption_key_version,
	credentials_hint, enabled, verification_status, COALESCE(verification_error, ''), verified_at, version,
	created_at, updated_at`

func scanProviderConfig(row rowScanner) (*domain.ProviderConfig, error) {
	c := &domain.ProviderConfig{}
	var channel, provider, status string
	var cfg []byte
	var verified sql.NullTime
	if err := row.Scan(&c.ID, &c.ProjectID, &channel, &provider, &cfg, &c.EncryptedCredentials,
		&c.EncryptionKeyVersion, &c.CredentialsHint, &c.Enabled, &status, &c.VerificationError,
		&verified, &c.Version, &c.CreatedAt, &c.UpdatedAt); err != nil {
		return nil, err
	}
	c.Channel, c.Provider = domain.NotificationChannel(channel), domain.ProviderType(provider)
	c.VerificationStatus, c.VerifiedAt = domain.VerificationStatus(status), nullTime(verified)
	if err := json.Unmarshal(cfg, &c.Config); err != nil {
		return nil, err
	}
	return c, nil
}

func (r *ProviderConfigRepository) Get(ctx context.Context, projectID string, channel domain.NotificationChannel) (*domain.ProviderConfig, error) {
	c, err := scanProviderConfig(r.db.QueryRowContext(ctx, `SELECT `+providerColumns+`
		FROM project_provider_configs WHERE project_id = $1 AND channel = $2`, projectID, channel))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrProviderNotConfigured
	}
	if err != nil {
		return nil, fmt.Errorf("get provider config: %w", err)
	}
	return c, nil
}

func (r *ProviderConfigRepository) queryConfigs(ctx context.Context, q string, args ...any) ([]*domain.ProviderConfig, error) {
	rows, err := r.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list provider configs: %w", err)
	}
	defer rows.Close()
	out := []*domain.ProviderConfig{}
	for rows.Next() {
		c, err := scanProviderConfig(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (r *ProviderConfigRepository) List(ctx context.Context, projectID string) ([]*domain.ProviderConfig, error) {
	return r.queryConfigs(ctx, `SELECT `+providerColumns+` FROM project_provider_configs
		WHERE project_id = $1 ORDER BY channel`, projectID)
}

func (r *ProviderConfigRepository) ListByKeyVersionBelow(ctx context.Context, version int) ([]*domain.ProviderConfig, error) {
	return r.queryConfigs(ctx, `SELECT `+providerColumns+` FROM project_provider_configs
		WHERE encryption_key_version < $1 ORDER BY id`, version)
}

// Upsert replaces the channel's config; version increments on update and
// verification resets to UNVERIFIED.
func (r *ProviderConfigRepository) Upsert(ctx context.Context, c *domain.ProviderConfig) error {
	cfg, err := jsonParam(c.Config, "{}")
	if err != nil {
		return err
	}
	if c.ID == "" {
		c.ID = uuid.NewString()
	}
	updated, err := scanProviderConfig(r.db.QueryRowContext(ctx, `
		INSERT INTO project_provider_configs (id, project_id, channel, provider, config, encrypted_credentials,
		                                      encryption_key_version, credentials_hint, enabled)
		VALUES ($1, $2, $3, $4, $5::jsonb, $6, $7, $8, $9)
		ON CONFLICT (project_id, channel) DO UPDATE SET
		  provider = EXCLUDED.provider, config = EXCLUDED.config,
		  encrypted_credentials = EXCLUDED.encrypted_credentials,
		  encryption_key_version = EXCLUDED.encryption_key_version,
		  credentials_hint = EXCLUDED.credentials_hint, enabled = EXCLUDED.enabled,
		  verification_status = 'UNVERIFIED', verification_error = NULL, verified_at = NULL,
		  version = project_provider_configs.version + 1, updated_at = NOW()
		RETURNING `+providerColumns,
		c.ID, c.ProjectID, c.Channel, c.Provider, cfg, c.EncryptedCredentials,
		c.EncryptionKeyVersion, c.CredentialsHint, c.Enabled))
	if err != nil {
		return fmt.Errorf("upsert provider config: %w", err)
	}
	*c = *updated
	return nil
}

func (r *ProviderConfigRepository) SetVerification(ctx context.Context, projectID string, channel domain.NotificationChannel, version int, status domain.VerificationStatus, errMsg string) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE project_provider_configs
		SET verification_status = $4::text, verification_error = NULLIF($5::text, ''),
		    verified_at = CASE WHEN $4::text = 'VERIFIED' THEN NOW() ELSE NULL END, updated_at = NOW()
		WHERE project_id = $1 AND channel = $2 AND version = $3`,
		projectID, channel, version, string(status), truncate(errMsg, 500))
	return err
}

func (r *ProviderConfigRepository) Delete(ctx context.Context, projectID string, channel domain.NotificationChannel) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM project_provider_configs WHERE project_id = $1 AND channel = $2`, projectID, channel)
	if err != nil {
		return fmt.Errorf("delete provider config: %w", err)
	}
	return requireOne(res, domain.ErrProviderNotConfigured)
}

// UpdateCiphertext re-encrypts without bumping version (same credentials).
func (r *ProviderConfigRepository) UpdateCiphertext(ctx context.Context, id string, ciphertext []byte, keyVersion int) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE project_provider_configs SET encrypted_credentials = $2, encryption_key_version = $3, updated_at = NOW()
		WHERE id = $1`, id, ciphertext, keyVersion)
	return err
}

// ---------------------------------------------------------------------- audit

type AuditRepository struct{ db *sql.DB }

var _ domain.AuditRepository = (*AuditRepository)(nil)

func NewAuditRepository(db *sql.DB) *AuditRepository { return &AuditRepository{db: db} }

func (r *AuditRepository) Record(ctx context.Context, e domain.AuditEntry) error {
	meta, err := jsonParam(e.Metadata, "{}")
	if err != nil {
		return err
	}
	var project any
	if e.ProjectID != "" {
		project = e.ProjectID
	}
	_, err = r.db.ExecContext(ctx, `
		INSERT INTO audit_logs (id, project_id, actor, action, target_type, target_id, metadata, request_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, NULLIF($8, ''))`,
		uuid.NewString(), project, e.Actor, e.Action, e.TargetType, e.TargetID, meta, e.RequestID)
	if err != nil {
		return fmt.Errorf("record audit: %w", err)
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}
