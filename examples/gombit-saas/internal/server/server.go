// Package server composes the application. The tests use it too.
package server

import (
	"context"

	"github.com/gombit-dev/gombit/config"
	"github.com/gombit-dev/gombit/database"
	"github.com/gombit-dev/gombit/framework"
	"github.com/gombit-dev/gombit/migrations"

	"github.com/gombit-dev/gombit-billing/examples/gombit-saas/internal/platform"
	"github.com/gombit-dev/gombit-billing/examples/gombit-saas/internal/project"
	"github.com/gombit-dev/gombit-billing/examples/gombit-saas/internal/web"
	"github.com/gombit-dev/gombit-billing/integration/gombit"
)

// New returns the application. It closes db when it stops.
func New(cfg config.Config, db *database.DB, b *gombit.Billing) (*framework.App, error) {
	app, err := framework.New(
		framework.WithConfig(cfg),
		framework.WithDatabase(db),
		framework.WithEmbeddedFrontend(web.FS()),
		b.Option(cfg),
	)
	if err != nil {
		return nil, err
	}
	app.OnStart(func(ctx context.Context) error {
		// Creates the tables only while the app has no migrations. With them,
		// gombit db migrate does.
		return migrations.AutoMigrate(ctx, db, migrations.DefaultDir, app.Logger(), platform.AutoMigrate)
	})
	// Before Mount: stop hooks run in reverse, and Billing's work needs the database.
	app.OnStop(func(context.Context) error { return db.Close() })
	if err := b.Mount(app, gombit.Options{Subject: gombit.ByUser}); err != nil {
		return nil, err
	}
	if err := project.Register(app, b); err != nil {
		return nil, err
	}
	return app, nil
}
