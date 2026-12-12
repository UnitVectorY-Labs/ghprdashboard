# Architecture

The project builds one Go container image that runs in four modes selected by subcommand or `GHPR_DASHBOARD_MODE`: `migrate`, `backfill`, `consumer`, and `web`. Run `migrate` as a one-shot step before starting the other modes, and run `backfill` to seed or reconcile open pull requests from GitHub. Runtime modes verify that the schema is present without applying migrations implicitly. Both `web` and `consumer` expose `/healthz` and `/readyz` on `HTTP_ADDR`.

```mermaid
flowchart LR
    GH[GitHub PR, review, and check webhooks] -->|upstream receiver and Pub/Sub| PS[Pub/Sub subscription]
    PS --> C[Consumer mode]
    C -->|transactional PR state| DB[(PostgreSQL)]
    GHA[GitHub API via GitHub App] -->|read-only backfill| BF[Backfill mode]
    BF -->|transactional PR state| DB
    DB -->|LISTEN / NOTIFY| W[Web mode]
    W -->|rendered dashboard HTML over SSE| B[Browser]
    B -->|client-side age ticks| B
```

## Ingestion and backfill

- **Consumer mode** reads GitHub webhook events already published to a configured Google Cloud Pub/Sub subscription. It processes pull request, pull request review, check run, check suite, and commit status events, deduplicates delivery IDs, and applies state transitions transactionally to PostgreSQL. Messages are acknowledged only after the database transaction commits.
- **Backfill mode** authenticates as a read-only GitHub App (using `Metadata`, `Pull Requests`, `Checks`, and `Commit Statuses` read permissions) to list open pull requests, reviews, and check/status summaries across the configured organization and upsert them into PostgreSQL. Backfill is safe to re-run to seed a new deployment or reconcile missed webhook deliveries.

## Real-time updates

When `consumer` or `backfill` commits a pull request state change, PostgreSQL emits a `NOTIFY` event. The `web` mode maintains a dedicated `LISTEN` connection, coalesces rapid notifications, and pushes a Server-Sent Events (SSE) payload containing rendered dashboard HTML to connected browsers. The server also sends periodic snapshots so relative age indicators and connection state stay current without browser GET polling. HTMX swaps only the live-updated board regions while keeping filters, modals, and theme state intact.

## Dashboard views

Pull requests are categorized using the YAML configuration (`dependabot_authors`, `trusted_contributors`, and `ignored_authors`) into three focused views:

1. **Dependabot bump aggregation by provider**: Groups open dependency-update pull requests by ecosystem/provider (such as Go modules, npm, Docker, or GitHub Actions) and dependency bump so maintainers can see cross-repository version updates and check health at a glance.
2. **Trusted contributor branch aggregation**: Groups open pull requests from configured `trusted_contributors` by branch and repository, surfacing review state, draft status, and CI check results for active team work.
3. **3rd party contributor spotlight**: Highlights open pull requests from external contributors (authors not in `dependabot_authors`, `trusted_contributors`, or `ignored_authors`) so community contributions do not get buried behind automated dependency bumps.

## Frontend and security

All UI templates, CSS, JavaScript, SVG marks, and HTMX 2.0.11 are embedded in the Go binary and served locally under a strict Content Security Policy (no third-party CDNs, no inline scripts, and no inline styles). HTMX is vendored under the Zero-Clause BSD license in [`htmx-LICENSE.txt`](../internal/web/static/htmx-LICENSE.txt), and Tabler icons are attributed in [`tabler-LICENSE.txt`](../internal/web/static/tabler-LICENSE.txt).
