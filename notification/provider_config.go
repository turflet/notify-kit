package notification

import (
	"context"
	"errors"
	"time"
)

var (
	ErrProviderNotConfigured = errors.New("provider is not configured for this project")
	ErrProviderDisabled      = errors.New("provider is disabled for this project")
)

// ProviderType names a provider implementation.
type ProviderType string

const (
	ProviderBrevoSMTP   ProviderType = "BREVO_SMTP"
	ProviderFirebaseFCM ProviderType = "FIREBASE_FCM"
)

// ChannelOf returns the channel a provider type serves.
func (p ProviderType) ChannelOf() (NotificationChannel, bool) {
	switch p {
	case ProviderBrevoSMTP:
		return ChannelEmail, true
	case ProviderFirebaseFCM:
		return ChannelPush, true
	default:
		return "", false
	}
}

type VerificationStatus string

const (
	VerificationUnverified VerificationStatus = "UNVERIFIED"
	VerificationVerified   VerificationStatus = "VERIFIED"
	VerificationFailed     VerificationStatus = "FAILED"
)

// ProviderConfig is one project's provider for one channel. Credentials
// are only ever held encrypted here; see the vault package.
type ProviderConfig struct {
	ID                   string
	ProjectID            string
	Channel              NotificationChannel
	Provider             ProviderType
	Config               map[string]any // non-secret settings
	EncryptedCredentials []byte
	EncryptionKeyVersion int
	CredentialsHint      string // masked, safe to display
	Enabled              bool
	VerificationStatus   VerificationStatus
	VerificationError    string
	VerifiedAt           *time.Time
	Version              int
	CreatedAt            time.Time
	UpdatedAt            time.Time
}

// ProviderRef records which configuration an attempt used.
type ProviderRef struct {
	Type          ProviderType
	ConfigID      string
	ConfigVersion int
}

// Verifier is implemented by providers that can check credentials
// without sending a message (SMTP AUTH, OAuth token exchange...).
type Verifier interface {
	Verify(ctx context.Context) error
}
