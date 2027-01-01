// Package gombit adds Billing to a Gombit application: settings from the environment,
// typed routes, the Stripe webhook, the background work and the operator commands.
//
//	b, err := gombit.Open(db.DB, gombit.Config{Catalog: catalog, App: "shop"})
//	app, err := framework.New(framework.WithConfig(cfg), framework.WithDatabase(db), b.Option(cfg))
//	err = b.Mount(app, gombit.Options{Subject: gombit.ByUser})
//
// Gombit itself does not know about Billing, and package billing works without this one.
// docs/adr/006-gombit-integration.md explains the decisions.
package gombit
