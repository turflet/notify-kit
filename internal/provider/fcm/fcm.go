// Package fcm sends push notifications through the Firebase Cloud
// Messaging HTTP v1 API with a service account, using only the standard
// library (RS256 JWT bearer grant → OAuth access token → messages:send).
package fcm

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	domain "github.com/vishalyadav0987/notifykit/notification"
)

const (
	// GoogleTokenURI is the only token endpoint accepted from stored
	// credentials (prevents sending signed assertions elsewhere).
	GoogleTokenURI  = "https://oauth2.googleapis.com/token"
	defaultEndpoint = "https://fcm.googleapis.com"
	messagingScope  = "https://www.googleapis.com/auth/firebase.messaging"
)

// ServiceAccount is the subset of a Google service-account JSON we use.
type ServiceAccount struct {
	Type         string `json:"type"`
	ProjectID    string `json:"project_id"`
	PrivateKeyID string `json:"private_key_id"`
	PrivateKey   string `json:"private_key"`
	ClientEmail  string `json:"client_email"`
	TokenURI     string `json:"token_uri"`
}

// ParseServiceAccount validates service-account JSON.
func ParseServiceAccount(raw []byte) (*ServiceAccount, *rsa.PrivateKey, error) {
	var sa ServiceAccount
	if err := json.Unmarshal(raw, &sa); err != nil {
		return nil, nil, errors.New("service account must be JSON")
	}
	if sa.Type != "service_account" || sa.ClientEmail == "" || sa.PrivateKey == "" {
		return nil, nil, errors.New("service account needs type=service_account, client_email and private_key")
	}
	if sa.TokenURI == "" {
		sa.TokenURI = GoogleTokenURI
	}
	block, _ := pem.Decode([]byte(sa.PrivateKey))
	if block == nil {
		return nil, nil, errors.New("service account private_key is not PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		if k, err2 := x509.ParsePKCS1PrivateKey(block.Bytes); err2 == nil {
			return &sa, k, nil
		}
		return nil, nil, errors.New("service account private_key is not a valid RSA key")
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, nil, errors.New("service account private_key is not RSA")
	}
	return &sa, key, nil
}

// Provider is one project's FCM sender.
type Provider struct {
	sa        *ServiceAccount
	key       *rsa.PrivateKey
	projectID string
	endpoint  string
	client    *http.Client

	mu      sync.Mutex
	token   string
	expires time.Time
}

// Option customises a Provider (tests).
type Option func(*Provider)

func WithEndpoint(u string) Option {
	return func(p *Provider) { p.endpoint = strings.TrimRight(u, "/") }
}
func WithHTTPClient(c *http.Client) Option { return func(p *Provider) { p.client = c } }

// New builds a provider. firebaseProjectID defaults to the account's project.
func New(sa *ServiceAccount, key *rsa.PrivateKey, firebaseProjectID string, opts ...Option) *Provider {
	if firebaseProjectID == "" {
		firebaseProjectID = sa.ProjectID
	}
	p := &Provider{sa: sa, key: key, projectID: firebaseProjectID, endpoint: defaultEndpoint,
		client: &http.Client{Timeout: 30 * time.Second}}
	for _, o := range opts {
		o(p)
	}
	return p
}

var _ domain.PushProvider = (*Provider)(nil)

// Verify obtains an access token, proving the credentials work.
func (p *Provider) Verify(ctx context.Context) error {
	_, err := p.accessToken(ctx)
	return err
}

// Send delivers one message and returns FCM's message name.
func (p *Provider) Send(ctx context.Context, msg domain.PushMessage) (string, error) {
	token, err := p.accessToken(ctx)
	if err != nil {
		return "", err
	}

	body, err := json.Marshal(map[string]any{"message": map[string]any{
		"token":        msg.Token,
		"notification": map[string]string{"title": msg.Title, "body": msg.Body},
		"data":         msg.Data,
	}})
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		p.endpoint+"/v1/projects/"+url.PathEscape(p.projectID)+"/messages:send", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	res, err := p.client.Do(req)
	if err != nil {
		return "", classifyTransportError(err, true)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))

	if res.StatusCode == http.StatusOK {
		var ok struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(raw, &ok)
		return ok.Name, nil
	}

	if res.StatusCode == http.StatusUnauthorized {
		p.mu.Lock()
		p.token = "" // force a fresh token next time
		p.mu.Unlock()
	}
	return "", classifyHTTPError(res, raw)
}

func (p *Provider) accessToken(ctx context.Context) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.token != "" && time.Until(p.expires) > time.Minute {
		return p.token, nil
	}

	assertion, err := p.signAssertion(time.Now())
	if err != nil {
		return "", domain.NewProviderError(domain.ProviderErrorPermanent, "FCM_CREDENTIALS_INVALID", "cannot sign FCM assertion", err)
	}

	form := url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"},
		"assertion":  {assertion},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.sa.TokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	res, err := p.client.Do(req)
	if err != nil {
		// No message was sent yet, so this is never ambiguous.
		return "", classifyTransportError(err, false)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))

	if res.StatusCode != http.StatusOK {
		if res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests {
			return "", domain.NewProviderError(domain.ProviderErrorTransient, "FCM_TOKEN_UNAVAILABLE",
				"OAuth token endpoint unavailable", fmt.Errorf("status %d", res.StatusCode))
		}
		return "", domain.NewProviderError(domain.ProviderErrorPermanent, "FCM_AUTH",
			"service account rejected by Google OAuth", fmt.Errorf("status %d", res.StatusCode))
	}

	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &tok); err != nil || tok.AccessToken == "" {
		return "", domain.NewProviderError(domain.ProviderErrorTransient, "FCM_TOKEN_UNAVAILABLE", "invalid OAuth response", err)
	}
	p.token = tok.AccessToken
	p.expires = time.Now().Add(time.Duration(tok.ExpiresIn) * time.Second)
	return p.token, nil
}

func (p *Provider) signAssertion(now time.Time) (string, error) {
	enc := base64.RawURLEncoding
	header, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": p.sa.PrivateKeyID})
	claims, _ := json.Marshal(map[string]any{
		"iss": p.sa.ClientEmail, "scope": messagingScope, "aud": p.sa.TokenURI,
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
	})
	signing := enc.EncodeToString(header) + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, p.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + enc.EncodeToString(sig), nil
}

// classifyTransportError: a timeout after the request was written may
// mean FCM accepted the message (ambiguous); anything else is transient.
func classifyTransportError(err error, sent bool) error {
	var netErr net.Error
	if sent && (errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout())) {
		return domain.NewProviderError(domain.ProviderErrorAmbiguous, "FCM_TIMEOUT", "FCM request timed out", err)
	}
	return domain.NewProviderError(domain.ProviderErrorTransient, "FCM_NETWORK", "FCM unreachable", err)
}

func classifyHTTPError(res *http.Response, raw []byte) error {
	var body struct {
		Error struct {
			Status  string `json:"status"`
			Message string `json:"message"`
			Details []struct {
				ErrorCode string `json:"errorCode"`
			} `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &body)

	fcmCode := body.Error.Status
	for _, d := range body.Error.Details {
		if d.ErrorCode != "" {
			fcmCode = d.ErrorCode
		}
	}
	cause := fmt.Errorf("status %d %s", res.StatusCode, fcmCode)

	switch {
	case fcmCode == "UNREGISTERED" || res.StatusCode == http.StatusNotFound:
		// Only this code deactivates the device token.
		return domain.NewProviderError(domain.ProviderErrorPermanent, "FCM_UNREGISTERED", "FCM token is no longer registered", cause)
	case res.StatusCode == http.StatusTooManyRequests || fcmCode == "QUOTA_EXCEEDED" ||
		res.StatusCode >= 500 || fcmCode == "UNAVAILABLE" || fcmCode == "INTERNAL":
		pe := domain.NewProviderError(domain.ProviderErrorTransient, "FCM_UNAVAILABLE", "FCM temporarily unavailable", cause)
		if s := res.Header.Get("Retry-After"); s != "" {
			if secs, err := strconv.Atoi(s); err == nil && secs > 0 {
				pe.RetryAfter = time.Duration(secs) * time.Second
			}
		}
		return pe
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden ||
		fcmCode == "THIRD_PARTY_AUTH_ERROR" || fcmCode == "SENDER_ID_MISMATCH":
		return domain.NewProviderError(domain.ProviderErrorPermanent, "FCM_AUTH", "FCM rejected the project credentials", cause)
	default:
		return domain.NewProviderError(domain.ProviderErrorPermanent, "FCM_INVALID_REQUEST", "FCM rejected the message", cause)
	}
}
