// Package provider turns a project's stored provider configuration into a
// working adapter. Use cases never branch on provider type.
package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"strconv"
	"strings"

	"github.com/vishalyadav0987/notifykit/internal/provider/brevo"
	"github.com/vishalyadav0987/notifykit/internal/provider/fcm"
	domain "github.com/vishalyadav0987/notifykit/notification"
)

// ErrInvalidConfig wraps validation failures of provider settings.
var ErrInvalidConfig = errors.New("invalid provider configuration")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidConfig, fmt.Sprintf(format, a...))
}

var hostPattern = regexp.MustCompile(`^[A-Za-z0-9.-]{1,253}$`)

// Normalize validates a management request and splits it into non-secret
// settings (stored as JSON), the secret blob (to encrypt) and a masked hint.
func Normalize(p domain.ProviderType, settings, credentials map[string]any) (map[string]any, []byte, string, error) {
	switch p {
	case domain.ProviderBrevoSMTP:
		host := str(settings, "host")
		if host == "" {
			host = "smtp-relay.brevo.com"
		}
		if !hostPattern.MatchString(host) {
			return nil, nil, "", invalid("settings.host must be a hostname")
		}
		port := 587
		if v, ok := settings["port"]; ok {
			n, err := strconv.Atoi(fmt.Sprint(v))
			if err != nil || n < 1 || n > 65535 {
				return nil, nil, "", invalid("settings.port must be 1-65535")
			}
			port = n
		}
		username, from, fromName := str(settings, "username"), str(settings, "from_email"), str(settings, "from_name")
		if username == "" {
			return nil, nil, "", invalid("settings.username is required")
		}
		if a, err := mail.ParseAddress(from); err != nil || a.Address != from {
			return nil, nil, "", invalid("settings.from_email must be an email address")
		}
		if strings.ContainsAny(fromName+username, "\r\n") || len(fromName) > 100 {
			return nil, nil, "", invalid("settings.from_name/username contain invalid characters")
		}
		password := str(credentials, "password")
		if password == "" {
			return nil, nil, "", invalid("credentials.password is required")
		}
		secret, _ := json.Marshal(map[string]string{"password": password})
		return map[string]any{"host": host, "port": port, "username": username, "from_email": from, "from_name": fromName},
			secret, "password ••••" + last4(password), nil

	case domain.ProviderFirebaseFCM:
		var raw []byte
		switch v := credentials["service_account_json"].(type) {
		case string:
			raw = []byte(v)
		case map[string]any:
			raw, _ = json.Marshal(v)
		default:
			return nil, nil, "", invalid("credentials.service_account_json is required (object or JSON string)")
		}
		sa, _, err := fcm.ParseServiceAccount(raw)
		if err != nil {
			return nil, nil, "", invalid("%v", err)
		}
		if sa.TokenURI != fcm.GoogleTokenURI {
			return nil, nil, "", invalid("service account token_uri must be %s", fcm.GoogleTokenURI)
		}
		fbProject := str(settings, "firebase_project_id")
		if fbProject == "" {
			fbProject = sa.ProjectID
		}
		if fbProject == "" {
			return nil, nil, "", invalid("settings.firebase_project_id is required")
		}
		return map[string]any{"firebase_project_id": fbProject}, raw, "service account " + sa.ClientEmail, nil

	default:
		return nil, nil, "", invalid("unsupported provider %q", p)
	}
}

// Factory builds adapters from decrypted configuration.
type Factory interface {
	Email(cfg *domain.ProviderConfig, secret []byte) (domain.EmailProvider, error)
	Push(cfg *domain.ProviderConfig, secret []byte) (domain.PushProvider, error)
}

// DefaultFactory supports BREVO_SMTP and FIREBASE_FCM.
type DefaultFactory struct{}

func (DefaultFactory) Email(cfg *domain.ProviderConfig, secret []byte) (domain.EmailProvider, error) {
	if cfg.Provider != domain.ProviderBrevoSMTP {
		return nil, invalid("unsupported email provider %q", cfg.Provider)
	}
	var cred struct {
		Password string `json:"password"`
	}
	if err := json.Unmarshal(secret, &cred); err != nil {
		return nil, invalid("credentials are not readable")
	}
	return brevo.NewSMTPEmailProvider(brevo.SMTPConfig{
		From: str(cfg.Config, "from_email"), FromName: str(cfg.Config, "from_name"),
		Username: str(cfg.Config, "username"), Password: cred.Password,
		Host: str(cfg.Config, "host"), Port: fmt.Sprint(cfg.Config["port"]),
	})
}

func (DefaultFactory) Push(cfg *domain.ProviderConfig, secret []byte) (domain.PushProvider, error) {
	if cfg.Provider != domain.ProviderFirebaseFCM {
		return nil, invalid("unsupported push provider %q", cfg.Provider)
	}
	sa, key, err := fcm.ParseServiceAccount(secret)
	if err != nil {
		return nil, invalid("%v", err)
	}
	return fcm.New(sa, key, str(cfg.Config, "firebase_project_id")), nil
}

func str(m map[string]any, k string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[k].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func last4(s string) string {
	if len(s) <= 4 {
		return ""
	}
	return s[len(s)-4:]
}
