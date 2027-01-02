package billing_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/gombit-dev/gombit-billing/billing"
)

func TestSubjectRef(t *testing.T) {
	valid := map[string]billing.SubjectRef{
		"user:42": {Kind: "user", ID: "42"},
		"org:0b6f2c1e-7d0c-4b2a-9a55-0a4a5b6c7d8e": {Kind: "org", ID: "0b6f2c1e-7d0c-4b2a-9a55-0a4a5b6c7d8e"},
		"org:eu:7": {Kind: "org", ID: "eu:7"},
	}
	for text, want := range valid {
		got, err := billing.ParseSubjectRef(text)
		if err != nil || got != want || got.String() != text {
			t.Errorf("ParseSubjectRef(%q) = %+v, %v, want %+v", text, got, err, want)
		}
	}
	invalid := []string{
		"", "user", "user:", ":42", "User:42", "user:4 2", "user:42\n", "user:joe@example.com",
		"user:é", "user:" + strings.Repeat("1", billing.MaxSubjectIDLength+1),
	}
	for _, text := range invalid {
		_, err := billing.ParseSubjectRef(text)
		if !errors.Is(err, billing.ErrInvalidSubject) {
			t.Errorf("ParseSubjectRef(%q) error = %v, want ErrInvalidSubject", text, err)
		}
		if err != nil && strings.Contains(err.Error(), "joe@") {
			t.Errorf("error repeats the rejected ID: %v", err)
		}
	}
}

func TestNamespace_Validate(t *testing.T) {
	if err := namespace.Validate(); err != nil {
		t.Fatalf("valid namespace: %v", err)
	}
	for name, change := range map[string]func(*billing.Namespace){
		"provider": func(n *billing.Namespace) { n.Provider = "" },
		"account":  func(n *billing.Namespace) { n.Account = "acct 1" },
		"mode":     func(n *billing.Namespace) { n.Mode = "sandbox" },
		"app":      func(n *billing.Namespace) { n.App = "" },
		"length":   func(n *billing.Namespace) { n.Account = strings.Repeat("a", billing.MaxAccountLength+1) },
	} {
		broken := namespace
		change(&broken)
		if err := broken.Validate(); !errors.Is(err, billing.ErrInvalidNamespace) {
			t.Errorf("%s: error = %v, want ErrInvalidNamespace", name, err)
		}
	}
}

func TestNewBindings(t *testing.T) {
	active := []billing.OfferBinding{
		{Offer: "pro-monthly-usd-v2", PriceID: "price_month_v2"},
		{Offer: "pro-annual-usd-v1", PriceID: "price_year"},
	}
	with := func(extra ...billing.OfferBinding) []billing.OfferBinding {
		return append(append([]billing.OfferBinding(nil), active...), extra...)
	}
	if _, err := billing.NewBindings(namespace, mustCatalog(t), active); err != nil {
		t.Fatalf("archived offers need no binding: %v", err)
	}

	tests := []struct {
		name     string
		bindings []billing.OfferBinding
		code     billing.ProblemCode
		path     string
	}{
		{"active offer without a price", active[:1], billing.CodeMissingBinding, "pro-annual-usd-v1"},
		{"unknown offer", with(billing.OfferBinding{Offer: "team-v1", PriceID: "price_team"}), billing.CodeUnknownReference, "bindings[2].offer"},
		{"offer bound twice", with(billing.OfferBinding{Offer: "pro-annual-usd-v1", PriceID: "price_other"}), billing.CodeDuplicate, "bindings[2].offer"},
		{"price bound twice", with(billing.OfferBinding{Offer: "pro-monthly-usd-v1", PriceID: "price_year"}), billing.CodeDuplicate, "bindings[2].price_id"},
		{"empty price", with(billing.OfferBinding{Offer: "pro-monthly-usd-v1"}), billing.CodeInvalidProviderID, "bindings[2].price_id"},
		{"malformed price", with(billing.OfferBinding{Offer: "pro-monthly-usd-v1", PriceID: "price 1"}), billing.CodeInvalidProviderID, "bindings[2].price_id"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := billing.NewBindings(namespace, mustCatalog(t), tt.bindings)
			wantProblem(t, err, billing.ErrInvalidBindings, tt.code, tt.path)
			if strings.Contains(err.Error(), "price 1") {
				t.Errorf("error repeats the configured value: %v", err)
			}
		})
	}

	if _, err := billing.NewBindings(billing.Namespace{}, mustCatalog(t), active); !errors.Is(err, billing.ErrInvalidNamespace) {
		t.Errorf("error = %v, want ErrInvalidNamespace", err)
	}
	if _, err := billing.NewBindings(namespace, nil, nil); !errors.Is(err, billing.ErrInvalidBindings) {
		t.Errorf("nil catalog: error = %v, want ErrInvalidBindings", err)
	}
}
