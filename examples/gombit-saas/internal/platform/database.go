package platform

import (
	"github.com/gombit-dev/gombit/auth"
	"github.com/gombit-dev/gombit/config"
	"github.com/gombit-dev/gombit/database"
	"github.com/gombit-dev/gombit/storage/claims"

	"github.com/gombit-dev/gombit-billing/examples/gombit-saas/internal/project"
	"github.com/gombit-dev/gombit-billing/store/gormstore"
)

// OpenDatabase opens the SQL database from typed config.
func OpenDatabase(cfg config.DatabaseConfig) (*database.DB, error) {
	return database.Open(cfg)
}

// AutoMigrate creates the tables of the framework, Billing and this app. The server calls
// it only while the app has no migrations, which gombit db makemigrations writes from
// database/migrations/models.json. Keep both lists the same.
func AutoMigrate(db *database.DB) error {
	return db.AutoMigrate(
		&auth.User{},
		&auth.RefreshToken{},
		&auth.Group{},
		&auth.Permission{},
		&auth.OneTimeToken{},
		&auth.AuditEvent{},
		&auth.TOTPFactor{},
		&auth.RecoveryCode{},
		&auth.IdentityLink{},
		&claims.Claim{},
		&gormstore.Subject{},
		&gormstore.Customer{},
		&gormstore.Offer{},
		&gormstore.Subscription{},
		&gormstore.Access{},
		&gormstore.Operation{},
		&gormstore.InboxEvent{},
		&gormstore.AuditEntry{},
		&gormstore.Activation{},
		&gormstore.SalesChange{},
		&project.Project{},
		&project.Usage{},
	)
}
