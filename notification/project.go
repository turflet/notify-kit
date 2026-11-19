package notification

import (
	"errors"
	"regexp"
	"slices"
	"time"
)

var (
	ErrProjectNotFound  = errors.New("project not found")
	ErrProjectSuspended = errors.New("project is suspended")
	ErrAPIKeyNotFound   = errors.New("api key not found")
	ErrInvalidSlug      = errors.New("slug must be 2-63 chars: lowercase letters, digits and '-'")
)

type ProjectStatus string

const (
	ProjectActive    ProjectStatus = "ACTIVE"
	ProjectSuspended ProjectStatus = "SUSPENDED"
)

// Project is one tenant: one consuming application.
type Project struct {
	ID        string
	Slug      string
	Name      string
	Status    ProjectStatus
	Metadata  map[string]any
	CreatedAt time.Time
	UpdatedAt time.Time
}

var slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)

// ValidSlug reports whether slug is a valid project slug.
func ValidSlug(slug string) bool { return slugPattern.MatchString(slug) }

// Scope is one permission an API key may hold.
type Scope string

// Project data-plane scopes.
const (
	ScopeNotificationsSend Scope = "notifications:send"
	ScopeNotificationsRead Scope = "notifications:read"
	ScopeUsersWrite        Scope = "users:write"
	ScopeInboxRead         Scope = "inbox:read"
	ScopeInboxWrite        Scope = "inbox:write"
	ScopeDevicesWrite      Scope = "devices:write"
	ScopePreferencesRead   Scope = "preferences:read"
	ScopePreferencesWrite  Scope = "preferences:write"
)

// Management scopes. Never give them to a key used for ordinary sending.
const (
	ScopeProvidersManage Scope = "providers:manage"
	ScopeKeysManage      Scope = "keys:manage"
	ScopeDLQManage       Scope = "dlq:manage"
	ScopeTypesManage     Scope = "types:manage"
)

// AllScopes lists every scope.
func AllScopes() []Scope {
	return []Scope{
		ScopeNotificationsSend, ScopeNotificationsRead, ScopeUsersWrite,
		ScopeInboxRead, ScopeInboxWrite, ScopeDevicesWrite,
		ScopePreferencesRead, ScopePreferencesWrite,
		ScopeProvidersManage, ScopeKeysManage, ScopeDLQManage, ScopeTypesManage,
	}
}

// DataScopes are the scopes a typical backend "server key" needs.
func DataScopes() []Scope {
	return []Scope{
		ScopeNotificationsSend, ScopeNotificationsRead, ScopeUsersWrite,
		ScopeInboxRead, ScopeInboxWrite, ScopeDevicesWrite,
		ScopePreferencesRead, ScopePreferencesWrite,
	}
}

// ManagementScopes are the scopes of a management key.
func ManagementScopes() []Scope {
	return []Scope{ScopeProvidersManage, ScopeKeysManage, ScopeDLQManage, ScopeTypesManage, ScopeNotificationsRead}
}

// ValidScope reports whether s is a known scope.
func ValidScope(s Scope) bool { return slices.Contains(AllScopes(), s) }

// APIKey is the stored metadata of a project API key. The secret itself
// is never stored; only an HMAC of it.
type APIKey struct {
	ID               string
	ProjectID        string
	Name             string
	Prefix           string // "nk_live_" / "nk_test_"
	Last4            string
	Hash             []byte
	Scopes           []Scope
	Environment      string // live | test
	ExpiresAt        *time.Time
	LastUsedAt       *time.Time
	RevokedAt        *time.Time
	RotatedFromKeyID string
	CreatedBy        string
	CreatedAt        time.Time
}

// Active reports whether the key can authenticate at now.
func (k *APIKey) Active(now time.Time) bool {
	if k.RevokedAt != nil && !k.RevokedAt.After(now) {
		return false
	}
	if k.ExpiresAt != nil && !k.ExpiresAt.After(now) {
		return false
	}
	return true
}

// ProjectContext is the immutable tenant identity of an authenticated
// request. Only the authentication middleware creates it; it is never
// decoded from request JSON or headers other than Authorization.
type ProjectContext struct {
	ProjectID   string
	ProjectSlug string
	KeyID       string
	Scopes      []Scope
}

// Has reports whether the key holds scope.
func (p ProjectContext) Has(scope Scope) bool { return slices.Contains(p.Scopes, scope) }

// Actor identifies the key for audit logs.
func (p ProjectContext) Actor() string { return "key:" + p.KeyID }
