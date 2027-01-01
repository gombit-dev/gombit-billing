package gombit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/gombit-dev/gombit/config"
	"github.com/gombit-dev/gombit/database"
	"github.com/spf13/cobra"
	"gorm.io/gorm"

	"github.com/gombit-dev/gombit-billing/billing"
)

// maxWait is how long due work may wait before doctor says that nobody does it.
const maxWait = 5 * time.Minute

// Command returns `billing`, the commands for operators. Add it to the application's
// gombit command with cli.AddCommand. open is the function that the server uses too, so
// that both have the same catalog.
//
// Whoever can run it can already read the application's database and secrets. It does not
// check a user's permissions, and what it changes is recorded with the --actor.
func Command(open func(*gorm.DB) (*Billing, error)) *cobra.Command {
	c := &commands{open: open}
	root := &cobra.Command{
		Use:   "billing",
		Short: "Check and repair the subscriptions of this application",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	root.PersistentFlags().StringVar(&c.actor, "actor", defaultActor(), "who is recorded in the audit trail")

	var online bool
	doctor := c.command("doctor", "Check settings, tables, activation and the work that needs a look", 0,
		func(ctx context.Context, out io.Writer, b *Billing, _ []string) error {
			return doctor(ctx, out, b, online)
		})
	doctor.Flags().BoolVar(&online, "online", false, "also compare prices and the Portal at Stripe, without recording the result")

	activate := c.command("activate", "Compare the configuration with Stripe, and allow sales if it matches", 0,
		func(ctx context.Context, out io.Writer, b *Billing, _ []string) error {
			if err := b.service.Activate(ctx, c.actor); err != nil {
				return err
			}
			_, err := fmt.Fprintf(out, "Active in %s mode. Activate again after a change of offers, keys or the Portal.\n", b.service.Namespace().Mode)
			return err
		})

	deactivate := c.command("deactivate", "Stop sales and the Portal until the next activate; subscribers keep their plan", 0,
		func(ctx context.Context, out io.Writer, b *Billing, _ []string) error {
			if err := b.service.Deactivate(ctx, c.actor); err != nil {
				return err
			}
			_, err := fmt.Fprintln(out, "Nothing can be sold until `gombit billing activate`.")
			return err
		})

	var subject string
	var all bool
	reconcile := c.command("reconcile", "Ask Stripe for the current state of one subject, or of all", 0,
		func(ctx context.Context, out io.Writer, b *Billing, _ []string) error {
			if all {
				n, err := b.service.ReconcileAll(ctx)
				if err != nil {
					return err
				}
				_, err = fmt.Fprintf(out, "%d subjects are due. The running application asks Stripe about one after the other.\n", n)
				return err
			}
			kind, id, _ := strings.Cut(subject, ":")
			ref := billing.SubjectRef{Kind: kind, ID: id}
			if err := ref.Validate(); err != nil {
				return fmt.Errorf("--subject must be kind:id, such as user:42: %w", err)
			}
			if err := b.service.Reconcile(ctx, ref, c.actor); err != nil {
				return err
			}
			now, err := b.service.Entitlements(ctx, ref)
			if err != nil {
				return err
			}
			if now.ObservedAt.IsZero() {
				_, err = fmt.Fprintf(out, "%s has never started a checkout, so Stripe was not asked. The plan is %s.\n", ref, now.Plan)
				return err
			}
			_, err = fmt.Fprintf(out, "%s: plan %s, status %s (%s)\n", ref, now.Plan, now.Status, now.Reason)
			return err
		})
	reconcile.Flags().StringVar(&subject, "subject", "", "whose, as kind:id")
	reconcile.Flags().BoolVar(&all, "all", false, "everyone who has ever started a checkout")
	reconcile.MarkFlagsOneRequired("subject", "all")
	reconcile.MarkFlagsMutuallyExclusive("subject", "all")

	root.AddCommand(doctor, activate, deactivate, reconcile, c.subjects(), c.events(), c.operations())
	return root
}

type commands struct {
	open  func(*gorm.DB) (*Billing, error)
	actor string
}

// command opens the application's database and Billing for run.
func (c *commands) command(use, short string, args int, run func(context.Context, io.Writer, *Billing, []string) error) *cobra.Command {
	return &cobra.Command{
		Use: use, Short: short, Args: cobra.ExactArgs(args), SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load() // also reads .env, so it comes first
			if err != nil {
				return err
			}
			db, err := database.Open(cfg.Database)
			if err != nil {
				return errors.New("open the database: " + config.SanitizeError(err, cfg))
			}
			defer func() { _ = db.Close() }()
			b, err := c.open(db.DB)
			if err != nil {
				return err
			}
			if b.service == nil {
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "Billing is off (%s=%s): everyone has the plan %q.\n", EnvProvider, ProviderNone, b.catalog.DefaultPlan().Key)
				if use != "doctor" {
					err = errors.Join(err, fmt.Errorf("%w: %s is %s", billing.ErrUnconfigured, EnvProvider, ProviderNone))
				}
				return err
			}
			if err := run(cmd.Context(), cmd.OutOrStdout(), b, args); err != nil {
				return errors.New(config.SanitizeError(err, cfg))
			}
			return nil
		},
	}
}

var notForActor = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func defaultActor() string {
	if user := notForActor.ReplaceAllString(os.Getenv("USER"), "-"); user != "" && len(user) <= 64 {
		return "cli:" + user
	}
	return "cli"
}

func doctor(ctx context.Context, out io.Writer, b *Billing, online bool) error {
	failed := false
	say := func(ok bool, what string) {
		mark := "ok     "
		if !ok {
			mark, failed = "PROBLEM", true
		}
		_, _ = fmt.Fprintln(out, mark, what)
	}
	namespace := b.service.Namespace()
	say(true, fmt.Sprintf("settings: %s, %s mode, account %s, app %q (namespace %s)", namespace.Provider, namespace.Mode, namespace.Account, namespace.App, namespace))

	health, err := b.service.Health(ctx)
	if err = errors.Join(b.store.CheckSchema(ctx), err); err != nil {
		say(false, "database: are all migrations applied? "+strings.ReplaceAll(err.Error(), "\n", "; "))
		return errors.New("billing: doctor found problems")
	}
	say(true, "database")
	inactive := false
	switch err := b.service.CheckActivation(ctx); {
	case err == nil:
		say(true, "activation")
	case errors.Is(err, billing.ErrNotActivated):
		inactive = true
		say(false, "activation: nothing can be sold; run `gombit billing activate`")
	default:
		say(false, "activation: "+err.Error())
	}
	if online {
		if err := b.service.CheckSetup(ctx); err != nil {
			say(false, "Stripe: "+err.Error())
		} else {
			say(true, "Stripe: account, prices and Portal match")
		}
	}

	due, since := health.Due, health.DueSince
	if !inactive && health.DueOperations > 0 {
		due += health.DueOperations
		if since.IsZero() || health.DueOperationsSince.Before(since) {
			since = health.DueOperationsSince
		}
	}
	work := fmt.Sprintf("background work: %d due", due)
	late := b.clock.Now().Sub(since)
	if waits := due > 0 && late > maxWait; waits {
		say(false, fmt.Sprintf("%s, the oldest for %s; is the application running?", work, late.Round(time.Minute)))
	} else {
		say(true, work)
	}
	for _, check := range []struct {
		count      int
		what, look string
	}{
		{health.DeadEvents, "events that Billing gave up", "events list --state dead"},
		{health.QuarantinedOperations, "customers or checkouts that need a decision", "operations list --state quarantined"},
		{health.QuarantinedSubjects, "subjects with subscriptions that Billing does not understand", "subjects"},
		{health.FailingSubjects, "subjects that could not be reconciled the last time", "subjects"},
		{health.LapsedSubjects, "subjects that lost a paid plan because Stripe did not confirm it in time", "subjects"},
	} {
		text := fmt.Sprintf("%d %s", check.count, check.what)
		if check.count > 0 {
			text += "; see `gombit billing " + check.look + "`"
		}
		say(check.count == 0, text)
	}
	if inactive && health.DueOperations > 0 {
		_, _ = fmt.Fprintf(out, "note    %d checkouts or customers wait for the activation\n", health.DueOperations)
	}
	if health.UnlinkedEvents > 0 {
		_, _ = fmt.Fprintf(out, "note    %d events belong to customers that this application did not create\n", health.UnlinkedEvents)
	}
	if failed {
		return errors.New("billing: doctor found problems")
	}
	return nil
}

func (c *commands) subjects() *cobra.Command {
	var limit int
	cmd := c.command("subjects", "List the subjects that need a look", 0,
		func(ctx context.Context, out io.Writer, b *Billing, _ []string) error {
			found, err := b.service.SubjectProblems(ctx, limit)
			if err != nil {
				return err
			}
			rows := [][]any{{"SUBJECT", "PLAN", "STATUS", "REASON", "PROBLEM", "FAILURES", "ERROR", "NEXT TRY"}}
			for _, s := range found {
				var what []string
				if s.Quarantined {
					what = append(what, "quarantined")
				}
				if s.Lapsed {
					what = append(what, "lapsed")
				}
				if s.Failures > 0 {
					what = append(what, "failing")
				}
				rows = append(rows, []any{s.Subject, s.Plan, s.Status, s.Reason, strings.Join(what, ","), s.Failures, s.ErrorCode, s.NextSync})
			}
			return table(out, rows)
		})
	limitFlag(cmd, &limit)
	return cmd
}

func (c *commands) events() *cobra.Command {
	var limit int
	var state string
	list := c.command("list", "List received events, the latest first", 0,
		func(ctx context.Context, out io.Writer, b *Billing, _ []string) error {
			found, err := b.service.Events(ctx, billing.EventState(state), limit)
			if err != nil {
				return err
			}
			rows := [][]any{{"EVENT", "TYPE", "CUSTOMER", "STATE", "ATTEMPTS", "ERROR", "RECEIVED"}}
			for _, e := range found {
				rows = append(rows, []any{e.ID, e.Type, e.CustomerID, e.State, e.Attempts, e.ErrorCode, e.ReceivedAt})
			}
			return table(out, rows)
		})
	limitFlag(list, &limit)
	list.Flags().StringVar(&state, "state", "", "only pending, done or dead")
	retry := c.command("retry <event>", "Process a dead event again", 1,
		func(ctx context.Context, out io.Writer, b *Billing, args []string) error {
			if err := b.service.RetryEvent(ctx, args[0], c.actor); err != nil {
				return err
			}
			_, err := fmt.Fprintln(out, "The running application processes it in a few seconds.")
			return err
		})
	return group("events", "List received events, and retry dead ones", list, retry)
}

func (c *commands) operations() *cobra.Command {
	var limit int
	var state string
	list := c.command("list", "List customers and checkouts that Billing created, the latest first", 0,
		func(ctx context.Context, out io.Writer, b *Billing, _ []string) error {
			found, err := b.service.Operations(ctx, billing.OperationState(state), limit)
			if err != nil {
				return err
			}
			rows := [][]any{{"OPERATION", "KIND", "SUBJECT", "OFFER", "STATE", "ATTEMPTS", "ERROR", "CREATED"}}
			for _, o := range found {
				rows = append(rows, []any{o.ID, o.Kind, o.Subject, o.Offer, o.State, o.Attempts, o.ErrorCode, o.CreatedAt})
			}
			return table(out, rows)
		})
	limitFlag(list, &limit)
	list.Flags().StringVar(&state, "state", "", "only pending, open, quarantined, succeeded, expired or failed")
	inspect := c.command("inspect <operation>", "Show one operation", 1,
		func(ctx context.Context, out io.Writer, b *Billing, args []string) error {
			o, err := b.service.Operation(ctx, billing.OperationID(args[0]))
			if err != nil {
				return err
			}
			return table(out, operationRows(o))
		})
	release := c.command("release <operation>", "End a quarantine, after asking Stripe what exists", 1,
		func(ctx context.Context, out io.Writer, b *Billing, args []string) error {
			o, err := b.service.Release(ctx, billing.OperationID(args[0]), c.actor)
			if err != nil {
				return err
			}
			return table(out, operationRows(o))
		})
	return group("operations", "List, inspect and release customers and checkouts", list, inspect, release)
}

func operationRows(o billing.Operation) [][]any {
	return [][]any{
		{"operation", o.ID}, {"kind", o.Kind}, {"subject", o.Subject}, {"offer", o.Offer}, {"price", o.PriceID},
		{"state", o.State}, {"error", o.ErrorCode}, {"attempts", o.Attempts},
		{"customer", o.CustomerID}, {"checkout", o.CheckoutID},
		{"created", o.CreatedAt}, {"first sent", o.FirstAttemptAt}, {"due", o.DueAt},
	}
}

func group(use, short string, children ...*cobra.Command) *cobra.Command {
	cmd := &cobra.Command{
		Use: use, Short: short, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(children...)
	return cmd
}

func limitFlag(cmd *cobra.Command, limit *int) {
	cmd.Flags().IntVar(limit, "limit", 50, "how many to show at most")
}

func table(out io.Writer, rows [][]any) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, row := range rows {
		cells := make([]string, len(row))
		for i, value := range row {
			if at, ok := value.(time.Time); ok {
				value = ""
				if !at.IsZero() {
					value = at.UTC().Format(time.RFC3339)
				}
			}
			if cells[i] = fmt.Sprint(value); cells[i] == "" {
				cells[i] = "-"
			}
		}
		if _, err := fmt.Fprintln(w, strings.Join(cells, "\t")); err != nil {
			return err
		}
	}
	return w.Flush()
}
