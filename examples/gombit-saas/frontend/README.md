# Frontend

Vite, React and TypeScript, as `gombit new` writes it, with two pages of its own:
`src/pages/ProjectsPage.tsx` and `src/pages/BillingPage.tsx`.

`src/api/generated` comes from the API's OpenAPI document. Do not edit it: run
`go run ./cmd/gombit client generate` in the directory above.

`go run ./cmd/gombit dev` starts the API and this frontend together.
`go run ./cmd/gombit build --embed` puts both into one binary. Gombit's
[frontend documentation](https://github.com/gombit-dev/gombit/blob/main/docs/build.md)
describes split deployments and `VITE_API_URL`.
