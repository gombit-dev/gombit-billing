package gormstore_test

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	mysqldriver "github.com/go-sql-driver/mysql"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/billingtest"
	"github.com/gombit-dev/gombit-billing/store/gormstore"
)

// The PostgreSQL and MySQL tests need a server on which they may create a database.
// BILLING_TEST_REQUIRE_ALL turns a missing one from a skip into a failure.
const (
	postgresEnv = "BILLING_TEST_POSTGRES_DSN"
	mysqlEnv    = "BILLING_TEST_MYSQL_DSN"
	requireEnv  = "BILLING_TEST_REQUIRE_ALL"
)

// server is one database that all tests share. Each test has its own namespace.
type server struct {
	name string
	env  string                            // empty for SQLite, which needs no server
	open func(t testing.TB) gorm.Dialector // one call per independent connection pool
}

var (
	servers = []server{
		{name: "sqlite"},
		{name: "postgres", env: postgresEnv},
		{name: "mysql", env: mysqlEnv},
		// MySQL counts affected rows differently with this option.
		{name: "mysql-found-rows", env: mysqlEnv},
	}
	start = time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
)

func TestMain(m *testing.M) { os.Exit(run(m)) }

func run(m *testing.M) int {
	name := "billing_test_" + strings.ToLower(rand.Text()[:12])
	if dsn := os.Getenv(postgresEnv); dsn != "" {
		target, err := url.Parse(dsn)
		if err != nil {
			fmt.Fprintln(os.Stderr, postgresEnv, "is not a URL")
			return 1
		}
		target.Path = "/" + name
		drop, err := createDatabase(postgres.Open(dsn), postgres.Open(target.String()), "postgres", name, " WITH (FORCE)")
		if err != nil {
			fmt.Fprintln(os.Stderr, "postgres:", err)
			return 1
		}
		defer drop()
		servers[1].open = func(testing.TB) gorm.Dialector { return postgres.Open(target.String()) }
	}
	if dsn := os.Getenv(mysqlEnv); dsn != "" {
		config, err := mysqldriver.ParseDSN(dsn)
		if err != nil {
			fmt.Fprintln(os.Stderr, mysqlEnv, "is not a MySQL DSN")
			return 1
		}
		config.DBName = name
		plain := config.FormatDSN()
		drop, err := createDatabase(mysql.Open(dsn), mysql.Open(plain), "mysql", name, "")
		if err != nil {
			fmt.Fprintln(os.Stderr, "mysql:", err)
			return 1
		}
		defer drop()
		config.ClientFoundRows = true
		found := config.FormatDSN()
		servers[2].open = func(testing.TB) gorm.Dialector { return mysql.Open(plain) }
		servers[3].open = func(testing.TB) gorm.Dialector { return mysql.Open(found) }
	}
	return m.Run()
}

func createDatabase(admin, target gorm.Dialector, dialect, name, dropOptions string) (func(), error) {
	db, err := gorm.Open(admin, quiet())
	if err != nil {
		return nil, err
	}
	if err := db.Exec("CREATE DATABASE " + name).Error; err != nil {
		return nil, err
	}
	drop := func() {
		if err := db.Exec("DROP DATABASE " + name + dropOptions).Error; err != nil {
			fmt.Fprintln(os.Stderr, "drop test database:", err)
		}
		closeDB(db)
	}
	migrated, err := gorm.Open(target, quiet())
	if err == nil {
		// An application table with data, to show that Billing's migration leaves it alone.
		err = errors.Join(
			migrated.Exec("CREATE TABLE projects (id int PRIMARY KEY)").Error,
			migrated.Exec("INSERT INTO projects VALUES (42)").Error,
			migrate(migrated, dialect),
		)
		closeDB(migrated)
	}
	if err != nil {
		drop()
		return nil, err
	}
	return drop, nil
}

// migrate applies the SQL that Atlas generated from the models.
func migrate(db *gorm.DB, dialect string) error {
	files, err := filepath.Glob(filepath.Join("testdata", "migrations", dialect, "*.sql"))
	if err != nil || len(files) == 0 {
		return fmt.Errorf("no migrations for %s: %w", dialect, err)
	}
	slices.Sort(files)
	for i, file := range files {
		if i == 1 {
			// State from before the later migrations, to show that they keep it.
			if err := db.Exec("INSERT INTO billing_subjects (id, namespace, kind, external_id, lease_owner, lease_epoch, " +
				"lease_until, checkout_operation, next_sync_at, created_at, updated_at) " +
				"VALUES ('old', 'old', 'user', '42', '', 7, 0, '', 0, 1, 1)").Error; err != nil {
				return err
			}
		}
		script, err := os.ReadFile(file) //nolint:gosec // our own testdata
		if err != nil {
			return err
		}
		for statement := range strings.SplitSeq(string(script), ";\n") {
			if strings.TrimSpace(statement) == "" {
				continue
			}
			if err := db.Exec(statement).Error; err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
		}
	}
	return nil
}

func quiet() *gorm.Config { return &gorm.Config{Logger: logger.Discard} }

func closeDB(db *gorm.DB) {
	if pool, err := db.DB(); err == nil {
		_ = pool.Close()
	}
}

// env is one test on one database.
type env struct {
	dialect   string
	namespace billing.Namespace
	clock     *billingtest.Clock
	db        *gorm.DB // for looking at the tables
	store     *gormstore.Store
	open      func() *gorm.DB // another connection pool, like another process
}

// forEachDatabase runs test on every database at once, each in a namespace of its own.
func forEachDatabase(t *testing.T, test func(*testing.T, env)) {
	t.Helper()
	for _, s := range servers {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
			if s.env != "" && s.open == nil {
				if os.Getenv(requireEnv) != "" {
					t.Fatalf("%s is not set, but %s is", s.env, requireEnv)
				}
				t.Skipf("%s is not set", s.env)
			}
			if s.env == "" {
				file := filepath.Join(t.TempDir(), "billing.db")
				s.open = func(testing.TB) gorm.Dialector {
					return sqlite.Open("file:" + file + "?_busy_timeout=20000&_foreign_keys=1")
				}
			}
			e := env{
				dialect:   s.name,
				namespace: newNamespace(),
				clock:     billingtest.NewClock(start),
				open: func() *gorm.DB {
					db, err := gorm.Open(s.open(t), quiet())
					if err != nil {
						t.Fatalf("open: %v", err)
					}
					t.Cleanup(func() { closeDB(db) })
					pool, err := db.DB()
					if err != nil {
						t.Fatal(err)
					}
					pool.SetMaxOpenConns(10)
					return db
				},
			}
			e.db = e.open()
			if s.env == "" {
				if err := migrate(e.db, "sqlite"); err != nil {
					t.Fatal(err)
				}
			}
			e.store = e.newStore(t, e.namespace)
			test(t, e)
		})
	}
}

func newNamespace() billing.Namespace {
	return billing.Namespace{
		Provider: "stripe", Account: "acct_1", Mode: billing.ModeTest, App: "a" + strings.ToLower(rand.Text()),
	}
}

func (e env) newStore(t testing.TB, namespace billing.Namespace) *gormstore.Store {
	t.Helper()
	store, err := gormstore.New(e.open(), namespace, e.clock)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return store
}

// watchedStore calls before ahead of every statement.
func (e env) watchedStore(t testing.TB, before func(*gorm.DB)) *gormstore.Store {
	t.Helper()
	db := e.open()
	callbacks := db.Callback()
	if err := errors.Join(
		callbacks.Create().Before("*").Register("test:watch", before),
		callbacks.Query().Before("*").Register("test:watch", before),
		callbacks.Update().Before("*").Register("test:watch", before),
		callbacks.Delete().Before("*").Register("test:watch", before),
		callbacks.Row().Before("*").Register("test:watch", before),
		callbacks.Raw().Before("*").Register("test:watch", before),
	); err != nil {
		t.Fatal(err)
	}
	store, err := gormstore.New(db, e.namespace, e.clock)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// faultyStore fails the nth statement from now on, counting from 1. It returns the
// store and a function that sets n and resets the count.
func (e env) faultyStore(t testing.TB) (*gormstore.Store, func(n int)) {
	t.Helper()
	count, target := 0, 0
	store := e.watchedStore(t, func(tx *gorm.DB) {
		if count++; count == target {
			_ = tx.AddError(errInjected)
		}
	})
	return store, func(n int) { count, target = 0, n }
}

// slowStore lets time pass before the nth statement, like a wait for a lock.
func (e env) slowStore(t testing.TB) (*gormstore.Store, func(n int, wait time.Duration)) {
	t.Helper()
	count, target, wait := 0, 0, time.Duration(0)
	store := e.watchedStore(t, func(*gorm.DB) {
		if count++; count == target {
			e.clock.Advance(wait)
		}
	})
	return store, func(n int, d time.Duration) { count, target, wait = 0, n, d }
}

var errInjected = errors.New("injected secret detail")

// rows reads every row of one model in the test's namespace.
func rows[T any](t testing.TB, e env, order string) []T {
	t.Helper()
	var found []T
	if err := e.db.Where("namespace = ?", e.namespace.String()).Order(order).Find(&found).Error; err != nil {
		t.Fatal(err)
	}
	return found
}

// snapshot is everything stored in the test's namespace.
func snapshot(t testing.TB, e env) string {
	t.Helper()
	return fmt.Sprintf("%+v\n%+v\n%+v\n%+v\n%+v\n%+v\n%+v\n%+v\n%+v",
		rows[gormstore.Subject](t, e, "id"), rows[gormstore.Customer](t, e, "subject_id"),
		rows[gormstore.Subscription](t, e, "id"), rows[gormstore.Access](t, e, "subject_id"),
		rows[gormstore.Operation](t, e, "id"), rows[gormstore.InboxEvent](t, e, "id"),
		rows[gormstore.AuditEntry](t, e, "id"), rows[gormstore.Activation](t, e, "id"),
		rows[gormstore.SalesChange](t, e, "id"))
}

func wantErr(t testing.TB, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("error = %v, want %v", err, want)
	}
}

func must[T any](t testing.TB) func(T, error) T {
	return func(value T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
}

var (
	ctx  = context.Background()
	user = billing.SubjectRef{Kind: "user", ID: "42"}
)

const (
	worker = "worker-1"
	other  = "worker-2"
	ttl    = time.Minute
)
