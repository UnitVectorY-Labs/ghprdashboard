[![License](https://img.shields.io/badge/license-MIT-blue.svg)](https://opensource.org/licenses/MIT) [![Work In Progress](https://img.shields.io/badge/Status-Work%20In%20Progress-yellow)](https://guide.unitvectorylabs.com/bestpractices/status/#work-in-progress) 

# ghprdashboard

Real-time visibility into GitHub Pull Requests across repositories.

## Documentation

See [configuration](docs/CONFIGURATION.md), [architecture](docs/ARCHITECTURE.md), and [operations](docs/OPERATIONS.md).

## Dashboard views

`ghprdashboard` organizes open pull requests across a GitHub organization into three focused views driven by a YAML configuration file (`organization`, `trusted_contributors`, `dependabot_authors`, and `ignored_authors`):

1. **Dependabot bump aggregation by provider**: Groups automated dependency updates by ecosystem/provider and package bump across repositories so maintainers can review check status and merge readiness together.
2. **Trusted contributor branch aggregation**: Groups open pull requests from configured trusted contributors by branch and repository, surfacing review decisions, draft state, and CI checks.
3. **3rd party contributor spotlight**: Surfaces open pull requests from external contributors separately so community contributions stand out immediately.

## Real-time updates

Webhook events delivered through Google Cloud Pub/Sub are persisted transactionally in PostgreSQL by the `consumer` mode. Database updates trigger PostgreSQL `LISTEN`/`NOTIFY` events that the `web` mode pushes to connected browsers as rendered HTML over Server-Sent Events (SSE) using HTMX—no client-side polling required.

## Run modes

Build one container image and run it in four modes (`migrate`, `backfill`, `web`, and `consumer`) via subcommand or `GHPR_DASHBOARD_MODE`:

```sh
docker build -t ghprdashboard:local .

# Apply database schema migrations
docker run --rm -e DATABASE_URL ghprdashboard:local migrate

# Backfill open pull requests using a read-only GitHub App
docker run --rm \
  -v /path/to/config.yaml:/config/config.yaml:ro \
  -v /path/to/app-key.pem:/secrets/app-key.pem:ro \
  -e DATABASE_URL \
  -e CONFIG_PATH=/config/config.yaml \
  -e GITHUB_APP_ID=123456 \
  -e GITHUB_APP_INSTALLATION_ID=98765432 \
  -e GITHUB_APP_PRIVATE_KEY_PATH=/secrets/app-key.pem \
  ghprdashboard:local backfill

# Serve the web dashboard (default :8080)
docker run --rm -p 8080:8080 \
  -v /path/to/config.yaml:/config/config.yaml:ro \
  -e DATABASE_URL \
  -e CONFIG_PATH=/config/config.yaml \
  ghprdashboard:local web

# Consume GitHub webhook events from Google Cloud Pub/Sub
docker run --rm -p 8081:8080 \
  -e DATABASE_URL \
  -e PUBSUB_PROJECT_ID=example-project \
  -e PUBSUB_SUBSCRIPTION_ID=pr-events \
  ghprdashboard:local consumer
```

Only `backfill` requires GitHub API credentials, using a GitHub App with read-only permissions for **Metadata**, **Pull Requests**, **Checks**, and **Commit Statuses**. See [configuration](docs/CONFIGURATION.md) for all environment variables, CLI flags, and YAML schema, and [operations](docs/OPERATIONS.md) for deployment and testing guidance.
