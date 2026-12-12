# Agent guidance

This is a Go application deployed through Docker. `main.go` is at the repository root and implementation lives in `internal/`.

Run `go test ./...` and `go vet ./...` for application changes. PostgreSQL integration tests require `TEST_DATABASE_URL` pointing to `localhost` or `127.0.0.1` with database name `ghprdashboard_test`. Tests must not connect to a production database, pull from a production Pub/Sub subscription, or call the live GitHub API; use isolated test infrastructure. Never log credentials, private keys, tokens, or raw webhook payloads.

The runtime mode is selected via subcommand or `GHPR_DASHBOARD_MODE` (`web`, `consumer`, `migrate`, or `backfill`). Configure database, YAML config file (`CONFIG_PATH`), Pub/Sub (`PUBSUB_PROJECT_ID`, `PUBSUB_SUBSCRIPTION_ID`), and GitHub App credentials (`GITHUB_APP_ID`, `GITHUB_APP_INSTALLATION_ID`, `GITHUB_APP_PRIVATE_KEY_PATH` / `GITHUB_APP_PRIVATE_KEY`) as appropriate. Keep operational and organization-specific configuration out of application constants, code, and documentation.

Enforce strict Content Security Policy (CSP) and UI discipline: serve all CSS, JavaScript, and SVG assets locally from embedded static files with no CDN scripts, no inline scripts, and no inline style attributes. Keep end-user interfaces focused on the task; do not add implementation notes or data-processing explanations to the UI—put that information in developer documentation.
