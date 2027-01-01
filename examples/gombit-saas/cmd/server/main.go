package main

import (
	"log"

	"github.com/gombit-dev/gombit/config"
	"github.com/gombit-dev/gombit/framework"

	"github.com/gombit-dev/gombit-billing/examples/gombit-saas/internal/plans"
	"github.com/gombit-dev/gombit-billing/examples/gombit-saas/internal/platform"
	"github.com/gombit-dev/gombit-billing/examples/gombit-saas/internal/server"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	db, err := platform.OpenDatabase(cfg.Database)
	if err != nil {
		return err
	}
	billing, err := plans.Open(db.DB)
	if err != nil {
		_ = db.Close()
		return err
	}
	app, err := server.New(cfg, db, billing)
	if err != nil {
		_ = db.Close()
		return err
	}
	return framework.Run(app)
}
