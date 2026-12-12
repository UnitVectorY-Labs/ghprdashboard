# Operations

## Deployment order

1. Build or pull the container image for the release.
2. Run `migrate` once with `DATABASE_URL` set. Migrations acquire a PostgreSQL advisory lock so concurrent migration jobs serialize safely.
3. Run `backfill` with `DATABASE_URL`, `CONFIG_PATH`, and the read-only GitHub App credentials to populate currently open pull requests.
4. Start one or more `web` instances with `DATABASE_URL` and `CONFIG_PATH`.
5. Start a `consumer` instance with `DATABASE_URL`, `PUBSUB_PROJECT_ID`, and `PUBSUB_SUBSCRIPTION_ID`.

```sh
docker build -t ghprdashboard:local .

# 1. Apply database migrations
docker run --rm -e DATABASE_URL ghprdashboard:local migrate

# 2. Seed open pull requests from GitHub (read-only GitHub App)
docker run --rm \
  -v /path/to/config.yaml:/config/config.yaml:ro \
  -v /path/to/app-key.pem:/secrets/app-key.pem:ro \
  -e DATABASE_URL \
  -e CONFIG_PATH=/config/config.yaml \
  -e GITHUB_APP_ID=123456 \
  -e GITHUB_APP_INSTALLATION_ID=98765432 \
  -e GITHUB_APP_PRIVATE_KEY_PATH=/secrets/app-key.pem \
  ghprdashboard:local backfill

# 3. Run the web dashboard
docker run --rm -p 8080:8080 \
  -v /path/to/config.yaml:/config/config.yaml:ro \
  -e DATABASE_URL \
  -e CONFIG_PATH=/config/config.yaml \
  ghprdashboard:local web

# 4. Run the Pub/Sub webhook consumer
docker run --rm -p 8081:8080 \
  -e DATABASE_URL \
  -e PUBSUB_PROJECT_ID=example-project \
  -e PUBSUB_SUBSCRIPTION_ID=pr-events \
  ghprdashboard:local consumer
```

## Health checks and runtime behavior

- `web` and `consumer` listen on `HTTP_ADDR` (default `:8080`).
- `/healthz` confirms the HTTP server is up.
- `/readyz` checks PostgreSQL connectivity.
- Runtime modes refuse to start if database migrations have not been applied.
- PostgreSQL `LISTEN`/`NOTIFY` drives live SSE updates to browsers with server-side coalescing and periodic snapshot refreshes. Monitor database connectivity, SSE health, and Pub/Sub delivery backlog alongside `/readyz`.

## Reconciliation

Webhook delivery can occasionally drop or reorder events during upstream outages. Re-running `backfill` on a schedule (for example via a cron job) reconciles open pull requests, reviews, and check statuses against GitHub without interrupting running `web` or `consumer` instances.

## Security practices

- Restrict the GitHub App to the minimum read-only permissions (`Metadata`, `Pull Requests`, `Checks`, `Commit Statuses`) and mount the private key only into `backfill` jobs.
- Use workload identity or a least-privilege service account for `consumer` Pub/Sub access.
- Do not mount GitHub App credentials into `web` or `consumer` containers.

## Tests

Unit tests require no external services:

```sh
go test ./...
go vet ./...
```

PostgreSQL integration tests are skipped unless `TEST_DATABASE_URL` is set. When set, tests require a host of `localhost` or `127.0.0.1` and a database name of exactly `ghprdashboard_test`; the suite refuses any other target and may create or clear tables inside that database:

```sh
TEST_DATABASE_URL='postgres://postgres:localtest@127.0.0.1:5432/ghprdashboard_test?sslmode=disable' go test -race ./...
```

The GitHub Actions `Integration Tests` workflow runs against an isolated PostgreSQL 18 service container with `ghprdashboard_test`. Consumer integration tests use an in-process Pub/Sub emulator and do not require cloud credentials. Never point tests at a production database, production Pub/Sub subscription, or live GitHub organization.
