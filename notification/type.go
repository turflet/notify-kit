package notification

import (
	"fmt"
	"regexp"
)

type NotificationType string

// Default notification types (go-auth-ddd's list). A new project starts
// with these until it configures its own via PUT /api/v1/project/types.
const (
	NotificationOTP              NotificationType = "OTP"
	NotificationOrderCreated     NotificationType = "ORDER_CREATED"
	NotificationPaymentSuccess   NotificationType = "PAYMENT_SUCCESS"
	NotificationPaymentFailed    NotificationType = "PAYMENT_FAILED"
	NotificationInvestmentUpdate NotificationType = "INVESTMENT_UPDATE"
	NotificationSecurityAlert    NotificationType = "SECURITY_ALERT"
	NotificationAnnouncement     NotificationType = "ANNOUNCEMENT"
	NotificationMarketing        NotificationType = "MARKETING"
)

// TypeCategory drives consent defaults.
type TypeCategory string

const (
	// CategorySecurity: OTP, login alerts. Usually mandatory.
	CategorySecurity TypeCategory = "SECURITY"
	// CategoryTransactional: order/payment updates. Default ON.
	CategoryTransactional TypeCategory = "TRANSACTIONAL"
	// CategoryMarketing: promotions. Default OFF — requires explicit opt-in.
	CategoryMarketing TypeCategory = "MARKETING"
)

func (c TypeCategory) IsValid() bool {
	return c == CategorySecurity || c == CategoryTransactional || c == CategoryMarketing
}

// TypeDefinition describes one notification type of a project.
type TypeDefinition struct {
	Type      NotificationType `json:"type"`
	Category  TypeCategory     `json:"category"`
	Mandatory bool             `json:"mandatory"`
}

// DefaultTypeDefinitions returns the types a project gets until it
// configures its own, in display order.
func DefaultTypeDefinitions() []TypeDefinition {
	return []TypeDefinition{
		{Type: NotificationOTP, Category: CategorySecurity, Mandatory: true},
		{Type: NotificationSecurityAlert, Category: CategorySecurity, Mandatory: true},
		{Type: NotificationOrderCreated, Category: CategoryTransactional},
		{Type: NotificationPaymentSuccess, Category: CategoryTransactional},
		{Type: NotificationPaymentFailed, Category: CategoryTransactional},
		{Type: NotificationInvestmentUpdate, Category: CategoryTransactional},
		{Type: NotificationAnnouncement, Category: CategoryTransactional},
		{Type: NotificationMarketing, Category: CategoryMarketing},
	}
}

var typeNamePattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,49}$`)

// TypeSet is one project's notification types. It replaces v1's
// process-wide registry: every project has its own set.
type TypeSet struct {
	order []NotificationType
	defs  map[NotificationType]TypeDefinition
}

// NewTypeSet validates definitions and builds a set.
func NewTypeSet(definitions []TypeDefinition) (TypeSet, error) {
	if len(definitions) == 0 {
		return TypeSet{}, fmt.Errorf("at least one notification type is required")
	}
	if len(definitions) > 200 {
		return TypeSet{}, fmt.Errorf("at most 200 notification types are allowed")
	}

	set := TypeSet{defs: make(map[NotificationType]TypeDefinition, len(definitions))}

	for _, d := range definitions {
		if !typeNamePattern.MatchString(string(d.Type)) {
			return TypeSet{}, fmt.Errorf("invalid notification type %q: use UPPER_SNAKE_CASE, max 50 chars", d.Type)
		}
		if !d.Category.IsValid() {
			return TypeSet{}, fmt.Errorf("type %s: category must be SECURITY, TRANSACTIONAL or MARKETING", d.Type)
		}
		if d.Category == CategoryMarketing && d.Mandatory {
			return TypeSet{}, fmt.Errorf("type %s: marketing types cannot be mandatory", d.Type)
		}
		if _, dup := set.defs[d.Type]; dup {
			return TypeSet{}, fmt.Errorf("duplicate notification type %q", d.Type)
		}
		set.order = append(set.order, d.Type)
		set.defs[d.Type] = d
	}

	return set, nil
}

// DefaultTypeSet is the set for a project without configured types.
func DefaultTypeSet() TypeSet {
	set, _ := NewTypeSet(DefaultTypeDefinitions())
	return set
}

// Lookup returns the definition of t.
func (s TypeSet) Lookup(t NotificationType) (TypeDefinition, bool) {
	d, ok := s.defs[t]
	return d, ok
}

// Contains reports whether t is one of the project's types.
func (s TypeSet) Contains(t NotificationType) bool {
	_, ok := s.defs[t]
	return ok
}

// IsMandatory reports whether t ignores user preferences.
func (s TypeSet) IsMandatory(t NotificationType) bool {
	return s.defs[t].Mandatory
}

// Definitions returns the definitions in display order.
func (s TypeSet) Definitions() []TypeDefinition {
	out := make([]TypeDefinition, 0, len(s.order))
	for _, t := range s.order {
		out = append(out, s.defs[t])
	}
	return out
}
