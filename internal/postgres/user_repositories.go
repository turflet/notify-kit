package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"

	domain "github.com/vishalyadav0987/notifykit/notification"
)

// ---------------------------------------------------------------- preferences

type PreferenceRepository struct{ db *sql.DB }

var _ domain.PreferenceRepository = (*PreferenceRepository)(nil)

func NewPreferenceRepository(db *sql.DB) *PreferenceRepository { return &PreferenceRepository{db: db} }

func (r *PreferenceRepository) GetPreferencesByUserID(ctx context.Context, projectID, userID string) ([]*domain.NotificationPreference, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT type, email_enabled, push_enabled, created_at, updated_at
		FROM notification_preferences WHERE project_id = $1 AND user_id = $2`, projectID, userID)
	if err != nil {
		return nil, fmt.Errorf("get preferences: %w", err)
	}
	defer rows.Close()

	var out []*domain.NotificationPreference
	for rows.Next() {
		p := &domain.NotificationPreference{ProjectID: projectID, UserID: userID}
		var t string
		if err := rows.Scan(&t, &p.EmailEnabled, &p.PushEnabled, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan preference: %w", err)
		}
		p.Type = domain.NotificationType(t)
		out = append(out, p)
	}
	return out, rows.Err()
}

func (r *PreferenceRepository) SavePreferences(ctx context.Context, prefs []*domain.NotificationPreference) error {
	if len(prefs) == 0 {
		return nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin preferences: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	for _, p := range prefs {
		if err := tx.QueryRowContext(ctx, `
			INSERT INTO notification_preferences (project_id, user_id, type, email_enabled, push_enabled)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (project_id, user_id, type) DO UPDATE
			SET email_enabled = EXCLUDED.email_enabled, push_enabled = EXCLUDED.push_enabled, updated_at = NOW()
			RETURNING created_at, updated_at`,
			p.ProjectID, p.UserID, string(p.Type), p.EmailEnabled, p.PushEnabled,
		).Scan(&p.CreatedAt, &p.UpdatedAt); err != nil {
			return fmt.Errorf("save preference %s: %w", p.Type, err)
		}
	}
	return tx.Commit()
}

// -------------------------------------------------------------------- devices

type DeviceRepository struct{ db *sql.DB }

var _ domain.DeviceRepository = (*DeviceRepository)(nil)

func NewDeviceRepository(db *sql.DB) *DeviceRepository { return &DeviceRepository{db: db} }

// RegisterDevice upserts by (project, token): a token re-registered by
// another user of the SAME project moves to that user.
func (r *DeviceRepository) RegisterDevice(ctx context.Context, d *domain.UserDevice) error {
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO user_devices (id, project_id, user_id, fcm_token, platform, is_active, last_used_at)
		VALUES ($1, $2, $3, $4, $5, TRUE, NOW())
		ON CONFLICT (project_id, fcm_token) DO UPDATE
		SET user_id = EXCLUDED.user_id, platform = EXCLUDED.platform, is_active = TRUE,
		    last_used_at = NOW(), updated_at = NOW()
		RETURNING id, is_active, last_used_at, created_at, updated_at`,
		uuid.NewString(), d.ProjectID, d.UserID, d.FCMToken, string(d.Platform),
	).Scan(&d.ID, &d.IsActive, &d.LastUsedAt, &d.CreatedAt, &d.UpdatedAt)
	if err != nil {
		return fmt.Errorf("register device: %w", err)
	}
	return nil
}

func (r *DeviceRepository) GetActiveDevicesByUserID(ctx context.Context, projectID, userID string) ([]*domain.UserDevice, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id, fcm_token, platform, is_active, last_used_at, created_at, updated_at
		FROM user_devices WHERE project_id = $1 AND user_id = $2 AND is_active
		ORDER BY updated_at DESC`, projectID, userID)
	if err != nil {
		return nil, fmt.Errorf("get devices: %w", err)
	}
	defer rows.Close()

	var out []*domain.UserDevice
	for rows.Next() {
		d := &domain.UserDevice{ProjectID: projectID, UserID: userID}
		var platform string
		if err := rows.Scan(&d.ID, &d.FCMToken, &platform, &d.IsActive, &d.LastUsedAt, &d.CreatedAt, &d.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan device: %w", err)
		}
		d.Platform = domain.DevicePlatform(platform)
		out = append(out, d)
	}
	return out, rows.Err()
}

func (r *DeviceRepository) DeactivateUserDevice(ctx context.Context, projectID, userID, deviceID string) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE user_devices SET is_active = FALSE, updated_at = NOW()
		WHERE project_id = $1 AND user_id = $2 AND id = $3 AND is_active`, projectID, userID, deviceID)
	if err != nil {
		return fmt.Errorf("deactivate device: %w", err)
	}
	return requireOne(res, domain.ErrDeviceNotFound)
}

func (r *DeviceRepository) DeactivateDeviceByToken(ctx context.Context, projectID, token string) error {
	if _, err := r.db.ExecContext(ctx, `
		UPDATE user_devices SET is_active = FALSE, updated_at = NOW()
		WHERE project_id = $1 AND fcm_token = $2 AND is_active`, projectID, token); err != nil {
		return fmt.Errorf("deactivate device by token: %w", err)
	}
	return nil
}

// ----------------------------------------------------------------- recipients

// RecipientRepository resolves eligible recipients from project_users,
// preferences and devices — never from a client database.
type RecipientRepository struct{ db *sql.DB }

var _ domain.RecipientRepository = (*RecipientRepository)(nil)

func NewRecipientRepository(db *sql.DB) *RecipientRepository { return &RecipientRepository{db: db} }

// eligibility: mandatory → always; stored preference → its flag;
// no row → ON unless the type's category is MARKETING (explicit opt-in).
const eligibilityJoin = `
	LEFT JOIN notification_preferences p
	       ON p.project_id = u.project_id AND p.user_id = u.external_user_id AND p.type = $2
	WHERE u.project_id = $1
	  AND ($3::boolean OR u.external_user_id = ANY($4::text[]))
	  AND ($5::boolean OR COALESCE(%s, $6::boolean))`

func eligibilityArgs(projectID string, def domain.TypeDefinition, userIDs []string) []any {
	all := userIDs == nil
	if userIDs == nil {
		userIDs = []string{}
	}
	return []any{projectID, string(def.Type), all, textArray(userIDs), def.Mandatory, def.Category != domain.CategoryMarketing}
}

func (r *RecipientRepository) EligibleEmailRecipients(ctx context.Context, projectID string, def domain.TypeDefinition, userIDs []string) (map[string]string, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT u.external_user_id, u.email FROM project_users u`+
		fmt.Sprintf(eligibilityJoin, "p.email_enabled")+`
		  AND u.email IS NOT NULL AND u.email <> ''`,
		eligibilityArgs(projectID, def, userIDs)...)
	if err != nil {
		return nil, fmt.Errorf("eligible email recipients: %w", err)
	}
	defer rows.Close()

	out := map[string]string{}
	for rows.Next() {
		var id, email string
		if err := rows.Scan(&id, &email); err != nil {
			return nil, err
		}
		out[id] = email
	}
	return out, rows.Err()
}

func (r *RecipientRepository) EligiblePushRecipients(ctx context.Context, projectID string, def domain.TypeDefinition, userIDs []string) (map[string][]string, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT u.external_user_id, d.fcm_token FROM project_users u
		JOIN user_devices d ON d.project_id = u.project_id AND d.user_id = u.external_user_id AND d.is_active`+
		fmt.Sprintf(eligibilityJoin, "p.push_enabled")+`
		ORDER BY u.external_user_id, d.updated_at DESC`,
		eligibilityArgs(projectID, def, userIDs)...)
	if err != nil {
		return nil, fmt.Errorf("eligible push recipients: %w", err)
	}
	defer rows.Close()

	out := map[string][]string{}
	for rows.Next() {
		var id, token string
		if err := rows.Scan(&id, &token); err != nil {
			return nil, err
		}
		out[id] = append(out[id], token)
	}
	return out, rows.Err()
}

// -------------------------------------------------------------- project users

type ProjectUserRepository struct{ db *sql.DB }

var _ domain.ProjectUserRepository = (*ProjectUserRepository)(nil)

func NewProjectUserRepository(db *sql.DB) *ProjectUserRepository {
	return &ProjectUserRepository{db: db}
}

// Upsert: provided (non-nil) fields overwrite, omitted (nil) fields keep
// the stored value. An empty string clears a field.
func (r *ProjectUserRepository) Upsert(ctx context.Context, users []*domain.ProjectUser) error {
	if len(users) == 0 {
		return nil
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin user upsert: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	for _, u := range users {
		var meta *string
		if u.Metadata != nil {
			b, err := json.Marshal(u.Metadata)
			if err != nil {
				return err
			}
			s := string(b)
			meta = &s
		}
		if err := tx.QueryRowContext(ctx, `
			INSERT INTO project_users (project_id, external_user_id, email, name, locale, metadata)
			VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), NULLIF($5, ''), COALESCE($6::jsonb, '{}'::jsonb))
			ON CONFLICT (project_id, external_user_id) DO UPDATE SET
			  email    = CASE WHEN $3::text IS NULL THEN project_users.email  ELSE NULLIF($3, '') END,
			  name     = CASE WHEN $4::text IS NULL THEN project_users.name   ELSE NULLIF($4, '') END,
			  locale   = CASE WHEN $5::text IS NULL THEN project_users.locale ELSE NULLIF($5, '') END,
			  metadata = COALESCE($6::jsonb, project_users.metadata),
			  updated_at = NOW()
			RETURNING created_at, updated_at`,
			u.ProjectID, u.ExternalUserID, u.Email, u.Name, u.Locale, meta,
		).Scan(&u.CreatedAt, &u.UpdatedAt); err != nil {
			return fmt.Errorf("upsert user: %w", err)
		}
	}
	return tx.Commit()
}

func (r *ProjectUserRepository) Get(ctx context.Context, projectID, id string) (*domain.ProjectUser, error) {
	u := &domain.ProjectUser{ProjectID: projectID, ExternalUserID: id}
	var email, name, locale sql.NullString
	var meta []byte
	err := r.db.QueryRowContext(ctx, `
		SELECT email, name, locale, metadata, created_at, updated_at
		FROM project_users WHERE project_id = $1 AND external_user_id = $2`, projectID, id,
	).Scan(&email, &name, &locale, &meta, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrUserNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get user: %w", err)
	}
	str := func(s sql.NullString) *string {
		v := s.String
		return &v
	}
	u.Email, u.Name, u.Locale = str(email), str(name), str(locale)
	if err := json.Unmarshal(meta, &u.Metadata); err != nil {
		return nil, err
	}
	return u, nil
}

// Delete removes recipient data in one transaction. Deliveries are kept
// for audit with the recipient anonymised; pending ones are cancelled.
func (r *ProjectUserRepository) Delete(ctx context.Context, projectID, id string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin user delete: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	var touched int64
	for _, q := range []string{
		`DELETE FROM project_users WHERE project_id = $1 AND external_user_id = $2`,
		`DELETE FROM user_notifications WHERE project_id = $1 AND user_id = $2`,
		`DELETE FROM notification_preferences WHERE project_id = $1 AND user_id = $2`,
		`DELETE FROM user_devices WHERE project_id = $1 AND user_id = $2`,
		`UPDATE notification_deliveries
		    SET status = CASE WHEN status IN ('PENDING', 'RETRYING') THEN 'CANCELLED' ELSE status END,
		        next_retry_at = CASE WHEN status IN ('PENDING', 'RETRYING') THEN NULL ELSE next_retry_at END,
		        recipient = '[deleted]', updated_at = NOW()
		  WHERE project_id = $1 AND user_id = $2 AND status <> 'PROCESSING' AND recipient <> '[deleted]'`,
	} {
		res, err := tx.ExecContext(ctx, q, projectID, id)
		if err != nil {
			return fmt.Errorf("delete user data: %w", err)
		}
		n, _ := res.RowsAffected()
		touched += n
	}
	if touched == 0 {
		return domain.ErrUserNotFound
	}
	return tx.Commit()
}
