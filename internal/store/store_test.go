package store

import (
	"context"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/UnitVectorY-Labs/ghprdashboard/internal/events"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL to isolated localhost ghprdashboard_test database")
	}
	u, err := url.Parse(dsn)
	if err != nil || (u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1") || u.Path != "/ghprdashboard_test" {
		t.Fatal("integration tests require localhost/ghprdashboard_test")
	}
	s, err := Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(context.Background(), `TRUNCATE dashboard_deliveries, pull_requests, pr_checks, pr_reviews`); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestComputeChecks(t *testing.T) {
	tests := []struct {
		name        string
		checks      []checkRow
		wantState   CheckState
		wantPassing int
		wantFailing int
		wantPending int
	}{
		{
			name:      "empty",
			wantState: CheckStateNone,
		},
		{
			name: "passing variants",
			checks: []checkRow{
				{status: "completed", conclusion: "success"},
				{status: "completed", conclusion: "skipped"},
				{status: "completed", conclusion: "neutral"},
				{status: "success", conclusion: "success"},
			},
			wantState:   CheckStatePassing,
			wantPassing: 4,
		},
		{
			name: "pending overrides passing",
			checks: []checkRow{
				{status: "completed", conclusion: "success"},
				{status: "queued", conclusion: ""},
				{status: "in_progress", conclusion: ""},
				{status: "pending", conclusion: "pending"},
			},
			wantState:   CheckStatePending,
			wantPassing: 1,
			wantPending: 3,
		},
		{
			name: "failing overrides pending and passing",
			checks: []checkRow{
				{status: "completed", conclusion: "success"},
				{status: "in_progress", conclusion: ""},
				{status: "completed", conclusion: "failure"},
				{status: "completed", conclusion: "timed_out"},
				{status: "completed", conclusion: "cancelled"},
				{status: "completed", conclusion: "action_required"},
				{status: "error", conclusion: "error"},
			},
			wantState:   CheckStateFailing,
			wantPassing: 1,
			wantPending: 1,
			wantFailing: 5,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			state, passing, failing, pending := computeChecks(tc.checks)
			if state != tc.wantState || passing != tc.wantPassing || failing != tc.wantFailing || pending != tc.wantPending {
				t.Fatalf("got (%s, pass=%d, fail=%d, pend=%d), want (%s, pass=%d, fail=%d, pend=%d)",
					state, passing, failing, pending, tc.wantState, tc.wantPassing, tc.wantFailing, tc.wantPending)
			}
		})
	}
}

func TestComputeReviews(t *testing.T) {
	tests := []struct {
		name      string
		states    []string
		wantState ReviewState
		wantApp   int
		wantCR    int
	}{
		{name: "empty", wantState: ReviewStateNone},
		{name: "dismissed only", states: []string{"dismissed"}, wantState: ReviewStateNone},
		{name: "commented only", states: []string{"commented"}, wantState: ReviewStateCommented},
		{name: "approved overrides commented", states: []string{"commented", "approved", "APPROVED"}, wantState: ReviewStateApproved, wantApp: 2},
		{name: "changes requested overrides approved", states: []string{"approved", "changes_requested", "commented"}, wantState: ReviewStateChangesRequested, wantApp: 1, wantCR: 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			state, app, cr := computeReviews(tc.states)
			if state != tc.wantState || app != tc.wantApp || cr != tc.wantCR {
				t.Fatalf("got (%s, approvals=%d, cr=%d), want (%s, approvals=%d, cr=%d)",
					state, app, cr, tc.wantState, tc.wantApp, tc.wantCR)
			}
		})
	}
}

func TestOpenInvalidURLDoesNotLeakCredentials(t *testing.T) {
	_, err := Open(context.Background(), "postgres://secretuser:supersecretpass@invalid host/db")
	if err == nil {
		t.Fatal("expected error for invalid URL")
	}
	if strings.Contains(err.Error(), "secretuser") || strings.Contains(err.Error(), "supersecretpass") {
		t.Fatalf("error leaked credentials: %v", err)
	}
}

func TestApplyValidation(t *testing.T) {
	var s Store
	if applied, err := s.Apply(context.Background(), nil); err == nil || applied {
		t.Fatalf("expected error for nil event, got applied=%v err=%v", applied, err)
	}
	if applied, err := s.Apply(context.Background(), &events.Event{DeliveryID: "d1"}); err == nil || applied {
		t.Fatalf("expected error for empty payload, got applied=%v err=%v", applied, err)
	}
	if applied, err := s.Apply(context.Background(), &events.Event{PullRequest: &events.PullRequestEvent{}}); err == nil || applied {
		t.Fatalf("expected error for empty delivery id, got applied=%v err=%v", applied, err)
	}
}

func TestPruneMinimumRetention(t *testing.T) {
	var s Store
	if n, err := s.Prune(context.Background(), 23*time.Hour); err == nil || n != 0 {
		t.Fatalf("expected retention error, got n=%d err=%v", n, err)
	}
}

func TestApplyDeduplicationAndMonotonicOrdering(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	openEv := &events.Event{
		DeliveryID: "d-open-1",
		EventType:  "pull_request",
		Action:     "opened",
		ReceivedAt: now,
		PullRequest: &events.PullRequestEvent{
			Repository:     "org/repo",
			PRNumber:       42,
			Title:          "Initial title",
			HTMLURL:        "https://github.com/org/repo/pull/42",
			State:          "open",
			AuthorLogin:    "alice",
			AuthorType:     "User",
			HeadRef:        "feat",
			HeadSHA:        "sha1",
			BaseRef:        "main",
			DefaultBranch:  "main",
			Labels:         []string{"enhancement"},
			MergeableState: "clean",
			CreatedAt:      now,
			UpdatedAt:      now,
			EventTime:      now,
		},
	}

	applied, err := s.Apply(ctx, openEv)
	if err != nil || !applied {
		t.Fatalf("first apply: applied=%v err=%v", applied, err)
	}

	// Duplicate delivery ID must be ignored.
	dupEv := *openEv
	dupPR := *openEv.PullRequest
	dupPR.Title = "Should not overwrite"
	dupPR.EventTime = now.Add(time.Hour)
	dupEv.PullRequest = &dupPR
	applied, err = s.Apply(ctx, &dupEv)
	if err != nil || applied {
		t.Fatalf("duplicate apply: applied=%v err=%v", applied, err)
	}

	// Older event must not overwrite newer state.
	olderPR := *openEv.PullRequest
	olderPR.Title = "Stale title"
	olderPR.EventTime = now.Add(-time.Minute)
	applied, err = s.Apply(ctx, &events.Event{
		DeliveryID:  "d-stale",
		EventType:   "pull_request",
		Action:      "edited",
		ReceivedAt:  now,
		PullRequest: &olderPR,
	})
	if err != nil || !applied {
		t.Fatalf("stale apply: applied=%v err=%v", applied, err)
	}

	snap, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.PullRequests) != 1 || snap.PullRequests[0].Title != "Initial title" {
		t.Fatalf("unexpected snapshot after stale/dup: %+v", snap.PullRequests)
	}

	// Close the PR.
	closedAt := now.Add(time.Minute)
	closePR := *openEv.PullRequest
	closePR.State = "closed"
	closePR.ClosedAt = &closedAt
	closePR.UpdatedAt = closedAt
	closePR.EventTime = closedAt
	if _, err := s.Apply(ctx, &events.Event{
		DeliveryID:  "d-close",
		EventType:   "pull_request",
		Action:      "closed",
		ReceivedAt:  closedAt,
		PullRequest: &closePR,
	}); err != nil {
		t.Fatal(err)
	}

	snap, err = s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.PullRequests) != 0 {
		t.Fatalf("closed PR should not appear in open snapshot: %+v", snap.PullRequests)
	}

	// Same-timestamp non-reopened open event must not regress closed state.
	staleOpen := *openEv.PullRequest
	staleOpen.State = "open"
	staleOpen.EventTime = closedAt
	if _, err := s.Apply(ctx, &events.Event{
		DeliveryID:  "d-same-ts-open",
		EventType:   "pull_request",
		Action:      "edited",
		ReceivedAt:  closedAt,
		PullRequest: &staleOpen,
	}); err != nil {
		t.Fatal(err)
	}
	snap, err = s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.PullRequests) != 0 {
		t.Fatalf("non-reopened same-ts event should not reopen closed PR")
	}

	// Reopened event reopens the PR.
	reopenTime := closedAt.Add(time.Second)
	reopenPR := *openEv.PullRequest
	reopenPR.State = "open"
	reopenPR.Title = "Reopened title"
	reopenPR.UpdatedAt = reopenTime
	reopenPR.EventTime = reopenTime
	if _, err := s.Apply(ctx, &events.Event{
		DeliveryID:  "d-reopen",
		EventType:   "pull_request",
		Action:      "reopened",
		ReceivedAt:  reopenTime,
		PullRequest: &reopenPR,
	}); err != nil {
		t.Fatal(err)
	}
	snap, err = s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.PullRequests) != 1 || snap.PullRequests[0].Title != "Reopened title" {
		t.Fatalf("reopened PR missing from snapshot: %+v", snap.PullRequests)
	}
}

func TestApplyChecksReviewsAndRepositoryEvents(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	if _, err := s.Apply(ctx, &events.Event{
		DeliveryID: "pr-1",
		EventType:  "pull_request",
		Action:     "opened",
		ReceivedAt: now,
		PullRequest: &events.PullRequestEvent{
			Repository:    "org/repo",
			PRNumber:      7,
			Title:         "Add feature",
			HTMLURL:       "https://github.com/org/repo/pull/7",
			State:         "open",
			AuthorLogin:   "bob",
			HeadRef:       "feat",
			HeadSHA:       "abc123",
			BaseRef:       "main",
			DefaultBranch: "main",
			CreatedAt:     now,
			UpdatedAt:     now,
			EventTime:     now,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Check run passing + commit status failing.
	if _, err := s.Apply(ctx, &events.Event{
		DeliveryID: "chk-1",
		EventType:  "check_run",
		ReceivedAt: now,
		CheckRun: &events.CheckRunEvent{
			Repository: "org/repo",
			HeadSHA:    "abc123",
			CheckName:  "build",
			Status:     "completed",
			Conclusion: "success",
			UpdatedAt:  now,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(ctx, &events.Event{
		DeliveryID: "st-1",
		EventType:  "status",
		ReceivedAt: now,
		CommitStatus: &events.CommitStatusEvent{
			Repository: "org/repo",
			HeadSHA:    "abc123",
			Context:    "ci/lint",
			State:      "failure",
			UpdatedAt:  now,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Reviews: one approval, one changes_requested.
	if _, err := s.Apply(ctx, &events.Event{
		DeliveryID: "rev-1",
		EventType:  "pull_request_review",
		ReceivedAt: now,
		Review: &events.ReviewEvent{
			Repository:    "org/repo",
			PRNumber:      7,
			ReviewerLogin: "alice",
			State:         "approved",
			SubmittedAt:   now,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(ctx, &events.Event{
		DeliveryID: "rev-2",
		EventType:  "pull_request_review",
		ReceivedAt: now,
		Review: &events.ReviewEvent{
			Repository:    "org/repo",
			PRNumber:      7,
			ReviewerLogin: "carol",
			State:         "changes_requested",
			SubmittedAt:   now,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Repository visibility and default branch update.
	if _, err := s.Apply(ctx, &events.Event{
		DeliveryID: "repo-edit",
		EventType:  "repository",
		Action:     "privatized",
		ReceivedAt: now.Add(time.Second),
		Repository: &events.RepositoryEvent{
			Repository:    "org/repo",
			Action:        "privatized",
			IsPrivate:     true,
			DefaultBranch: "trunk",
			EventTime:     now.Add(time.Second),
		},
	}); err != nil {
		t.Fatal(err)
	}

	snap, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.PullRequests) != 1 {
		t.Fatalf("expected 1 PR, got %d", len(snap.PullRequests))
	}
	pr := snap.PullRequests[0]
	if pr.CheckState != CheckStateFailing || pr.ChecksPassing != 1 || pr.ChecksFailing != 1 || pr.ChecksPending != 0 {
		t.Fatalf("unexpected check aggregation: %+v", pr)
	}
	if pr.ReviewState != ReviewStateChangesRequested || pr.Approvals != 1 || pr.ChangesRequested != 1 {
		t.Fatalf("unexpected review aggregation: %+v", pr)
	}
	if !pr.IsPrivate || pr.DefaultBranch != "trunk" {
		t.Fatalf("repository update not reflected: private=%v default_branch=%q", pr.IsPrivate, pr.DefaultBranch)
	}

	// Archiving the repo closes its open PRs.
	if _, err := s.Apply(ctx, &events.Event{
		DeliveryID: "repo-arch",
		EventType:  "repository",
		Action:     "archived",
		ReceivedAt: now.Add(2 * time.Second),
		Repository: &events.RepositoryEvent{
			Repository: "org/repo",
			Action:     "archived",
			Archived:   true,
			EventTime:  now.Add(2 * time.Second),
		},
	}); err != nil {
		t.Fatal(err)
	}
	snap, err = s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.PullRequests) != 0 {
		t.Fatalf("expected archived repo PRs to be closed, got %d", len(snap.PullRequests))
	}
}

func TestUpsertBackfillReconcilesOpenPRs(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	res, err := s.UpsertBackfill(ctx, []string{"org/a", "org/b"}, []BackfillPR{
		{
			Repository:    "org/a",
			PRNumber:      1,
			Title:         "PR 1",
			HTMLURL:       "https://github.com/org/a/pull/1",
			AuthorLogin:   "alice",
			HeadRef:       "b1",
			HeadSHA:       "sha1",
			BaseRef:       "main",
			DefaultBranch: "main",
			CreatedAt:     now,
			UpdatedAt:     now,
			Checks: []BackfillCheck{
				{Name: "test", Status: "completed", Conclusion: "success", UpdatedAt: now},
			},
			Reviews: []BackfillReview{
				{ReviewerLogin: "bob", State: "approved", SubmittedAt: now},
			},
		},
		{
			Repository:    "org/b",
			PRNumber:      2,
			Title:         "PR 2",
			HTMLURL:       "https://github.com/org/b/pull/2",
			AuthorLogin:   "bob",
			HeadRef:       "b2",
			HeadSHA:       "sha2",
			BaseRef:       "main",
			DefaultBranch: "main",
			CreatedAt:     now,
			UpdatedAt:     now,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Upserted != 2 || res.Closed != 0 {
		t.Fatalf("unexpected first backfill result: %+v", res)
	}

	// Second backfill drops org/b#2 -> must be marked closed.
	res, err = s.UpsertBackfill(ctx, []string{"org/a"}, []BackfillPR{
		{
			Repository:    "org/a",
			PRNumber:      1,
			Title:         "PR 1 updated",
			HTMLURL:       "https://github.com/org/a/pull/1",
			AuthorLogin:   "alice",
			HeadRef:       "b1",
			HeadSHA:       "sha1",
			BaseRef:       "main",
			DefaultBranch: "main",
			CreatedAt:     now,
			UpdatedAt:     now.Add(time.Minute),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Upserted != 1 || res.Closed != 1 {
		t.Fatalf("unexpected second backfill result: %+v", res)
	}

	snap, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.PullRequests) != 1 || snap.PullRequests[0].Title != "PR 1 updated" ||
		snap.PullRequests[0].CheckState != CheckStatePassing || snap.PullRequests[0].ReviewState != ReviewStateApproved {
		t.Fatalf("unexpected snapshot after backfill: %+v", snap.PullRequests)
	}
}

func TestPruneAndListen(t *testing.T) {
	s := testStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var changes atomic.Int32
	ready := make(chan struct{}, 4)
	go func() {
		_ = s.Listen(ctx, func() {
			changes.Add(1)
			select {
			case ready <- struct{}{}:
			default:
			}
		})
	}()

	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("listener did not connect")
	}

	old := time.Now().UTC().Add(-10 * 24 * time.Hour)
	closedAt := old
	if _, err := s.Apply(ctx, &events.Event{
		DeliveryID: "old-closed",
		EventType:  "pull_request",
		Action:     "closed",
		ReceivedAt: old,
		PullRequest: &events.PullRequestEvent{
			Repository:  "org/repo",
			PRNumber:    1,
			Title:       "Old closed",
			HTMLURL:     "https://github.com/org/repo/pull/1",
			State:       "closed",
			AuthorLogin: "alice",
			HeadRef:     "old",
			HeadSHA:     "oldsha",
			BaseRef:     "main",
			CreatedAt:   old,
			UpdatedAt:   old,
			ClosedAt:    &closedAt,
			EventTime:   old,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Apply(ctx, &events.Event{
		DeliveryID: "old-open",
		EventType:  "pull_request",
		Action:     "opened",
		ReceivedAt: old,
		PullRequest: &events.PullRequestEvent{
			Repository:  "org/repo",
			PRNumber:    2,
			Title:       "Old still open",
			HTMLURL:     "https://github.com/org/repo/pull/2",
			State:       "open",
			AuthorLogin: "bob",
			HeadRef:     "keep",
			HeadSHA:     "keepsha",
			BaseRef:     "main",
			CreatedAt:   old,
			UpdatedAt:   old,
			EventTime:   old,
		},
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("apply did not notify listener")
	}

	deleted, err := s.Prune(ctx, 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if deleted == 0 {
		t.Fatal("expected prune to delete expired rows")
	}

	snap, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.PullRequests) != 1 || snap.PullRequests[0].PRNumber != 2 {
		t.Fatalf("prune should retain open PR: %+v", snap.PullRequests)
	}
	if changes.Load() < 2 {
		t.Fatalf("expected at least 2 notifications, got %d", changes.Load())
	}
}
