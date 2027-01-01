package platform_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/gombit-dev/gombit/config"

	"github.com/gombit-dev/gombit-billing/examples/gombit-saas/internal/platform"
	"github.com/gombit-dev/gombit-billing/store/gormstore"
)

// Both lists of models are written by hand, and a later version of Billing may have more.
func TestEveryTableOfBillingIsMigrated(t *testing.T) {
	raw, err := os.ReadFile("../../database/migrations/models.json")
	if err != nil {
		t.Fatal(err)
	}
	var registry struct {
		Models []struct {
			ImportPath string `json:"import_path"`
			TypeName   string `json:"type_name"`
		}
	}
	if err := json.Unmarshal(raw, &registry); err != nil {
		t.Fatal(err)
	}
	registered := map[string]bool{}
	for _, model := range registry.Models {
		registered[model.ImportPath+"."+model.TypeName] = true
	}
	db, err := platform.OpenDatabase(config.DatabaseConfig{
		Driver: config.DatabaseDriverSQLite, DSN: "file:" + filepath.Join(t.TempDir(), "app.db"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := platform.AutoMigrate(db); err != nil {
		t.Fatal(err)
	}
	for _, model := range gormstore.Models() {
		kind := reflect.TypeOf(model).Elem()
		if !registered[kind.PkgPath()+"."+kind.Name()] {
			t.Errorf("models.json lacks %s", kind)
		}
		if !db.Migrator().HasTable(model) {
			t.Errorf("AutoMigrate lacks %s", kind)
		}
	}
}
