package gombit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gin-gonic/gin"
	"github.com/gombit-dev/gombit/auth"
	"github.com/gombit-dev/gombit/cache"
	"github.com/gombit-dev/gombit/config"
	"github.com/gombit-dev/gombit/contract"
	"github.com/gombit-dev/gombit/framework"
	"go.uber.org/zap"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/provider/stripe"
)

const (
	webhookPath = "/billing/webhook/stripe"

	// defaultRequestsPerMinute is plenty for a person, and far below what Stripe allows
	// the whole account.
	defaultRequestsPerMinute = 10

	// cacheTimeout is how long a request waits for the cache. The client of Redis alone would
	// try for longer than the whole request may take.
	cacheTimeout = 2 * time.Second
)

// Action is what a user wants to do with a subject's billing.
type Action string

// The actions.
const (
	ActionView   Action = "view"   // see the plan
	ActionManage Action = "manage" // subscribe, and open the Portal
)

// SubjectFunc says whose billing a signed-in user works with, and returns ErrForbidden if
// the user may not do that. Take the subject from the user and the application's own data,
// never from the request alone. It runs for every request.
type SubjectFunc func(ctx context.Context, user auth.User, action Action) (billing.SubjectRef, error)

// ByUser is a SubjectFunc for applications in which every user has a plan of their own.
func ByUser(_ context.Context, user auth.User, _ Action) (billing.SubjectRef, error) {
	return UserSubject(user), nil
}

// UserSubject is the subject that ByUser returns.
func UserSubject(user auth.User) billing.SubjectRef {
	return billing.SubjectRef{Kind: "user", ID: strconv.FormatUint(uint64(user.ID), 10)}
}

// Options are the application's rules for the routes.
type Options struct {
	Subject SubjectFunc // required
	// RequestsPerMinute limits how often a subject can start a checkout or open the
	// Portal. The default is 10. It is counted in the application's cache.
	RequestsPerMinute int
}

// Mount adds the routes, the webhook and the background work to app. Call it before the
// application runs, and after the hook that closes the database: stop hooks run in reverse.
//
// The routes need Gombit's own authentication, in cookie or in Bearer mode.
func (b *Billing) Mount(app *framework.App, options Options) error {
	cfg := app.Config()
	prefix := cfg.API.Prefix
	switch {
	case options.Subject == nil:
		return fmt.Errorf("%w: Options.Subject is required", billing.ErrUnconfigured)
	case options.RequestsPerMinute < 0:
		return fmt.Errorf("%w: Options.RequestsPerMinute is negative", billing.ErrUnconfigured)
	case !cfg.Auth.Enabled():
		return fmt.Errorf("%w: the routes need authentication; set GOMBIT_JWT_SECRET", billing.ErrUnconfigured)
	case b.rawPath != prefix+webhookPath:
		return fmt.Errorf("%w: pass Billing.Option to framework.New, with the configuration of the application", billing.ErrUnconfigured)
	}
	if options.RequestsPerMinute == 0 {
		options.RequestsPerMinute = defaultRequestsPerMinute
	}
	users, err := auth.NewService(app.DB(), cfg)
	if err != nil {
		return err
	}
	r := &routes{Billing: b, options: options, cache: app.Cache(), log: app.Logger()}
	if cfg.Cache.Driver == config.CacheDriverNoop { // it counts nothing
		r.cache = cache.NewMemory()
	}
	if b.service != nil {
		if err := b.mountWebhook(app, prefix+webhookPath); err != nil {
			return err
		}
		b.runWith(app)
	}
	gate, scheme := users.RequireBearer(), "bearerAuth"
	if cfg.Auth.EffectiveMode() == config.AuthModeCookie {
		gate, scheme = users.RequireCookieSession(), "cookieAuth"
	}
	r.register(app.API(), prefix+"/billing", gate, scheme)
	return nil
}

func (b *Billing) mountWebhook(app *framework.App, path string) error {
	settings, log := b.webhook, app.Logger()
	settings.Report = func(err error) { log.Warn("billing: a webhook delivery was refused", zap.Error(err)) }
	webhook, err := stripe.NewWebhook(settings)
	if err != nil {
		return err
	}
	handler, err := webhook.Handler(b.service)
	if err != nil {
		return err
	}
	app.Router().POST(path, gin.WrapH(handler))
	return nil
}

// runWith does the background work while app runs, as the web process or as a worker.
// Gombit ends the start hooks' context before it calls the stop hooks.
func (b *Billing) runWith(app *framework.App) {
	log := app.Logger()
	done := make(chan struct{})
	close(done) // nothing to wait for until it starts
	app.OnStart(func(ctx context.Context) error {
		if err := b.store.CheckSchema(ctx); err != nil {
			log.Error("billing: its tables cannot be read; are all migrations applied?", zap.Error(err))
		}
		b.sayIfStopped(ctx, log)
		running := make(chan struct{})
		done = running
		go func() {
			defer close(running)
			b.service.Run(ctx, func(err error) { log.Error("billing: background work failed", zap.Error(err)) })
		}()
		return nil
	})
	app.OnStop(func(ctx context.Context) error {
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			return errors.New("billing: the background work did not stop in time; another process continues it")
		}
	})
}

// sayIfStopped logs once why nothing can be sold, which is normal until the first activation.
func (b *Billing) sayIfStopped(ctx context.Context, log *zap.Logger) {
	if err := b.service.CheckActivation(ctx); errors.Is(err, billing.ErrNotActivated) {
		log.Warn("billing: nothing can be sold with these settings: run `gombit billing activate`", zap.Error(err))
	}
	if sales, err := b.service.Sales(ctx); err == nil && sales.Suspended {
		log.Warn("billing: sales are suspended: `gombit billing resume-sales` ends that", zap.String("by", sales.Actor), zap.Time("since", sales.ChangedAt))
	}
}

type routes struct {
	*Billing
	options Options
	cache   cache.Cache
	log     *zap.Logger
}

func (r *routes) register(api huma.API, prefix string, gate func(huma.Context, func(huma.Context)), scheme string) {
	tags := []string{"Billing"}
	huma.Register(api, huma.Operation{
		OperationID: "billing-plans", Method: http.MethodGet, Path: prefix + "/plans", Tags: tags,
		Summary: "List the plans and what they cost",
	}, r.plans)

	secured := func(operation huma.Operation, errors ...int) huma.Operation {
		operation.Tags, operation.Middlewares = tags, huma.Middlewares{gate}
		operation.Security = []map[string][]string{{scheme: {}}}
		operation.Errors = append([]int{http.StatusUnauthorized, http.StatusForbidden, http.StatusServiceUnavailable}, errors...)
		return operation
	}
	huma.Register(api, secured(huma.Operation{
		OperationID: "billing-status", Method: http.MethodGet, Path: prefix + "/status",
		Summary:     "Return the current plan and what it allows",
		Description: "The last confirmed state. A payment shows up here a few seconds after it was made.",
	}), r.status)
	huma.Register(api, secured(huma.Operation{
		OperationID: "billing-checkout", Method: http.MethodPost, Path: prefix + "/checkout",
		Summary: "Start a subscription",
		Description: "Returns the payment page. Repeating the request with the same request_key is safe, also after a 503. " +
			"The code of a 409 says what to do: " + CodeCheckoutOpen + ", " + CodeCheckoutClosed + " (use a new request_key), " +
			CodeAlreadySubscribed + " (open the Portal), " + CodeReviewNeeded + " or conflict.",
	}, http.StatusConflict, http.StatusTooManyRequests), r.checkout)
	huma.Register(api, secured(huma.Operation{
		OperationID: "billing-portal", Method: http.MethodPost, Path: prefix + "/portal",
		Summary:     "Open the page where the subscription is managed",
		Description: "Returns a link that works for a short time. 404 if there was never a subscription.",
	}, http.StatusNotFound, http.StatusTooManyRequests), r.portal)
}

// The names of these types are also those of the schemas in the OpenAPI document.

type billingPlans struct {
	Plans []billingPlan `json:"plans" nullable:"false"`
}

type billingPlan struct {
	Key      string           `json:"key" example:"pro"`
	Label    string           `json:"label" example:"Pro"`
	Default  bool             `json:"default" doc:"The plan of everyone without a subscription"`
	Features []string         `json:"features" nullable:"false"`
	Limits   map[string]int64 `json:"limits" doc:"A limit that is missing is not granted"`
	Offers   []billingOffer   `json:"offers" nullable:"false" doc:"Empty if the plan cannot be bought"`
}

type billingOffer struct {
	Key         string `json:"key" example:"pro-monthly-usd-v1"`
	AmountMinor int64  `json:"amount_minor" example:"1900" doc:"In the smallest unit of the currency"`
	MinorDigits int    `json:"minor_digits" example:"2" doc:"How many digits of amount_minor come after the decimal point. Other lists, such as JavaScript's Intl, can differ."`
	Currency    string `json:"currency" example:"USD"`
	Interval    string `json:"interval" enum:"month,year"`
}

type billingStatus struct {
	Plan          string           `json:"plan" example:"pro"`
	Status        string           `json:"status" doc:"The state of the subscription at the provider, or none" example:"active"`
	Reason        string           `json:"reason" doc:"Why this plan applies" example:"active"`
	Canceling     bool             `json:"canceling" doc:"The subscription ends with the paid period"`
	ReviewNeeded  bool             `json:"review_needed" doc:"An operator has to look at it"`
	ValidUntil    *time.Time       `json:"valid_until,omitempty" doc:"When a paid plan has to be confirmed again"`
	PaidThrough   *time.Time       `json:"paid_through,omitempty" doc:"The end of the period that is paid for"`
	GraceUntil    *time.Time       `json:"grace_until,omitempty" doc:"How long the plan stays after paid_through while the renewal is being charged"`
	LastConfirmed *time.Time       `json:"last_confirmed,omitempty" doc:"When the provider last confirmed this"`
	Features      []string         `json:"features" nullable:"false"`
	Limits        map[string]int64 `json:"limits" doc:"A limit that is missing is not granted"`
}

type billingCheckout struct {
	URL       string    `json:"url" doc:"Send the browser there, and do not keep it"`
	ExpiresAt time.Time `json:"expires_at"`
}

type billingPortal struct {
	URL string `json:"url" doc:"Send the browser there, and do not keep it"`
}

type output[T any] struct {
	CacheControl string `header:"Cache-Control"`
	Body         contract.Data[T]
}

// private keeps personal answers and links out of every cache.
func private[T any](data T) *output[T] {
	return &output[T]{CacheControl: "no-store", Body: contract.Data[T]{Data: data}}
}

type checkoutInput struct {
	Body struct {
		Offer      string `json:"offer" minLength:"1" maxLength:"64" example:"pro-monthly-usd-v1"`
		RequestKey string `json:"request_key" minLength:"1" maxLength:"128" pattern:"^[A-Za-z0-9._:-]+$" doc:"A random value for this action, such as a UUID. Send the same one when repeating the request."`
	}
}

func texts[T ~string](keys []T) []string {
	out := make([]string, len(keys))
	for i, key := range keys {
		out[i] = string(key)
	}
	return out
}

func limits(from map[billing.LimitKey]int64) map[string]int64 {
	out := make(map[string]int64, len(from))
	for key, limit := range from {
		out[string(key)] = limit
	}
	return out
}

func (r *routes) plans(context.Context, *struct{}) (*output[billingPlans], error) {
	offers := map[billing.PlanKey][]billingOffer{}
	for _, offer := range r.catalog.Offers() {
		if offer.Archived || r.service == nil {
			continue
		}
		digits, _ := offer.Currency.MinorUnits() // the catalog has no currency without
		offers[offer.Plan] = append(offers[offer.Plan], billingOffer{
			Key: string(offer.Key), AmountMinor: offer.AmountMinor, MinorDigits: digits, Currency: string(offer.Currency), Interval: string(offer.Interval),
		})
	}
	list := billingPlans{Plans: []billingPlan{}}
	for _, plan := range r.catalog.Plans() {
		if plan.Archived {
			continue
		}
		list.Plans = append(list.Plans, billingPlan{
			Key: string(plan.Key), Label: plan.Label, Default: plan.Key == r.catalog.DefaultPlan().Key,
			Features: texts(plan.Features), Limits: limits(plan.Limits), Offers: append([]billingOffer{}, offers[plan.Key]...),
		})
	}
	return &output[billingPlans]{Body: contract.Data[billingPlans]{Data: list}}, nil
}

func (r *routes) status(ctx context.Context, _ *struct{}) (*output[billingStatus], error) {
	subject, err := r.subject(ctx, ActionView)
	if err != nil {
		return nil, r.fail(ctx, "status", err)
	}
	now, err := r.Entitlements(ctx, subject)
	if err != nil {
		return nil, r.fail(ctx, "status", err)
	}
	return private(billingStatus{
		Plan: string(now.Plan), Status: string(now.Status), Reason: string(now.Reason),
		Canceling: now.Canceling, ReviewNeeded: now.Quarantined,
		ValidUntil: optional(now.ValidUntil), PaidThrough: optional(now.PaidThrough), GraceUntil: optional(now.GraceUntil),
		LastConfirmed: optional(now.ObservedAt),
		Features:      texts(now.Features()), Limits: limits(now.Limits()),
	}), nil
}

func optional(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func (r *routes) checkout(ctx context.Context, input *checkoutInput) (*output[billingCheckout], error) {
	subject, err := r.manage(ctx)
	if err != nil {
		return nil, r.fail(ctx, "checkout", err)
	}
	session, err := r.service.Checkout(ctx, billing.Purchase{
		Subject: subject, Offer: billing.OfferKey(input.Body.Offer), RequestKey: input.Body.RequestKey,
	})
	if err != nil {
		return nil, r.fail(ctx, "checkout", err)
	}
	return private(billingCheckout{URL: session.URL, ExpiresAt: session.ExpiresAt}), nil
}

func (r *routes) portal(ctx context.Context, _ *struct{}) (*output[billingPortal], error) {
	subject, err := r.manage(ctx)
	if err != nil {
		return nil, r.fail(ctx, "portal", err)
	}
	portal, err := r.service.Portal(ctx, subject)
	if err != nil {
		return nil, r.fail(ctx, "portal", err)
	}
	return private(billingPortal{URL: portal.URL}), nil
}

func (r *routes) subject(ctx context.Context, action Action) (billing.SubjectRef, error) {
	user, ok := auth.UserFromContext(ctx)
	if !ok {
		return billing.SubjectRef{}, contract.WithContext(ctx, contract.Authentication("sign in first"))
	}
	return r.options.Subject(ctx, user, action)
}

// manage returns the subject if the user may manage it and has not asked too often.
func (r *routes) manage(ctx context.Context) (billing.SubjectRef, error) {
	subject, err := r.subject(ctx, ActionManage)
	if err != nil {
		return billing.SubjectRef{}, err
	}
	if r.service == nil {
		return billing.SubjectRef{}, billing.ErrUnconfigured
	}
	counting, cancel := context.WithTimeout(ctx, cacheTimeout)
	defer cancel()
	count, err := cache.IncrementTTL(counting, r.cache, "billing:requests:"+subject.String(), 1, time.Minute)
	if err != nil {
		// Customers can still pay without the cache. Gombit's own limits do the same.
		r.log.Warn("billing: requests are not limited, since the cache does not answer", zap.Error(err))
		return subject, nil
	}
	if count > int64(r.options.RequestsPerMinute) {
		return billing.SubjectRef{}, huma.ErrorWithHeaders(
			contract.WithContext(ctx, contract.RateLimited("too many requests; try again in a minute")),
			http.Header{"Retry-After": {"60"}})
	}
	return subject, nil
}

// fail logs what the user cannot do anything about, and returns the answer. That Billing is
// off, or that an operator has suspended sales, is no reason to log.
func (r *routes) fail(ctx context.Context, route string, err error) error {
	answer := Error(ctx, err)
	var status huma.StatusError
	off := r.service == nil && errors.Is(err, billing.ErrUnconfigured) || errors.Is(err, billing.ErrSalesSuspended)
	if !off && errors.As(answer, &status) && status.GetStatus() >= http.StatusInternalServerError {
		r.log.Error("billing: request failed", zap.String("route", route),
			zap.String("request_id", framework.GetRequestIDFromContext(ctx)), zap.Error(err))
	}
	return answer
}
