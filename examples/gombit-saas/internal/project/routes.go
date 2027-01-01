package project

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/gombit-dev/gombit/auth"
	"github.com/gombit-dev/gombit/framework"

	"github.com/gombit-dev/gombit-billing/integration/gombit"
)

// Register adds the routes. All of them need the cookie session.
func Register(app *framework.App, b *gombit.Billing) error {
	users, err := auth.NewService(app.DB(), app.Config())
	if err != nil {
		return err
	}
	h := &Handler{App: app, Billing: b}
	api, path := app.API(), app.Config().API.Prefix+"/projects"
	operation := func(id, method, path, summary string, errors ...int) huma.Operation {
		return huma.Operation{
			OperationID: id, Method: method, Path: path, Summary: summary, Tags: []string{"Projects"},
			Middlewares: huma.Middlewares{users.RequireCookieSession()},
			Security:    []map[string][]string{{"cookieAuth": {}}},
			Errors:      append([]int{http.StatusUnauthorized}, errors...),
		}
	}
	huma.Register(api, operation("list-projects", http.MethodGet, path, "List your projects"), h.list)
	huma.Register(api, operation("create-project", http.MethodPost, path, "Create a project, if the plan allows one more",
		http.StatusForbidden, http.StatusServiceUnavailable), h.create)
	huma.Register(api, operation("delete-project", http.MethodDelete, path+"/{id}", "Delete a project",
		http.StatusForbidden, http.StatusNotFound), h.delete)

	export := operation("export-projects", http.MethodGet, path+"/export", "Download your projects, if the plan includes it",
		http.StatusForbidden, http.StatusServiceUnavailable)
	export.Responses = map[string]*huma.Response{"200": {
		Description: "A CSV file",
		Content:     map[string]*huma.MediaType{"text/csv": {Schema: &huma.Schema{Type: huma.TypeString}}},
	}}
	huma.Register(api, export, h.export)
	return nil
}
