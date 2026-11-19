package httpapi

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/vishalyadav0987/notifykit/internal/app"
	"github.com/vishalyadav0987/notifykit/internal/postgres"
	"github.com/vishalyadav0987/notifykit/internal/provider"
	domain "github.com/vishalyadav0987/notifykit/notification"
	"github.com/vishalyadav0987/notifykit/notiflog"
)

// Every response uses one envelope:
//
//	{"success": true,  "data": {...}, "error": null}
//	{"success": false, "data": null,  "error": {"code","message","details","request_id"}}

// Error codes.
const (
	CodeInvalidRequest       = "INVALID_REQUEST"
	CodeUnauthenticated      = "UNAUTHENTICATED"
	CodeForbidden            = "FORBIDDEN"
	CodeNotFound             = "NOT_FOUND"
	CodeConflict             = "CONFLICT"
	CodeIdempotencyKeyReused = "IDEMPOTENCY_KEY_REUSED"
	CodePayloadTooLarge      = "PAYLOAD_TOO_LARGE"
	CodeNoRecipients         = "NO_ELIGIBLE_RECIPIENTS"
	CodeRateLimited          = "RATE_LIMITED"
	CodeInternal             = "INTERNAL"
	CodeUnavailable          = "SERVICE_UNAVAILABLE"
)

type envelope struct {
	Success bool       `json:"success"`
	Data    any        `json:"data"`
	Error   *errorBody `json:"error"`
}

type errorBody struct {
	Code      string        `json:"code"`
	Message   string        `json:"message"`
	Details   []errorDetail `json:"details,omitempty"`
	RequestID string        `json:"request_id"`
}

type errorDetail struct {
	Field  string `json:"field,omitempty"`
	Reason string `json:"reason"`
}

type apiError struct {
	status  int
	code    string
	message string
	details []errorDetail
}

func (e *apiError) Error() string { return e.message }

func badRequest(msg string, details ...errorDetail) *apiError {
	return &apiError{http.StatusBadRequest, CodeInvalidRequest, msg, details}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func ok(w http.ResponseWriter, status int, data any) {
	writeJSON(w, status, envelope{Success: true, Data: data})
}

func fail(w http.ResponseWriter, r *http.Request, err error) {
	e := toAPIError(err)
	if e.status >= 500 {
		notiflog.From(r.Context()).Error("http.internal_error", "path", r.URL.Path, notiflog.Err(err))
	}
	writeJSON(w, e.status, envelope{Error: &errorBody{Code: e.code, Message: e.message, Details: e.details, RequestID: requestID(r)}})
}

// toAPIError maps domain/app errors to HTTP. Unknown errors become 500
// with a generic message: SQL and provider internals are never exposed.
func toAPIError(err error) *apiError {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae
	}
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		return &apiError{http.StatusRequestEntityTooLarge, CodePayloadTooLarge, "request body is too large", nil}

	case errors.Is(err, app.ErrUnauthenticated):
		return &apiError{http.StatusUnauthorized, CodeUnauthenticated, "invalid, expired or revoked credentials", nil}

	case errors.Is(err, app.ErrScopeEscalation):
		return &apiError{http.StatusForbidden, CodeForbidden, err.Error(), nil}

	case errors.Is(err, domain.ErrNotificationNotFound), errors.Is(err, domain.ErrDeliveryNotFound),
		errors.Is(err, domain.ErrInboxItemNotFound), errors.Is(err, domain.ErrDeviceNotFound),
		errors.Is(err, domain.ErrUserNotFound), errors.Is(err, domain.ErrAPIKeyNotFound),
		errors.Is(err, domain.ErrProviderNotConfigured), errors.Is(err, domain.ErrProjectNotFound),
		errors.Is(err, domain.ErrDeliveryNotDeadLettered):
		return &apiError{http.StatusNotFound, CodeNotFound, "resource not found", nil}

	case errors.Is(err, domain.ErrIdempotencyKeyReused):
		return &apiError{http.StatusConflict, CodeIdempotencyKeyReused,
			"this Idempotency-Key was already used with a different request body", nil}

	case errors.Is(err, postgres.ErrSlugTaken):
		return &apiError{http.StatusConflict, CodeConflict, "project slug already exists", nil}

	case errors.Is(err, app.ErrCannotRevokeSelf):
		return &apiError{http.StatusConflict, CodeConflict, err.Error(), nil}

	case errors.Is(err, domain.ErrNoRecipients):
		return &apiError{http.StatusUnprocessableEntity, CodeNoRecipients,
			"no eligible recipients (check recipients, emails, devices and preferences)", nil}

	case errors.Is(err, app.ErrVaultUnavailable):
		return &apiError{http.StatusServiceUnavailable, CodeUnavailable, "credential encryption is not configured", nil}

	case errors.Is(err, app.ErrInvalidSendRequest), errors.Is(err, app.ErrInvalidInput),
		errors.Is(err, provider.ErrInvalidConfig), errors.Is(err, app.ErrProviderMismatch),
		errors.Is(err, app.ErrInvalidCursor), errors.Is(err, app.ErrDuplicatePreference),
		errors.Is(err, domain.ErrInvalidPagination), errors.Is(err, domain.ErrInvalidType),
		errors.Is(err, domain.ErrPreferenceNotEditable), errors.Is(err, domain.ErrInvalidFCMToken),
		errors.Is(err, domain.ErrInvalidPlatform), errors.Is(err, domain.ErrInvalidUserID),
		errors.Is(err, domain.ErrInvalidEmail), errors.Is(err, domain.ErrMetadataTooBig),
		errors.Is(err, domain.ErrInvalidUserName), errors.Is(err, domain.ErrInvalidSlug):
		return badRequest(cleanMessage(err))
	}
	return &apiError{http.StatusInternalServerError, CodeInternal, "internal server error", nil}
}

// cleanMessage strips the "invalid notification: " style prefixes.
func cleanMessage(err error) string {
	msg := err.Error()
	for _, p := range []string{"invalid notification: ", "invalid input: ", "invalid provider configuration: "} {
		msg = strings.TrimPrefix(msg, p)
	}
	return msg
}

// --------------------------------------------------------------- bodies

const (
	maxBody     = 1 << 20  // 1 MiB: send, users
	maxMgmtBody = 64 << 10 // management requests
)

// readBody reads a bounded body (used when the raw bytes are needed for
// the idempotency hash).
func readBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	return io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
}

// decodeStrict decodes one JSON object and rejects unknown fields — in
// particular a "project_id" in a body can never select or change the tenant.
func decodeStrict(raw []byte, dst any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		return badRequest("request body is required")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var syn *json.SyntaxError
		var typ *json.UnmarshalTypeError
		switch {
		case errors.As(err, &syn):
			return badRequest("malformed JSON")
		case errors.As(err, &typ):
			return badRequest("invalid value", errorDetail{Field: typ.Field, Reason: "expected " + typ.Type.String()})
		case strings.HasPrefix(err.Error(), "json: unknown field "):
			f := strings.Trim(strings.TrimPrefix(err.Error(), "json: unknown field "), `"`)
			return badRequest("unknown field", errorDetail{Field: f, Reason: "not allowed"})
		}
		return badRequest("invalid JSON body")
	}
	if dec.More() {
		return badRequest("request body must contain a single JSON object")
	}
	return nil
}

func decodeBody(w http.ResponseWriter, r *http.Request, limit int64, dst any) error {
	raw, err := readBody(w, r, limit)
	if err != nil {
		return err
	}
	return decodeStrict(raw, dst)
}

// ------------------------------------------------------------ request id

var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{8,64}$`)

type ctxKey int

const (
	keyRequestID ctxKey = iota
	keyProject
)

func newRequestID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func requestID(r *http.Request) string {
	if v, ok := r.Context().Value(keyRequestID).(string); ok {
		return v
	}
	return ""
}

func required(field string) *apiError {
	return badRequest(fmt.Sprintf("%s is required", field), errorDetail{Field: field, Reason: "required"})
}
