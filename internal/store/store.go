// Package store persists pull request state in PostgreSQL and emits transactional notifications.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/UnitVectorY-Labs/ghprdashboard/internal/events"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// NotifyChannel is the PostgreSQL LISTEN/NOTIFY channel used to signal dashboard updates.
const NotifyChannel = "ghprdashboard_changes"

const migrateLockID int64 = 0x6768707264620001

// Store manages the PostgreSQL connection pool and dashboard persistence operations.
type Store struct {
	pool *pgxpool.Pool
	url  string
}

// Open parses the database URL, initializes the connection pool, and verifies connectivity.
// Errors never include the connection string or credentials.
func Open(ctx context.Context, url string) (*Store, error) {
	config, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, errors.New("invalid database configuration")
	}
	config.MaxConns = 8
	config.MinConns = 0
	config.ConnConfig.RuntimeParams["application_name"] = "ghprdashboard"
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, errors.New("cannot initialize database pool")
	}
	s := &Store{pool: pool, url: url}
	if err := s.Ping(ctx); err != nil {
		pool.Close()
		return nil, errors.New("database connection failed")
	}
	return s, nil
}

// Close releases all pooled database connections.
func (s *Store) Close() { s.pool.Close() }

// Ping verifies that the database pool can reach PostgreSQL.
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Migrate creates all required tables and indexes idempotently under a transaction advisory lock.
func (s *Store) Migrate(ctx context.Context) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, migrateLockID); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
CREATE TABLE IF NOT EXISTS dashboard_deliveries (
	delivery_id text PRIMARY KEY,
	received_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_dashboard_deliveries_received
	ON dashboard_deliveries (received_at);

CREATE TABLE IF NOT EXISTS pull_requests (
	repository text NOT NULL,
	pr_number integer NOT NULL,
	title text NOT NULL,
	html_url text NOT NULL,
	state text NOT NULL,
	draft boolean NOT NULL DEFAULT false,
	is_private boolean NOT NULL DEFAULT false,
	author_login text NOT NULL,
	author_type text NOT NULL DEFAULT 'User',
	head_ref text NOT NULL,
	head_sha text NOT NULL,
	base_ref text NOT NULL,
	default_branch text NOT NULL DEFAULT '',
	labels jsonb NOT NULL DEFAULT '[]'::jsonb,
	assignees jsonb NOT NULL DEFAULT '[]'::jsonb,
	mergeable_state text NOT NULL DEFAULT '',
	created_at timestamptz NOT NULL,
	updated_at timestamptz NOT NULL,
	closed_at timestamptz,
	merged_at timestamptz,
	event_time timestamptz NOT NULL,
	PRIMARY KEY (repository, pr_number)
);
ALTER TABLE pull_requests ADD COLUMN IF NOT EXISTS assignees jsonb NOT NULL DEFAULT '[]'::jsonb;
CREATE INDEX IF NOT EXISTS idx_pull_requests_open_updated
	ON pull_requests (updated_at DESC) WHERE state = 'open';
CREATE INDEX IF NOT EXISTS idx_pull_requests_open_repo_sha
	ON pull_requests (repository, head_sha) WHERE state = 'open';

CREATE TABLE IF NOT EXISTS pr_checks (
	repository text NOT NULL,
	head_sha text NOT NULL,
	check_name text NOT NULL,
	status text NOT NULL,
	conclusion text NOT NULL DEFAULT '',
	updated_at timestamptz NOT NULL,
	PRIMARY KEY (repository, head_sha, check_name)
);

CREATE TABLE IF NOT EXISTS pr_reviews (
	repository text NOT NULL,
	pr_number integer NOT NULL,
	reviewer_login text NOT NULL,
	state text NOT NULL,
	submitted_at timestamptz NOT NULL,
	PRIMARY KEY (repository, pr_number, reviewer_login)
);
`)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Apply persists a decoded webhook event in a single transaction with delivery deduplication.
// It returns (false, nil) when the delivery ID was already processed.
func (s *Store) Apply(ctx context.Context, ev *events.Event) (bool, error) {
	if ev == nil || ev.DeliveryID == "" ||
		(ev.PullRequest == nil && ev.Review == nil && ev.CheckRun == nil && ev.CommitStatus == nil && ev.Repository == nil) {
		return false, errors.New("event missing state or delivery identity")
	}

	receivedAt := ev.ReceivedAt
	if receivedAt.IsZero() {
		receivedAt = time.Now().UTC()
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	result, err := tx.Exec(ctx,
		`INSERT INTO dashboard_deliveries (delivery_id, received_at) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
		ev.DeliveryID, receivedAt,
	)
	if err != nil {
		return false, err
	}
	if result.RowsAffected() == 0 {
		if err := tx.Commit(ctx); err != nil {
			return false, err
		}
		return false, nil
	}

	switch {
	case ev.PullRequest != nil:
		pr := ev.PullRequest
		labels := pr.Labels
		if labels == nil {
			labels = []string{}
		}
		labelsJSON, err := json.Marshal(labels)
		if err != nil {
			return false, err
		}
		assignees := pr.Assignees
		if assignees == nil {
			assignees = []string{}
		}
		assigneesJSON, err := json.Marshal(assignees)
		if err != nil {
			return false, err
		}
		authorType := pr.AuthorType
		if authorType == "" {
			authorType = "User"
		}
		eventTime := pr.EventTime
		if eventTime.IsZero() {
			eventTime = receivedAt
		}
		createdAt := pr.CreatedAt
		if createdAt.IsZero() {
			createdAt = eventTime
		}
		updatedAt := pr.UpdatedAt
		if updatedAt.IsZero() {
			updatedAt = eventTime
		}
		reopened := ev.Action == "reopened"

		_, err = tx.Exec(ctx, `
INSERT INTO pull_requests (
	repository, pr_number, title, html_url, state, draft, is_private,
	author_login, author_type, head_ref, head_sha, base_ref, default_branch,
	labels, assignees, mergeable_state, created_at, updated_at, closed_at, merged_at, event_time
) VALUES (
	$1, $2, $3, $4, $5, $6, $7,
	$8, $9, $10, $11, $12, $13,
	$14, $15, $16, $17, $18, $19, $20, $21
)
ON CONFLICT (repository, pr_number) DO UPDATE SET
	title = EXCLUDED.title,
	html_url = EXCLUDED.html_url,
	state = EXCLUDED.state,
	draft = EXCLUDED.draft,
	is_private = EXCLUDED.is_private,
	author_login = EXCLUDED.author_login,
	author_type = EXCLUDED.author_type,
	head_ref = EXCLUDED.head_ref,
	head_sha = EXCLUDED.head_sha,
	base_ref = EXCLUDED.base_ref,
	default_branch = CASE
		WHEN EXCLUDED.default_branch <> '' THEN EXCLUDED.default_branch
		ELSE pull_requests.default_branch
	END,
	labels = EXCLUDED.labels,
	assignees = EXCLUDED.assignees,
	mergeable_state = CASE
		WHEN EXCLUDED.mergeable_state <> '' THEN EXCLUDED.mergeable_state
		ELSE pull_requests.mergeable_state
	END,
	created_at = EXCLUDED.created_at,
	updated_at = EXCLUDED.updated_at,
	closed_at = EXCLUDED.closed_at,
	merged_at = EXCLUDED.merged_at,
	event_time = EXCLUDED.event_time
WHERE pull_requests.event_time < EXCLUDED.event_time
	OR (pull_requests.event_time = EXCLUDED.event_time AND (pull_requests.state = 'open' OR EXCLUDED.state <> 'open' OR $22))
`,
			pr.Repository, pr.PRNumber, pr.Title, pr.HTMLURL, pr.State, pr.Draft, pr.IsPrivate,
			pr.AuthorLogin, authorType, pr.HeadRef, pr.HeadSHA, pr.BaseRef, pr.DefaultBranch,
			labelsJSON, assigneesJSON, pr.MergeableState, createdAt, updatedAt, pr.ClosedAt, pr.MergedAt, eventTime,
			reopened,
		)
		if err != nil {
			return false, err
		}

	case ev.Review != nil:
		rev := ev.Review
		submittedAt := rev.SubmittedAt
		if submittedAt.IsZero() {
			submittedAt = receivedAt
		}
		_, err = tx.Exec(ctx, `
INSERT INTO pr_reviews (repository, pr_number, reviewer_login, state, submitted_at)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (repository, pr_number, reviewer_login) DO UPDATE SET
	state = EXCLUDED.state,
	submitted_at = EXCLUDED.submitted_at
WHERE pr_reviews.submitted_at <= EXCLUDED.submitted_at
`,
			rev.Repository, rev.PRNumber, rev.ReviewerLogin, rev.State, submittedAt,
		)
		if err != nil {
			return false, err
		}

	case ev.CheckRun != nil:
		cr := ev.CheckRun
		updatedAt := cr.UpdatedAt
		if updatedAt.IsZero() {
			updatedAt = receivedAt
		}
		_, err = tx.Exec(ctx, `
INSERT INTO pr_checks (repository, head_sha, check_name, status, conclusion, updated_at)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (repository, head_sha, check_name) DO UPDATE SET
	status = EXCLUDED.status,
	conclusion = EXCLUDED.conclusion,
	updated_at = EXCLUDED.updated_at
WHERE pr_checks.updated_at <= EXCLUDED.updated_at
`,
			cr.Repository, cr.HeadSHA, cr.CheckName, cr.Status, cr.Conclusion, updatedAt,
		)
		if err != nil {
			return false, err
		}

	case ev.CommitStatus != nil:
		cs := ev.CommitStatus
		updatedAt := cs.UpdatedAt
		if updatedAt.IsZero() {
			updatedAt = receivedAt
		}
		_, err = tx.Exec(ctx, `
INSERT INTO pr_checks (repository, head_sha, check_name, status, conclusion, updated_at)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (repository, head_sha, check_name) DO UPDATE SET
	status = EXCLUDED.status,
	conclusion = EXCLUDED.conclusion,
	updated_at = EXCLUDED.updated_at
WHERE pr_checks.updated_at <= EXCLUDED.updated_at
`,
			cs.Repository, cs.HeadSHA, "status:"+cs.Context, cs.State, cs.State, updatedAt,
		)
		if err != nil {
			return false, err
		}

	case ev.Repository != nil:
		repo := ev.Repository
		eventTime := repo.EventTime
		if eventTime.IsZero() {
			eventTime = receivedAt
		}
		if repo.Archived || repo.Deleted {
			_, err = tx.Exec(ctx, `
UPDATE pull_requests
SET state = 'closed',
	closed_at = COALESCE(closed_at, $2),
	event_time = GREATEST(event_time, $2)
WHERE repository = $1 AND state = 'open'
`,
				repo.Repository, eventTime,
			)
			if err != nil {
				return false, err
			}
		} else {
			_, err = tx.Exec(ctx, `
UPDATE pull_requests
SET default_branch = CASE WHEN $2 <> '' THEN $2 ELSE default_branch END,
	is_private = $3,
	event_time = GREATEST(event_time, $4)
WHERE repository = $1 AND state = 'open'
`,
				repo.Repository, repo.DefaultBranch, repo.IsPrivate, eventTime,
			)
			if err != nil {
				return false, err
			}
		}
	}

	if _, err := tx.Exec(ctx, `SELECT pg_notify($1, '')`, NotifyChannel); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// UpsertBackfill reconciles open pull requests, checks, and reviews from a GitHub API backfill.
// When repos is non-empty, any currently open pull request not present in prs is marked closed.
func (s *Store) UpsertBackfill(ctx context.Context, repos []string, prs []BackfillPR) (BackfillResult, error) {
	var res BackfillResult
	now := time.Now().UTC()

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return res, err
	}
	defer tx.Rollback(ctx)

	keepRepos := make([]string, 0, len(prs))
	keepNums := make([]int32, 0, len(prs))

	for _, pr := range prs {
		labels := pr.Labels
		if labels == nil {
			labels = []string{}
		}
		labelsJSON, err := json.Marshal(labels)
		if err != nil {
			return res, err
		}
		assignees := pr.Assignees
		if assignees == nil {
			assignees = []string{}
		}
		assigneesJSON, err := json.Marshal(assignees)
		if err != nil {
			return res, err
		}
		authorType := pr.AuthorType
		if authorType == "" {
			authorType = "User"
		}
		createdAt := pr.CreatedAt
		if createdAt.IsZero() {
			createdAt = now
		}
		updatedAt := pr.UpdatedAt
		if updatedAt.IsZero() {
			updatedAt = now
		}

		_, err = tx.Exec(ctx, `
INSERT INTO pull_requests (
	repository, pr_number, title, html_url, state, draft, is_private,
	author_login, author_type, head_ref, head_sha, base_ref, default_branch,
	labels, assignees, mergeable_state, created_at, updated_at, closed_at, merged_at, event_time
) VALUES (
	$1, $2, $3, $4, 'open', $5, $6,
	$7, $8, $9, $10, $11, $12,
	$13, $14, $15, $16, $17, NULL, NULL, $18
)
ON CONFLICT (repository, pr_number) DO UPDATE SET
	title = EXCLUDED.title,
	html_url = EXCLUDED.html_url,
	state = 'open',
	draft = EXCLUDED.draft,
	is_private = EXCLUDED.is_private,
	author_login = EXCLUDED.author_login,
	author_type = EXCLUDED.author_type,
	head_ref = EXCLUDED.head_ref,
	head_sha = EXCLUDED.head_sha,
	base_ref = EXCLUDED.base_ref,
	default_branch = EXCLUDED.default_branch,
	labels = EXCLUDED.labels,
	assignees = EXCLUDED.assignees,
	mergeable_state = EXCLUDED.mergeable_state,
	created_at = EXCLUDED.created_at,
	updated_at = EXCLUDED.updated_at,
	closed_at = NULL,
	merged_at = NULL,
	event_time = GREATEST(pull_requests.event_time, EXCLUDED.event_time)
`,
			pr.Repository, pr.PRNumber, pr.Title, pr.HTMLURL, pr.Draft, pr.IsPrivate,
			pr.AuthorLogin, authorType, pr.HeadRef, pr.HeadSHA, pr.BaseRef, pr.DefaultBranch,
			labelsJSON, assigneesJSON, pr.MergeableState, createdAt, updatedAt, now,
		)
		if err != nil {
			return res, err
		}
		res.Upserted++
		keepRepos = append(keepRepos, pr.Repository)
		keepNums = append(keepNums, int32(pr.PRNumber))

		for _, chk := range pr.Checks {
			chkUpdated := chk.UpdatedAt
			if chkUpdated.IsZero() {
				chkUpdated = now
			}
			_, err = tx.Exec(ctx, `
INSERT INTO pr_checks (repository, head_sha, check_name, status, conclusion, updated_at)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (repository, head_sha, check_name) DO UPDATE SET
	status = EXCLUDED.status,
	conclusion = EXCLUDED.conclusion,
	updated_at = EXCLUDED.updated_at
WHERE pr_checks.updated_at <= EXCLUDED.updated_at
`,
				pr.Repository, pr.HeadSHA, chk.Name, chk.Status, chk.Conclusion, chkUpdated,
			)
			if err != nil {
				return res, err
			}
		}

		for _, rev := range pr.Reviews {
			submittedAt := rev.SubmittedAt
			if submittedAt.IsZero() {
				submittedAt = now
			}
			_, err = tx.Exec(ctx, `
INSERT INTO pr_reviews (repository, pr_number, reviewer_login, state, submitted_at)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (repository, pr_number, reviewer_login) DO UPDATE SET
	state = EXCLUDED.state,
	submitted_at = EXCLUDED.submitted_at
WHERE pr_reviews.submitted_at <= EXCLUDED.submitted_at
`,
				pr.Repository, pr.PRNumber, rev.ReviewerLogin, rev.State, submittedAt,
			)
			if err != nil {
				return res, err
			}
		}
	}

	if len(repos) > 0 {
		if len(keepRepos) == 0 {
			tag, err := tx.Exec(ctx, `
UPDATE pull_requests
SET state = 'closed',
	closed_at = COALESCE(closed_at, $1),
	event_time = GREATEST(event_time, $1)
WHERE state = 'open'
`, now)
			if err != nil {
				return res, err
			}
			res.Closed = int(tag.RowsAffected())
		} else {
			tag, err := tx.Exec(ctx, `
UPDATE pull_requests p
SET state = 'closed',
	closed_at = COALESCE(p.closed_at, $1),
	event_time = GREATEST(p.event_time, $1)
WHERE p.state = 'open'
	AND NOT EXISTS (
		SELECT 1
		FROM unnest($2::text[], $3::int4[]) AS keep(repository, pr_number)
		WHERE keep.repository = p.repository AND keep.pr_number = p.pr_number
	)
`, now, keepRepos, keepNums)
			if err != nil {
				return res, err
			}
			res.Closed = int(tag.RowsAffected())
		}
	}

	if _, err := tx.Exec(ctx, `SELECT pg_notify($1, '')`, NotifyChannel); err != nil {
		return res, err
	}
	if err := tx.Commit(ctx); err != nil {
		return res, err
	}
	return res, nil
}

type repoSHAKey struct {
	repo string
	sha  string
}

type repoPRKey struct {
	repo   string
	number int
}

type checkRow struct {
	status     string
	conclusion string
}

// Snapshot reads all open pull requests along with aggregated check and review states
// within a RepeatableRead read-only transaction.
func (s *Store) Snapshot(ctx context.Context) (*Snapshot, error) {
	out := &Snapshot{
		GeneratedAt:  time.Now().UTC(),
		PullRequests: []PullRequest{},
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	prRows, err := tx.Query(ctx, `
SELECT repository, pr_number, title, html_url, state, draft, is_private,
	author_login, author_type, head_ref, head_sha, base_ref, default_branch,
	labels, assignees, mergeable_state, created_at, updated_at
FROM pull_requests
WHERE state = 'open'
ORDER BY updated_at DESC, repository ASC, pr_number ASC
`)
	if err != nil {
		return nil, err
	}
	for prRows.Next() {
		var pr PullRequest
		var labelsRaw []byte
		var assigneesRaw []byte
		if err := prRows.Scan(
			&pr.Repository, &pr.PRNumber, &pr.Title, &pr.HTMLURL, &pr.State, &pr.Draft, &pr.IsPrivate,
			&pr.AuthorLogin, &pr.AuthorType, &pr.HeadRef, &pr.HeadSHA, &pr.BaseRef, &pr.DefaultBranch,
			&labelsRaw, &assigneesRaw, &pr.MergeableState, &pr.CreatedAt, &pr.UpdatedAt,
		); err != nil {
			prRows.Close()
			return nil, err
		}
		if len(labelsRaw) > 0 {
			if err := json.Unmarshal(labelsRaw, &pr.Labels); err != nil {
				prRows.Close()
				return nil, errors.New("invalid stored pull request labels")
			}
		}
		if pr.Labels == nil {
			pr.Labels = []string{}
		}
		if len(assigneesRaw) > 0 {
			if err := json.Unmarshal(assigneesRaw, &pr.Assignees); err != nil {
				prRows.Close()
				return nil, errors.New("invalid stored pull request assignees")
			}
		}
		if pr.Assignees == nil {
			pr.Assignees = []string{}
		}
		out.PullRequests = append(out.PullRequests, pr)
	}
	prRows.Close()
	if err := prRows.Err(); err != nil {
		return nil, err
	}

	checksByKey := make(map[repoSHAKey][]checkRow)
	checkRows, err := tx.Query(ctx, `
SELECT c.repository, c.head_sha, c.status, c.conclusion
FROM pr_checks c
WHERE EXISTS (
	SELECT 1 FROM pull_requests p
	WHERE p.state = 'open' AND p.repository = c.repository AND p.head_sha = c.head_sha
)
`)
	if err != nil {
		return nil, err
	}
	for checkRows.Next() {
		var repo, sha, status, conclusion string
		if err := checkRows.Scan(&repo, &sha, &status, &conclusion); err != nil {
			checkRows.Close()
			return nil, err
		}
		k := repoSHAKey{repo: repo, sha: sha}
		checksByKey[k] = append(checksByKey[k], checkRow{status: status, conclusion: conclusion})
	}
	checkRows.Close()
	if err := checkRows.Err(); err != nil {
		return nil, err
	}

	reviewsByKey := make(map[repoPRKey][]string)
	reviewRows, err := tx.Query(ctx, `
SELECT r.repository, r.pr_number, r.state
FROM pr_reviews r
WHERE EXISTS (
	SELECT 1 FROM pull_requests p
	WHERE p.state = 'open' AND p.repository = r.repository AND p.pr_number = r.pr_number
)
`)
	if err != nil {
		return nil, err
	}
	for reviewRows.Next() {
		var repo, state string
		var num int
		if err := reviewRows.Scan(&repo, &num, &state); err != nil {
			reviewRows.Close()
			return nil, err
		}
		k := repoPRKey{repo: repo, number: num}
		reviewsByKey[k] = append(reviewsByKey[k], state)
	}
	reviewRows.Close()
	if err := reviewRows.Err(); err != nil {
		return nil, err
	}

	for i := range out.PullRequests {
		pr := &out.PullRequests[i]
		pr.CheckState, pr.ChecksPassing, pr.ChecksFailing, pr.ChecksPending = computeChecks(
			checksByKey[repoSHAKey{repo: pr.Repository, sha: pr.HeadSHA}],
		)
		pr.ReviewState, pr.Approvals, pr.ChangesRequested = computeReviews(
			reviewsByKey[repoPRKey{repo: pr.Repository, number: pr.PRNumber}],
		)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return out, nil
}

func computeChecks(checks []checkRow) (state CheckState, passing, failing, pending int) {
	for _, c := range checks {
		status := strings.ToLower(strings.TrimSpace(c.status))
		conclusion := strings.ToLower(strings.TrimSpace(c.conclusion))
		switch status {
		case "queued", "in_progress", "pending", "waiting", "requested", "expected":
			pending++
		default:
			outcome := conclusion
			if outcome == "" {
				outcome = status
			}
			switch outcome {
			case "success", "skipped", "neutral":
				passing++
			default:
				failing++
			}
		}
	}
	switch {
	case failing > 0:
		state = CheckStateFailing
	case pending > 0:
		state = CheckStatePending
	case passing > 0:
		state = CheckStatePassing
	default:
		state = CheckStateNone
	}
	return state, passing, failing, pending
}

func computeReviews(states []string) (state ReviewState, approvals, changesRequested int) {
	commented := 0
	for _, raw := range states {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "approved":
			approvals++
		case "changes_requested":
			changesRequested++
		case "commented":
			commented++
		}
	}
	switch {
	case changesRequested > 0:
		state = ReviewStateChangesRequested
	case approvals > 0:
		state = ReviewStateApproved
	case commented > 0:
		state = ReviewStateCommented
	default:
		state = ReviewStateNone
	}
	return state, approvals, changesRequested
}

// Prune removes expired deliveries, closed/merged pull requests, and unreferenced check/review rows.
// Open pull requests and their associated checks and reviews are never pruned.
func (s *Store) Prune(ctx context.Context, retention time.Duration) (int64, error) {
	if retention < 24*time.Hour {
		return 0, errors.New("retention must be at least one day")
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	cutoff := time.Now().UTC().Add(-retention)
	var deleted int64

	tag, err := tx.Exec(ctx, `DELETE FROM dashboard_deliveries WHERE received_at < $1`, cutoff)
	if err != nil {
		return 0, err
	}
	deleted += tag.RowsAffected()

	tag, err = tx.Exec(ctx, `DELETE FROM pull_requests WHERE state <> 'open' AND event_time < $1`, cutoff)
	if err != nil {
		return 0, err
	}
	deleted += tag.RowsAffected()

	tag, err = tx.Exec(ctx, `
DELETE FROM pr_checks c
WHERE c.updated_at < $1
	AND NOT EXISTS (
		SELECT 1 FROM pull_requests p
		WHERE p.state = 'open' AND p.repository = c.repository AND p.head_sha = c.head_sha
	)
`, cutoff)
	if err != nil {
		return 0, err
	}
	deleted += tag.RowsAffected()

	tag, err = tx.Exec(ctx, `
DELETE FROM pr_reviews r
WHERE NOT EXISTS (
	SELECT 1 FROM pull_requests p
	WHERE p.state = 'open' AND p.repository = r.repository AND p.pr_number = r.pr_number
)
`)
	if err != nil {
		return 0, err
	}
	deleted += tag.RowsAffected()

	if deleted > 0 {
		if _, err := tx.Exec(ctx, `SELECT pg_notify($1, '')`, NotifyChannel); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return deleted, nil
}

// Listen owns a dedicated PostgreSQL session outside the query pool.
// Reconnection invokes onChange to repair any notifications missed while disconnected.
func (s *Store) Listen(ctx context.Context, onChange func()) error {
	for ctx.Err() == nil {
		err := s.listenOnce(ctx, onChange)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		slog.Warn("database notification connection lost; reconnecting", "reason", "database connection unavailable")
		_ = err // Database errors may contain connection credentials; never log them.
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return ctx.Err()
}

func (s *Store) listenOnce(ctx context.Context, onChange func()) error {
	conn, err := pgx.Connect(ctx, s.url)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	if _, err = conn.Exec(ctx, `LISTEN `+NotifyChannel); err != nil {
		return err
	}
	onChange()
	for {
		if _, err = conn.WaitForNotification(ctx); err != nil {
			return fmt.Errorf("notification wait: %w", err)
		}
		onChange()
	}
}
