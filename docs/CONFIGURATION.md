# Configuration

The same container image runs in one of four modes, selected by CLI subcommand (`web`, `consumer`, `migrate`, `backfill`) or the `GHPR_DASHBOARD_MODE` environment variable (defaults to `web`). Every mode requires `DATABASE_URL`.

## Environment variables and flags

| Variable | CLI flag | Required | Default | Used by | Description |
| --- | --- | --- | --- | --- | --- |
| `GHPR_DASHBOARD_MODE` | Subcommand | No | `web` | All | Process mode: `web`, `consumer`, `migrate`, or `backfill`. |
| `DATABASE_URL` | `-database-url` | Yes | — | All | PostgreSQL connection URL. |
| `CONFIG_PATH` | `-config` | No | — | Web, backfill | Optional path to the YAML configuration file. |
| `GHPR_DASHBOARD_ORGANIZATION` | — | No | — | Web, backfill | Overrides `organization` from the YAML configuration file. |
| `GHPR_DASHBOARD_TRUSTED_CONTRIBUTORS` | — | No | — | Web | Comma-separated GitHub logins overriding `trusted_contributors` from the YAML file. |
| `HTTP_ADDR` | `-http-addr` | No | `:8080` | Web, consumer | HTTP listener address for the dashboard and health endpoints. |
| `PUBSUB_PROJECT_ID` | `-pubsub-project-id` | Consumer | — | Consumer | Google Cloud project that owns the Pub/Sub subscription. |
| `PUBSUB_SUBSCRIPTION_ID` | `-pubsub-subscription-id` | Consumer | — | Consumer | Existing Pub/Sub subscription receiving GitHub webhook events. |
| `GITHUB_APP_ID` | `-github-app-id` | Backfill | — | Backfill | Numeric GitHub App ID used to mint installation tokens. |
| `GITHUB_APP_INSTALLATION_ID` | `-github-app-installation-id` | Backfill | — | Backfill | GitHub App installation ID for the target organization. |
| `GITHUB_APP_PRIVATE_KEY_PATH` | `-github-app-private-key-path` | Backfill* | — | Backfill | Path to the PEM-encoded GitHub App private key file. |
| `GITHUB_APP_PRIVATE_KEY` | — | Backfill* | — | Backfill | PEM-encoded GitHub App private key inline (alternative to `GITHUB_APP_PRIVATE_KEY_PATH`). |

\* Backfill mode requires either `GITHUB_APP_PRIVATE_KEY_PATH` or `GITHUB_APP_PRIVATE_KEY`.

## YAML configuration file

The YAML configuration file defines the organization identity and how pull request authors are classified across the three dashboard views:

```yaml
organization: example-org
trusted_contributors:
  - alice
  - bob
dependabot_authors:
  - dependabot[bot]
  - app/dependabot
ignored_authors:
  - release-bot[bot]
```

| Field | Required | Description |
| --- | --- | --- |
| `organization` | Yes | GitHub organization login shown in the dashboard header and queried during backfill. |
| `trusted_contributors` | No | GitHub logins whose open pull requests are grouped in the Trusted Contributor Branch Aggregation view. |
| `dependabot_authors` | No | Bot logins whose open pull requests are grouped in the Dependabot Bump Aggregation view by provider (defaults to `dependabot[bot]`; branches prefixed with `dependabot/` are also classified as Dependabot). |
| `ignored_authors` | No | Logins excluded from the dashboard views. |

Authors who are not listed in `dependabot_authors`, `trusted_contributors`, or `ignored_authors` appear in the **3rd Party Contributor Spotlight** view.

## GitHub App permissions

Only `backfill` mode calls the GitHub API. Create a GitHub App installed on the target organization with **read-only** repository permissions:

- **Metadata**: Read-only
- **Pull Requests**: Read-only
- **Checks**: Read-only
- **Commit Statuses**: Read-only

No write permissions are required. Neither `web` nor `consumer` requires GitHub API credentials.

## Consumer credentials

The `consumer` mode uses the standard Google Cloud default credential chain (such as workload identity or an attached service account) with permission to pull from the configured Pub/Sub subscription.
