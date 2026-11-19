package notification

import (
	"encoding/json"
	"errors"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrUserNotFound    = errors.New("user not found")
	ErrInvalidUserID   = errors.New("external_user_id must be 1-191 characters")
	ErrInvalidEmail    = errors.New("invalid email address")
	ErrMetadataTooBig  = errors.New("metadata must be a JSON object of at most 8 KiB")
	ErrInvalidUserName = errors.New("name must be at most 200 characters")
)

// MaxUserMetadataBytes bounds ProjectUser.Metadata.
const MaxUserMetadataBytes = 8 << 10

// ProjectUser is a recipient known to NotifyKit, identified by
// (ProjectID, ExternalUserID). NotifyKit never reads client databases:
// clients sync users (PUT /users/{id}) or send snapshots with each request.
type ProjectUser struct {
	ProjectID      string
	ExternalUserID string
	Email          *string // nil = keep stored value on upsert
	Name           *string
	Locale         *string
	Metadata       map[string]any // nil = keep stored value on upsert
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// ValidExternalUserID reports whether id is acceptable.
func ValidExternalUserID(id string) bool {
	return id != "" && utf8.RuneCountInString(id) <= 191 && !strings.ContainsAny(id, "\x00\r\n")
}

// Validate checks bounds and formats.
func (u *ProjectUser) Validate() error {
	if !ValidExternalUserID(u.ExternalUserID) {
		return ErrInvalidUserID
	}

	if u.Email != nil && *u.Email != "" {
		addr, err := mail.ParseAddress(*u.Email)
		if err != nil || addr.Address != *u.Email || strings.ContainsAny(*u.Email, "\r\n") || len(*u.Email) > 254 {
			return ErrInvalidEmail
		}
	}

	if u.Name != nil && utf8.RuneCountInString(*u.Name) > 200 {
		return ErrInvalidUserName
	}

	if u.Locale != nil && len(*u.Locale) > 20 {
		return errors.New("locale must be at most 20 characters")
	}

	if u.Metadata != nil {
		raw, err := json.Marshal(u.Metadata)
		if err != nil || len(raw) > MaxUserMetadataBytes {
			return ErrMetadataTooBig
		}
	}

	return nil
}
