package billing

import (
	"fmt"
	"regexp"
	"strings"
)

// Keys are permanent. Labels may change; a key is never renamed or reused.
type (
	// PlanKey identifies a plan, such as "pro".
	PlanKey string
	// OfferKey identifies one price of a plan, such as "pro-monthly-usd-v1".
	OfferKey string
	// FeatureKey identifies a feature, such as "export".
	FeatureKey string
	// LimitKey identifies a numeric limit, such as "projects".
	LimitKey string
)

const (
	// MaxKeyLength is the longest allowed key.
	MaxKeyLength = 64
	// MaxSubjectIDLength is the longest allowed SubjectRef.ID.
	MaxSubjectIDLength = 128
	// MaxAccountLength is the longest allowed Namespace.Account.
	MaxAccountLength = 64
)

var (
	keyPattern        = regexp.MustCompile(`^[a-z][a-z0-9]*([_-][a-z0-9]+)*$`)
	subjectIDPattern  = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)
	providerIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)
)

const keyRule = "must be 1 to 64 lowercase letters and digits, separated by single hyphens or underscores, starting with a letter"

func validKey[K ~string](key K) bool {
	return len(key) <= MaxKeyLength && keyPattern.MatchString(string(key))
}

// ValidProviderID reports whether id has the form of a provider's object ID: 1 to
// 255 letters, digits, hyphens or underscores.
func ValidProviderID(id string) bool { return providerIDPattern.MatchString(id) }

// SubjectRef identifies who is billed: a user, or whatever the application uses
// as an organization. Derive it on the server from the authenticated principal,
// never from request input. The ID must be permanent, so it cannot be an email.
type SubjectRef struct {
	Kind string // a key, such as "user" or "org"
	ID   string // compared case-sensitively
}

// ParseSubjectRef parses the "kind:id" form that String returns.
func ParseSubjectRef(text string) (SubjectRef, error) {
	kind, id, _ := strings.Cut(text, ":")
	ref := SubjectRef{Kind: kind, ID: id}
	if err := ref.Validate(); err != nil {
		return SubjectRef{}, err
	}
	return ref, nil
}

// Validate returns ErrInvalidSubject if the reference is malformed.
func (s SubjectRef) Validate() error {
	if !validKey(s.Kind) {
		return fmt.Errorf("%w: kind %s", ErrInvalidSubject, keyRule)
	}
	if len(s.ID) > MaxSubjectIDLength || !subjectIDPattern.MatchString(s.ID) {
		return fmt.Errorf("%w: ID must be 1 to %d letters, digits or . _ : -", ErrInvalidSubject, MaxSubjectIDLength)
	}
	return nil
}

// String returns "kind:id".
func (s SubjectRef) String() string { return s.Kind + ":" + s.ID }

// ValidateActor returns ErrInvalidRequest if actor cannot be recorded in the audit trail.
// An empty one is valid and means "system".
func ValidateActor(actor string) error {
	if actor != "" && (len(actor) > MaxSubjectIDLength || !subjectIDPattern.MatchString(actor)) {
		return fmt.Errorf("%w: the actor must be at most %d letters, digits or . _ : -", ErrInvalidRequest, MaxSubjectIDLength)
	}
	return nil
}

// Mode separates test data from live data.
type Mode string

// The provider modes.
const (
	ModeTest Mode = "test"
	ModeLive Mode = "live"
)

// Namespace is the environment that billing state belongs to. State from one
// namespace is never valid in another, so it must not change once state exists.
type Namespace struct {
	Provider string // a key, such as "stripe"
	Account  string // the merchant account at the provider
	Mode     Mode
	App      string // a key for the application or deployment
}

// Validate returns ErrInvalidNamespace if a part is missing or malformed.
func (n Namespace) Validate() error {
	switch {
	case !validKey(n.Provider):
		return fmt.Errorf("%w: provider %s", ErrInvalidNamespace, keyRule)
	case len(n.Account) > MaxAccountLength || !ValidProviderID(n.Account):
		return fmt.Errorf("%w: account is not a provider ID of at most %d characters", ErrInvalidNamespace, MaxAccountLength)
	case n.Mode != ModeTest && n.Mode != ModeLive:
		return fmt.Errorf("%w: mode must be %q or %q", ErrInvalidNamespace, ModeTest, ModeLive)
	case !validKey(n.App):
		return fmt.Errorf("%w: app %s", ErrInvalidNamespace, keyRule)
	}
	return nil
}

// String returns the parts separated by slashes, which none of them can contain.
func (n Namespace) String() string {
	return n.Provider + "/" + n.Account + "/" + string(n.Mode) + "/" + n.App
}
