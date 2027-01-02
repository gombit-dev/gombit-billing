// Package plans is what this application sells.
package plans

import (
	_ "embed"

	"gorm.io/gorm"

	"github.com/gombit-dev/gombit-billing/billing"
	"github.com/gombit-dev/gombit-billing/integration/gombit"
)

// What the plans grant. The names are those of catalog.json.
const (
	Export   billing.FeatureKey = "export"
	Projects billing.LimitKey   = "projects"
)

//go:embed catalog.json
var catalog []byte

// Config returns the catalog and this application's name in Billing's tables.
func Config() (gombit.Config, error) {
	parsed, err := billing.ParseCatalog(catalog)
	// The billing page looks for changes for a while when it sees "portal".
	return gombit.Config{Catalog: parsed, App: "saas", PortalReturnPath: "/billing?portal=done"}, err
}

// Open configures Billing from the environment, for the server and for the commands.
func Open(db *gorm.DB) (*gombit.Billing, error) {
	config, err := Config()
	if err != nil {
		return nil, err
	}
	return gombit.Open(db, config)
}
