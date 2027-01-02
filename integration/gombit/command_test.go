package gombit_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gombit-dev/gombit/auth"
	"github.com/gombit-dev/gombit/cli"
	"github.com/gombit-dev/gombit/config"
	"github.com/gombit-dev/gombit/database"
	"gorm.io/gorm"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/billingtest"
	"github.com/gombit-dev/gombit-billing/integration/gombit"
	"github.com/gombit-dev/gombit-billing/store/gormstore"
)

// operator runs `gombit billing …` as the application's own command does: it loads the
// configuration and opens the database by itself.
type operator struct {
	t        *testing.T
	db       *database.DB
	provider *billingtest.Provider
	clock    *billingtest.Clock
	settings map[string]string
}

func newOperator(t *testing.T) *operator {
	t.Helper()
	t.Chdir(t.TempDir()) // without a .env
	t.Setenv("USER", "ada lovelace")
	dsn := "file:" + filepath.Join(t.TempDir(), "app.db") + "?_fk=1"
	t.Setenv("GOMBIT_DATABASE_DRIVER", "sqlite")
	t.Setenv("GOMBIT_DATABASE_DSN", dsn)
	t.Setenv("GOMBIT_JWT_SECRET", jwtSecret)
	db, err := database.Open(config.DatabaseConfig{Driver: config.DatabaseDriverSQLite, DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.AutoMigrate(append(auth.Models(), gormstore.Models()...)...); err != nil {
		t.Fatal(err)
	}
	clock := billingtest.NewClock(time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC))
	o := &operator{t: t, db: db, clock: clock, provider: billingtest.NewProvider(clock), settings: settings}
	o.provider.SetSetup(matching(t))
	return o
}

func (o *operator) open(db *gorm.DB) (*gombit.Billing, error) {
	return gombit.Open(db, gombit.Config{
		Catalog: catalog(o.t), App: "shop", Getenv: func(name string) string { return o.settings[name] },
		Provider: o.provider, Clock: o.clock,
	})
}

func (o *operator) service() *billing.Service {
	o.t.Helper()
	b, err := o.open(o.db.DB)
	if err != nil {
		o.t.Fatal(err)
	}
	return b.Service()
}

func (o *operator) run(args ...string) (string, error) {
	o.t.Helper()
	var out bytes.Buffer
	root := cli.NewRoot(&out, io.Discard)
	cli.AddCommand(root, gombit.Command(o.open))
	err := cli.ExecuteRoot(context.Background(), root, append([]string{"billing"}, args...))
	wantNoSecret(o.t, out.String())
	if err != nil {
		wantNoSecret(o.t, err.Error())
	}
	return out.String(), err
}

// want runs a command that works, and looks for texts in what it prints.
func (o *operator) want(args string, texts ...string) string {
	o.t.Helper()
	out, err := o.run(strings.Fields(args)...)
	if err != nil {
		o.t.Fatalf("%s: %v\n%s", args, err, out)
	}
	o.contains(args, out, texts)
	return out
}

func (o *operator) contains(args, out string, texts []string) {
	o.t.Helper()
	for _, text := range texts {
		if !strings.Contains(out, text) {
			o.t.Errorf("%s printed:\n%s\nwant %q", args, out, text)
		}
	}
}

// fails runs a command that does not work, and looks for texts in its output and error.
func (o *operator) fails(args string, texts ...string) {
	o.t.Helper()
	out, err := o.run(strings.Fields(args)...)
	if err == nil {
		o.t.Fatalf("%s worked:\n%s", args, out)
	}
	o.contains(args, out+err.Error(), texts)
}

func (o *operator) actors() string {
	o.t.Helper()
	var actors []string
	if err := o.db.Model(&gormstore.AuditEntry{}).Order("occurred_at, id").Pluck("actor", &actors).Error; err != nil {
		o.t.Fatal(err)
	}
	return strings.Join(actors, " ")
}

func TestCommand_ActivateAndDoctor(t *testing.T) {
	o := newOperator(t)
	o.fails("doctor", "PROBLEM activation", "gombit billing activate", "ok      settings: stripe, test mode, account acct_1, app \"shop\"")

	good := matching(t)
	bad := good
	bad.Prices = good.Prices[:1]
	o.provider.SetSetup(bad)
	o.fails("activate", "pro-annual-usd-v1")
	o.fails("doctor --online", "PROBLEM Stripe", "PROBLEM activation")

	o.provider.SetSetup(good)
	o.clock.Advance(time.Minute)
	o.want("doctor --help", "--online")
	o.fails("doctor --online", "ok      Stripe", "PROBLEM activation")
	o.fails("doctor", "PROBLEM activation") // the first one only looked
	o.want("activate", "Active in test mode")
	if out := o.want("doctor --online", "ok      activation", "ok      Stripe"); strings.Contains(out, "PROBLEM") {
		t.Errorf("doctor printed:\n%s", out)
	}
	o.want("deactivate --actor support:bob", "Nothing can be sold", "suspend-sales")
	o.fails("doctor", "PROBLEM activation")
	o.clock.Advance(time.Minute)
	o.want("activate")
	var check gormstore.Activation
	if err := o.db.Order("checked_at DESC, verified DESC").First(&check).Error; err != nil || check.Actor != "cli:ada-lovelace" {
		t.Errorf("activation = %+v, %v", check, err)
	}

	if err := o.db.Migrator().DropTable(&gormstore.AuditEntry{}); err != nil {
		t.Fatal(err)
	}
	o.fails("doctor", "PROBLEM database", "migrations", "billing_audit")
}

func TestCommand_Repairs(t *testing.T) {
	o := newOperator(t)
	o.want("activate")
	service, ctx := o.service(), context.Background()
	subject := billing.SubjectRef{Kind: "user", ID: "1"}

	// A customer whose subscription has a price that Billing does not know.
	if _, err := service.Checkout(ctx, billing.Purchase{Subject: subject, Offer: "pro-monthly-usd-v1", RequestKey: "a"}); err != nil {
		t.Fatal(err)
	}
	checkout := o.provider.Checkouts()[0]
	paid := billing.Subscription{
		ID: "sub_1", CustomerID: checkout.CustomerID, Mode: billing.ModeTest, Status: billing.StatusActive,
		Collection: billing.CollectionAutomatic, Payment: billing.PaymentCard, LatestInvoice: billing.InvoicePaid,
		Items: []billing.SubscriptionItem{billingtest.PaidItem("price_foreign", o.clock.Now(), o.clock.Now().AddDate(0, 1, 0))},
	}
	o.provider.SetSubscriptions(checkout.CustomerID, paid)
	o.want("reconcile --subject user:1", "user:1: plan free")
	o.want("subjects", "user:1", "quarantined")
	o.fails("doctor", "namespace stripe/acct_1/test/shop", "PROBLEM 1 subjects with subscriptions that Billing does not understand; see `gombit billing subjects`")

	o.clock.Advance(time.Minute)
	paid.Items[0].PriceID, paid.Items[0].Paid.PriceID = "price_month", "price_month"
	o.provider.SetSubscriptions(checkout.CustomerID, paid)
	o.want("reconcile --subject user:1 --actor support:bob", "user:1: plan pro, status active (active)")
	if actors := o.actors(); !strings.HasSuffix(actors, "support:bob") {
		t.Errorf("actors = %q", actors)
	}
	o.fails("reconcile --subject user", "kind:id")
	o.fails("reconcile", "subject", "all")
	o.fails("reconcile --all --subject user:1", "subject", "all")
	o.want("reconcile --all", "1 subjects are due")
	o.fails("reconcile --subject user:1 --actor no/slashes", "actor")
	o.want("reconcile --subject user:2", "user:2 has never started a checkout, so Stripe was not asked")

	// An event that failed until Billing gave up.
	if _, err := service.Receive(ctx, billing.Event{ID: "evt_1", Type: "invoice.paid", CustomerID: checkout.CustomerID}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Receive(ctx, billing.Event{ID: "evt_2", Type: "invoice.paid", CustomerID: "cus_foreign"}); err != nil {
		t.Fatal(err)
	}
	if err := o.db.Model(&gormstore.InboxEvent{}).Where("event_id = ?", "evt_1").
		Updates(map[string]any{"state": "dead", "due_at": 0, "error_code": "unavailable"}).Error; err != nil {
		t.Fatal(err)
	}
	o.want("events list --state dead", "evt_1", "unavailable")
	o.want("events list --limit 1", "EVENT")
	o.fails("events list --limit 0", "limit")
	o.fails("events list --state daed", "no event has the state")
	o.fails("operations list --state quarantine", "no operation has the state")
	o.fails("doctor", "PROBLEM 1 events that Billing gave up; see `gombit billing events list --state dead`")
	o.want("events retry evt_1")
	if out := o.want("events list --state dead"); strings.Contains(out, "evt_1") {
		t.Errorf("events:\n%s", out)
	}
	o.fails("events retry evt_2", "conflict")
	o.fails("events retry evt_3", "not found")

	// Nobody does the work.
	o.clock.Advance(20 * time.Minute)
	o.fails("doctor", "PROBLEM background work", "is the application running?")

	// Stripe is away, until paid access ends.
	o.provider.Fail(billingtest.OpSubscriptions, billingtest.Fault{Kind: billing.ProviderUnavailable})
	o.fails("reconcile --subject user:1", "unavailable")
	o.fails("doctor", "PROBLEM 1 subjects that could not be reconciled", "ok      0 subjects that lost a paid plan")
	o.clock.Advance(25 * time.Hour)
	o.fails("doctor", "PROBLEM 1 subjects that lost a paid plan")
	o.want("subjects", "lapsed,failing")
}

// Open checkouts are looked at while sales are stopped too, since they can have been paid.
func TestCommand_DoctorWhileStopped(t *testing.T) {
	o := newOperator(t)
	o.want("activate")
	subject := billing.SubjectRef{Kind: "user", ID: "1"}
	if _, err := o.service().Checkout(context.Background(), billing.Purchase{Subject: subject, Offer: "pro-monthly-usd-v1", RequestKey: "a"}); err != nil {
		t.Fatal(err)
	}
	o.clock.Advance(time.Hour)
	o.fails("doctor", "PROBLEM background work: 1 due", "is the application running?")
	o.want("deactivate")
	o.fails("doctor", "PROBLEM activation", "PROBLEM background work: 1 due", "is the application running?")
	if n, err := o.service().RecoverOperations(context.Background(), 10); n != 1 || err != nil {
		t.Errorf("RecoverOperations = %d, %v", n, err)
	}
	o.fails("doctor", "PROBLEM activation", "ok      background work: 0 due")
}

func TestCommand_SuspendSales(t *testing.T) {
	o := newOperator(t)
	o.fails("suspend-sales --actor no/slashes", "actor")
	o.want("suspend-sales --actor support:bob", "Nothing new can be sold", "operations list --state open")
	o.fails("doctor", "PROBLEM sales: suspended by support:bob since 2027-01-01T", "gombit billing resume-sales")
	o.want("activate", "Active in test mode", "Nothing can be sold yet: suspended by support:bob")
	checkout := func() error {
		_, err := o.service().Checkout(context.Background(), billing.Purchase{
			Subject: billing.SubjectRef{Kind: "user", ID: "1"}, Offer: "pro-monthly-usd-v1", RequestKey: "a",
		})
		return err
	}
	if err := checkout(); !errors.Is(err, billing.ErrSalesSuspended) {
		t.Errorf("Checkout = %v, want ErrSalesSuspended", err)
	}
	o.want("resume-sales", "Sales are possible again")
	o.want("doctor", "ok      sales: not suspended", "ok      activation")
	if err := checkout(); err != nil {
		t.Error(err)
	}
	o.clock.Advance(time.Second)
	o.want("deactivate")
	o.want("suspend-sales")
	o.fails("resume-sales", "no longer suspended", "not activated")
	o.fails("doctor", "ok      sales: not suspended", "PROBLEM activation")
}

func TestCommand_Operations(t *testing.T) {
	o := newOperator(t)
	o.want("activate")
	subject := billing.SubjectRef{Kind: "user", ID: "1"}
	if _, err := o.service().Checkout(context.Background(), billing.Purchase{Subject: subject, Offer: "pro-monthly-usd-v1", RequestKey: "a"}); err != nil {
		t.Fatal(err)
	}
	var stored gormstore.Operation
	if err := o.db.Where("kind = ?", "checkout").First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	id := string(stored.ID)
	o.want("operations list", id, "customer", "checkout", "user:1", "open")
	o.fails("operations release "+id, "conflict")
	if err := o.db.Model(&stored).Updates(map[string]any{"state": "quarantined", "error_code": "ambiguous"}).Error; err != nil {
		t.Fatal(err)
	}
	o.fails("doctor", "PROBLEM 1 customers or checkouts that need a decision; see `gombit billing operations list --state quarantined`")
	o.want("operations inspect "+id, "quarantined", "ambiguous", "pro-monthly-usd-v1")
	o.fails("operations release "+id, "another checkout is open")
	o.provider.SetCheckout(o.provider.Checkouts()[0].ID, billing.CheckoutExpired, "")
	o.want("operations release "+id, "failed")
	o.fails("operations inspect op_missing", "not found")
	if actors := o.actors(); !strings.Contains(actors, "cli:ada-lovelace") {
		t.Errorf("actors = %q", actors)
	}
}

func TestCommand_None(t *testing.T) {
	o := newOperator(t)
	o.settings = map[string]string{gombit.EnvProvider: "none"}
	o.want("doctor", "Billing is off", `"free"`)
	o.fails("activate", "Billing is off")
}

func TestCommand_KeepsSecretsOutOfErrors(t *testing.T) {
	o := newOperator(t)
	t.Setenv("GOMBIT_DATABASE_DSN", "file:/missing/hunter2/app.db")
	if out, err := o.run("doctor"); err == nil || strings.Contains(out+err.Error(), "hunter2") {
		t.Errorf("doctor = %q, %v", out, err)
	}
	t.Setenv("GOMBIT_DATABASE_DSN", "file:"+filepath.Join(t.TempDir(), "x.db"))
	o.settings = with(gombit.EnvWebhookSecret, secretKey)
	o.fails("doctor", "whsec_")
	if _, err := o.open(o.db.DB); !errors.Is(err, billing.ErrUnconfigured) {
		t.Errorf("open = %v", err)
	}
}
