package gormstore

import (
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// Models returns every table, for the application's migration tool. Parents come
// before the tables that refer to them.
func Models() []any {
	return []any{
		&Subject{}, &Customer{}, &Offer{}, &Subscription{}, &Access{}, &Operation{}, &InboxEvent{}, &AuditEntry{},
		&Activation{}, &SalesChange{},
	}
}

// ASCII is a column for identifiers and codes, compared byte by byte on every
// database. MySQL would ignore case otherwise, and Stripe IDs differ in case.
type ASCII string

// GormDBDataType returns the column type for the database in use.
func (ASCII) GormDBDataType(db *gorm.DB, field *schema.Field) string {
	column := fmt.Sprintf("varchar(%d)", field.Size)
	if db.Name() == "mysql" {
		column += " CHARACTER SET ascii COLLATE ascii_bin"
	}
	return column
}

// Micros is a point in time as microseconds since 1970 in UTC, or 0 for none. It
// compares the same way on every database, whatever the connection's options.
type Micros int64

// Time returns the time in UTC, or the zero time for 0.
func (m Micros) Time() time.Time {
	if m == 0 {
		return time.Time{}
	}
	return time.UnixMicro(int64(m)).UTC()
}

// micros rounds down, so that nothing lasts longer than intended.
func micros(t time.Time) Micros {
	if t.IsZero() {
		return 0
	}
	return Micros(t.UnixMicro())
}

// LeaseColumns record which worker may write the results for a row.
type LeaseColumns struct {
	LeaseOwner ASCII  `gorm:"column:lease_owner;size:64;not null"`
	LeaseEpoch int64  `gorm:"column:lease_epoch;not null"` // grows with every claim
	LeaseUntil Micros `gorm:"column:lease_until;not null"` // 0 if nobody holds it
}

// Subject is who is billed.
type Subject struct {
	ID           ASCII `gorm:"column:id;primaryKey;size:32;not null;uniqueIndex:idx_billing_subjects_scope,priority:1"`
	Namespace    ASCII `gorm:"column:namespace;size:200;not null;uniqueIndex:idx_billing_subjects_ref,priority:1;uniqueIndex:idx_billing_subjects_scope,priority:2;index:idx_billing_subjects_due,priority:1"`
	Kind         ASCII `gorm:"column:kind;size:64;not null;uniqueIndex:idx_billing_subjects_ref,priority:2"`
	ExternalID   ASCII `gorm:"column:external_id;size:128;not null;uniqueIndex:idx_billing_subjects_ref,priority:3"`
	LeaseColumns `gorm:"embedded"`
	// CheckoutOperation is the subject's only unfinished checkout, or empty.
	CheckoutOperation ASCII  `gorm:"column:checkout_operation;size:64;not null"`
	NextSyncAt        Micros `gorm:"column:next_sync_at;not null;index:idx_billing_subjects_due,priority:2"`
	SyncFailures      int    `gorm:"column:sync_failures;not null;default:0"` // since the last success
	SyncError         ASCII  `gorm:"column:sync_error;size:64;not null;default:''"`
	CreatedAt         Micros `gorm:"column:created_at;not null;autoCreateTime:false"`
	UpdatedAt         Micros `gorm:"column:updated_at;not null;autoUpdateTime:false"`
}

// Customer links a subject to its provider customer, for good.
type Customer struct {
	SubjectID  ASCII    `gorm:"column:subject_id;primaryKey;size:32;not null"`
	Namespace  ASCII    `gorm:"column:namespace;size:200;not null;uniqueIndex:idx_billing_customers_customer,priority:1"`
	CustomerID ASCII    `gorm:"column:customer_id;size:255;not null;uniqueIndex:idx_billing_customers_customer,priority:2"`
	CreatedAt  Micros   `gorm:"column:created_at;not null;autoCreateTime:false"`
	Subject    *Subject `gorm:"foreignKey:SubjectID,Namespace;references:ID,Namespace;constraint:OnUpdate:RESTRICT,OnDelete:RESTRICT"`
}

// Offer is an offer as it was first sold, with its provider price.
type Offer struct {
	ID          ASCII  `gorm:"column:id;primaryKey;size:32;not null"`
	Namespace   ASCII  `gorm:"column:namespace;size:200;not null;uniqueIndex:idx_billing_offers_offer,priority:1;uniqueIndex:idx_billing_offers_price,priority:1"`
	OfferKey    ASCII  `gorm:"column:offer_key;size:64;not null;uniqueIndex:idx_billing_offers_offer,priority:2"`
	PriceID     ASCII  `gorm:"column:price_id;size:255;not null;uniqueIndex:idx_billing_offers_price,priority:2"`
	PlanKey     ASCII  `gorm:"column:plan_key;size:64;not null"`
	AmountMinor int64  `gorm:"column:amount_minor;not null"`
	Currency    ASCII  `gorm:"column:currency;size:3;not null"`
	Interval    ASCII  `gorm:"column:billing_interval;size:16;not null"`
	Archived    bool   `gorm:"column:archived;not null"`
	CreatedAt   Micros `gorm:"column:created_at;not null;autoCreateTime:false"`
}

// Subscription is the last confirmed state of a provider subscription. Ended ones
// are kept.
type Subscription struct {
	ID                ASCII    `gorm:"column:id;primaryKey;size:32;not null"`
	Namespace         ASCII    `gorm:"column:namespace;size:200;not null;uniqueIndex:idx_billing_subscriptions_subscription,priority:1"`
	SubscriptionID    ASCII    `gorm:"column:subscription_id;size:255;not null;uniqueIndex:idx_billing_subscriptions_subscription,priority:2"`
	SubjectID         ASCII    `gorm:"column:subject_id;size:32;not null;index:idx_billing_subscriptions_subject"`
	Status            ASCII    `gorm:"column:status;size:32;not null"`
	PriceID           ASCII    `gorm:"column:price_id;size:255;not null"` // empty unless there is exactly one item
	PeriodEnd         Micros   `gorm:"column:period_end;not null"`
	CancelAtPeriodEnd bool     `gorm:"column:cancel_at_period_end;not null"`
	CancelAt          Micros   `gorm:"column:cancel_at;not null"`
	ObservedAt        Micros   `gorm:"column:observed_at;not null"`
	CreatedAt         Micros   `gorm:"column:created_at;not null;autoCreateTime:false"`
	UpdatedAt         Micros   `gorm:"column:updated_at;not null;autoUpdateTime:false"`
	Subject           *Subject `gorm:"foreignKey:SubjectID,Namespace;references:ID,Namespace;constraint:OnUpdate:RESTRICT,OnDelete:RESTRICT"`
}

// Access is a subject's current decision (billing.Access).
type Access struct {
	SubjectID      ASCII    `gorm:"column:subject_id;primaryKey;size:32;not null"`
	Namespace      ASCII    `gorm:"column:namespace;size:200;not null"`
	PlanKey        ASCII    `gorm:"column:plan_key;size:64;not null"`
	OfferKey       ASCII    `gorm:"column:offer_key;size:64;not null"`
	SubscriptionID ASCII    `gorm:"column:subscription_id;size:255;not null"`
	Status         ASCII    `gorm:"column:status;size:32;not null"`
	Reason         ASCII    `gorm:"column:reason;size:64;not null"`
	Quarantined    bool     `gorm:"column:quarantined;not null"`
	Canceling      bool     `gorm:"column:canceling;not null"`
	PaidThrough    Micros   `gorm:"column:paid_through;not null"`
	GraceUntil     Micros   `gorm:"column:grace_until;not null;default:0"`
	ValidUntil     Micros   `gorm:"column:valid_until;not null"`
	ObservedAt     Micros   `gorm:"column:observed_at;not null"`
	Generation     int64    `gorm:"column:generation;not null"` // how often it was written
	UpdatedAt      Micros   `gorm:"column:updated_at;not null;autoUpdateTime:false"`
	Subject        *Subject `gorm:"foreignKey:SubjectID,Namespace;references:ID,Namespace;constraint:OnUpdate:RESTRICT,OnDelete:RESTRICT"`
}

// Operation is a write to the provider, recorded before it is sent.
type Operation struct {
	ID             ASCII `gorm:"column:id;primaryKey;size:64;not null"`
	Namespace      ASCII `gorm:"column:namespace;size:200;not null;uniqueIndex:idx_billing_operations_request,priority:1;index:idx_billing_operations_due,priority:1"`
	SubjectID      ASCII `gorm:"column:subject_id;size:32;not null;uniqueIndex:idx_billing_operations_request,priority:2;index:idx_billing_operations_subject"`
	Kind           ASCII `gorm:"column:kind;size:16;not null;uniqueIndex:idx_billing_operations_request,priority:3"`
	RequestKey     ASCII `gorm:"column:request_key;size:128;not null;uniqueIndex:idx_billing_operations_request,priority:4"`
	OfferKey       ASCII `gorm:"column:offer_key;size:64;not null"`
	PriceID        ASCII `gorm:"column:price_id;size:255;not null"`
	State          ASCII `gorm:"column:state;size:16;not null"`
	CustomerID     ASCII `gorm:"column:customer_id;size:255;not null"`
	CheckoutID     ASCII `gorm:"column:checkout_id;size:255;not null"`
	LeaseColumns   `gorm:"embedded"`
	Attempts       int      `gorm:"column:attempts;not null"`
	FirstAttemptAt Micros   `gorm:"column:first_attempt_at;not null"`
	DueAt          Micros   `gorm:"column:due_at;not null;index:idx_billing_operations_due,priority:2"`
	ErrorCode      ASCII    `gorm:"column:error_code;size:64;not null"`
	CreatedAt      Micros   `gorm:"column:created_at;not null;autoCreateTime:false"`
	UpdatedAt      Micros   `gorm:"column:updated_at;not null;autoUpdateTime:false"`
	Subject        *Subject `gorm:"foreignKey:SubjectID,Namespace;references:ID,Namespace;constraint:OnUpdate:RESTRICT,OnDelete:RESTRICT"`
}

// InboxEvent is a verified provider event. It holds references, not the payload.
type InboxEvent struct {
	ID             ASCII `gorm:"column:id;primaryKey;size:32;not null"`
	Namespace      ASCII `gorm:"column:namespace;size:200;not null;uniqueIndex:idx_billing_inbox_event,priority:1;index:idx_billing_inbox_due,priority:1;index:idx_billing_inbox_state,priority:1"`
	EventID        ASCII `gorm:"column:event_id;size:255;not null;uniqueIndex:idx_billing_inbox_event,priority:2"`
	Type           ASCII `gorm:"column:type;size:100;not null"`
	CustomerID     ASCII `gorm:"column:customer_id;size:255;not null"`
	SubscriptionID ASCII `gorm:"column:subscription_id;size:255;not null"`
	CheckoutID     ASCII `gorm:"column:checkout_id;size:255;not null"`
	State          ASCII `gorm:"column:state;size:16;not null;index:idx_billing_inbox_state,priority:2"` // pending, done or dead
	LeaseColumns   `gorm:"embedded"`
	Attempts       int    `gorm:"column:attempts;not null"`
	DueAt          Micros `gorm:"column:due_at;not null;index:idx_billing_inbox_due,priority:2"`
	ErrorCode      ASCII  `gorm:"column:error_code;size:64;not null"`
	ReceivedAt     Micros `gorm:"column:received_at;not null"`
	CompletedAt    Micros `gorm:"column:completed_at;not null"`
}

// AuditEntry is a change of a subject's access. Entries are only ever added.
type AuditEntry struct {
	ID            ASCII    `gorm:"column:id;primaryKey;size:32;not null"`
	Namespace     ASCII    `gorm:"column:namespace;size:200;not null"`
	SubjectID     ASCII    `gorm:"column:subject_id;size:32;not null;index:idx_billing_audit_subject,priority:1"`
	Actor         ASCII    `gorm:"column:actor;size:128;not null"`
	Before        ASCII    `gorm:"column:before_state;size:255;not null"` // plan/offer/status/reason
	After         ASCII    `gorm:"column:after_state;size:255;not null"`
	CorrelationID ASCII    `gorm:"column:correlation_id;size:255;not null"` // the provider event, if one caused it
	OccurredAt    Micros   `gorm:"column:occurred_at;not null;index:idx_billing_audit_subject,priority:2"`
	Subject       *Subject `gorm:"foreignKey:SubjectID,Namespace;references:ID,Namespace;constraint:OnUpdate:RESTRICT,OnDelete:RESTRICT"`
}

// Activation is the result of comparing one configuration with the provider. The
// latest one of a fingerprint counts. Entries are only ever added.
type Activation struct {
	ID          ASCII  `gorm:"column:id;primaryKey;size:32;not null"`
	Namespace   ASCII  `gorm:"column:namespace;size:200;not null;index:idx_billing_activations_latest,priority:1"`
	Fingerprint ASCII  `gorm:"column:fingerprint;size:64;not null;index:idx_billing_activations_latest,priority:2"`
	Verified    bool   `gorm:"column:verified;not null"`
	Actor       ASCII  `gorm:"column:actor;size:128;not null"`
	CheckedAt   Micros `gorm:"column:checked_at;not null;index:idx_billing_activations_latest,priority:3"`
}

// SalesChange is an operator's decision to suspend or resume all new sales. The one with the
// highest revision counts, so no clock has a say. Entries are only ever added.
type SalesChange struct {
	ID        ASCII  `gorm:"column:id;primaryKey;size:32;not null"`
	Namespace ASCII  `gorm:"column:namespace;size:200;not null;uniqueIndex:idx_billing_sales_changes_revision,priority:1"`
	Revision  int64  `gorm:"column:revision;not null;uniqueIndex:idx_billing_sales_changes_revision,priority:2"`
	Suspended bool   `gorm:"column:suspended;not null"`
	Actor     ASCII  `gorm:"column:actor;size:128;not null"`
	ChangedAt Micros `gorm:"column:changed_at;not null"`
}

// TableName returns the table's fixed name.
func (SalesChange) TableName() string { return "billing_sales_changes" }

// TableName returns the table's fixed name.
func (Subject) TableName() string { return "billing_subjects" }

// TableName returns the table's fixed name.
func (Customer) TableName() string { return "billing_customers" }

// TableName returns the table's fixed name.
func (Offer) TableName() string { return "billing_offers" }

// TableName returns the table's fixed name.
func (Subscription) TableName() string { return "billing_subscriptions" }

// TableName returns the table's fixed name.
func (Access) TableName() string { return "billing_access" }

// TableName returns the table's fixed name.
func (Operation) TableName() string { return "billing_operations" }

// TableName returns the table's fixed name.
func (InboxEvent) TableName() string { return "billing_inbox" }

// TableName returns the table's fixed name.
func (AuditEntry) TableName() string { return "billing_audit" }

// TableName returns the table's fixed name.
func (Activation) TableName() string { return "billing_activations" }
