package web

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/UnitVectorY-Labs/ghprdashboard/internal/config"
	"github.com/UnitVectorY-Labs/ghprdashboard/internal/store"
)

type fakeSource struct {
	mu       sync.Mutex
	snapshot *store.Snapshot
	err      error
}

func (f *fakeSource) Snapshot(_ context.Context) (*store.Snapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snapshot, f.err
}

func (f *fakeSource) Listen(ctx context.Context, onChange func()) {
	onChange()
	<-ctx.Done()
}

func testConfig() *config.Config {
	return &config.Config{
		Organization:        "example-org",
		TrustedContributors: []string{"alice", "bob"},
		DependabotAuthors:   []string{"dependabot[bot]"},
		IgnoredAuthors:      []string{"ignored-bot[bot]"},
	}
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestBuildViewModelGroupingAndClassification(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	snap := &store.Snapshot{
		GeneratedAt: now,
		PullRequests: []store.PullRequest{
			// Ignored author — must be excluded completely
			{
				Repository:  "example-org/repo-ignored",
				PRNumber:    99,
				Title:       "Should be ignored",
				HTMLURL:     "https://github.com/example-org/repo-ignored/pull/99",
				AuthorLogin: "ignored-bot[bot]",
				HeadRef:     "chore/noise",
				UpdatedAt:   now,
			},
			// Dependabot GitHub Actions bump across 2 repos (same exact head_ref)
			{
				Repository:    "example-org/repo-b",
				PRNumber:      12,
				Title:         "Bump actions/checkout from 4.1.0 to 4.2.0",
				HTMLURL:       "https://github.com/example-org/repo-b/pull/12",
				AuthorLogin:   "dependabot[bot]",
				AuthorType:    "Bot",
				HeadRef:       "dependabot/github_actions/actions/checkout-4.2.0",
				BaseRef:       "main",
				DefaultBranch: "main",
				CheckState:    store.CheckStatePassing,
				ChecksPassing: 3,
				ReviewState:   store.ReviewStateApproved,
				Approvals:     1,
				UpdatedAt:     now.Add(-10 * time.Minute),
			},
			{
				Repository:    "example-org/repo-a",
				PRNumber:      11,
				Title:         "chore(deps): bump actions/checkout from 4.0.0 to 4.2.0",
				HTMLURL:       "https://github.com/example-org/repo-a/pull/11",
				IsPrivate:     true,
				AuthorLogin:   "dependabot[bot]",
				AuthorType:    "Bot",
				HeadRef:       "dependabot/github_actions/actions/checkout-4.2.0",
				BaseRef:       "main",
				DefaultBranch: "main",
				CheckState:    store.CheckStateFailing,
				ChecksFailing: 1,
				ReviewState:   store.ReviewStateNone,
				UpdatedAt:     now.Add(-5 * time.Minute),
			},
			// Dependabot Go bump across 2 repos (different sub-paths -> common prefix)
			{
				Repository:    "example-org/repo-c",
				PRNumber:      20,
				Title:         "Bump golang.org/x/net from 0.30.0 to 0.31.0 in /cmd/api",
				HTMLURL:       "https://github.com/example-org/repo-c/pull/20",
				AuthorLogin:   "dependabot[bot]",
				HeadRef:       "dependabot/go_modules/cmd/api/golang.org/x/net-0.31.0",
				BaseRef:       "main",
				DefaultBranch: "main",
				CheckState:    store.CheckStatePending,
				ChecksPending: 2,
				UpdatedAt:     now.Add(-2 * time.Hour),
			},
			{
				Repository:    "example-org/repo-d",
				PRNumber:      21,
				Title:         "Bump golang.org/x/net from 0.29.0 to 0.31.0 in /cmd/worker",
				HTMLURL:       "https://github.com/example-org/repo-d/pull/21",
				AuthorLogin:   "dependabot[bot]",
				HeadRef:       "dependabot/go_modules/cmd/worker/golang.org/x/net-0.31.0",
				BaseRef:       "main",
				DefaultBranch: "main",
				CheckState:    store.CheckStatePassing,
				ChecksPassing: 1,
				UpdatedAt:     now.Add(-1 * time.Hour),
			},
			// Trusted contributor PRs aggregated by exact head_ref across repos
			{
				Repository:    "example-org/repo-z",
				PRNumber:      30,
				Title:         "Standardize CI workflow",
				HTMLURL:       "https://github.com/example-org/repo-z/pull/30",
				AuthorLogin:   "alice",
				HeadRef:       "chore/ci-standardize",
				BaseRef:       "main",
				DefaultBranch: "main",
				CheckState:    store.CheckStatePassing,
				ChecksPassing: 2,
				UpdatedAt:     now.Add(-30 * time.Minute),
			},
			{
				Repository:    "example-org/repo-a",
				PRNumber:      31,
				Title:         "Standardize CI workflow",
				HTMLURL:       "https://github.com/example-org/repo-a/pull/31",
				AuthorLogin:   "bob",
				HeadRef:       "chore/ci-standardize",
				BaseRef:       "release/v2",
				DefaultBranch: "main",
				CheckState:    store.CheckStatePending,
				ChecksPending: 1,
				UpdatedAt:     now.Add(-15 * time.Minute),
			},
			// 3rd party PRs (older and newer to verify desc sort)
			{
				Repository:    "example-org/repo-open",
				PRNumber:      40,
				Title:         "Older external PR",
				HTMLURL:       "https://github.com/example-org/repo-open/pull/40",
				AuthorLogin:   "external-dev",
				AuthorType:    "User",
				HeadRef:       "fix-typo",
				BaseRef:       "main",
				DefaultBranch: "main",
				CheckState:    store.CheckStatePassing,
				ChecksPassing: 1,
				UpdatedAt:     now.Add(-4 * time.Hour),
			},
			{
				Repository:    "example-org/repo-open",
				PRNumber:      41,
				Title:         "Newer external bot PR",
				HTMLURL:       "https://github.com/example-org/repo-open/pull/41",
				Draft:         true,
				AuthorLogin:   "renovate[bot]",
				AuthorType:    "Bot",
				HeadRef:       "renovate/all",
				BaseRef:       "main",
				DefaultBranch: "main",
				CheckState:    store.CheckStateFailing,
				ChecksFailing: 2,
				ReviewState:   store.ReviewStateChangesRequested,
				UpdatedAt:     now.Add(-3 * time.Minute),
			},
		},
	}

	vm := BuildViewModel(snap, testConfig(), "1.2.3")

	if vm.TotalPRs != 8 {
		t.Fatalf("TotalPRs = %d, want 8", vm.TotalPRs)
	}
	if vm.DependabotPRs != 4 || vm.DependabotGroupCount != 2 {
		t.Fatalf("Dependabot = %d PRs / %d groups, want 4 / 2", vm.DependabotPRs, vm.DependabotGroupCount)
	}
	if vm.TrustedPRs != 2 || vm.TrustedGroupCount != 1 {
		t.Fatalf("Trusted = %d PRs / %d groups, want 2 / 1", vm.TrustedPRs, vm.TrustedGroupCount)
	}
	if vm.ThirdPartyCount != 2 || len(vm.ThirdPartyPRs) != 2 {
		t.Fatalf("ThirdParty = %d / %d, want 2", vm.ThirdPartyCount, len(vm.ThirdPartyPRs))
	}

	// Verify provider facets sorted by PRCount desc, then Label asc
	if len(vm.Providers) != 2 {
		t.Fatalf("Providers len = %d, want 2", len(vm.Providers))
	}
	if vm.Providers[0].Key != "github_actions" || vm.Providers[1].Key != "go_modules" {
		t.Fatalf("unexpected provider order: %+v", vm.Providers)
	}

	// Verify Dependabot groups
	ghGroup := vm.DependabotGroups[0]
	if ghGroup.ProviderKey != "github_actions" || ghGroup.PRCount != 2 {
		t.Fatalf("unexpected first dependabot group: %+v", ghGroup)
	}
	if ghGroup.CommonHeadRef != "dependabot/github_actions/actions/checkout-4.2.0" {
		t.Fatalf("CommonHeadRef = %q", ghGroup.CommonHeadRef)
	}
	wantMerge := "ghprmerge merge --org example-org --author 'dependabot[bot]' --source-branch dependabot/github_actions/actions/checkout-4.2.0 --confirm"
	if ghGroup.MergeCommand != wantMerge {
		t.Fatalf("MergeCommand = %q, want %q", ghGroup.MergeCommand, wantMerge)
	}
	if ghGroup.PRs[0].Repository != "example-org/repo-a" || ghGroup.PRs[1].Repository != "example-org/repo-b" {
		t.Fatalf("Dependabot group PRs not sorted by repo: %+v", ghGroup.PRs)
	}

	goGroup := vm.DependabotGroups[1]
	if goGroup.CommonHeadRef != "dependabot/go_modules/cmd" {
		t.Fatalf("Go group CommonHeadRef = %q, want dependabot/go_modules/cmd", goGroup.CommonHeadRef)
	}

	// Verify Trusted group
	tg := vm.TrustedGroups[0]
	if tg.HeadRef != "chore/ci-standardize" || tg.PRCount != 2 {
		t.Fatalf("unexpected trusted group: %+v", tg)
	}
	if len(tg.Authors) != 2 || tg.Authors[0] != "alice" || tg.Authors[1] != "bob" {
		t.Fatalf("unexpected trusted authors: %+v", tg.Authors)
	}
	wantTrustedMerge := "ghprmerge merge --org example-org --source-branch chore/ci-standardize --confirm"
	if tg.MergeCommand != wantTrustedMerge {
		t.Fatalf("Trusted MergeCommand = %q, want %q", tg.MergeCommand, wantTrustedMerge)
	}
	wantTrustedRebase := "ghprmerge rebase --org example-org --source-branch chore/ci-standardize"
	if tg.RebaseCommand != wantTrustedRebase {
		t.Fatalf("Trusted RebaseCommand = %q, want %q", tg.RebaseCommand, wantTrustedRebase)
	}
	if !tg.PRs[0].NonDefaultBase {
		t.Fatalf("expected repo-a PR to have NonDefaultBase=true")
	}

	// Verify 3rd party PRs sorted newest first
	if vm.ThirdPartyPRs[0].PRNumber != 41 || !vm.ThirdPartyPRs[0].IsBot {
		t.Fatalf("expected newest bot PR #41 first, got %+v", vm.ThirdPartyPRs[0])
	}
	if vm.ThirdPartyPRs[1].PRNumber != 40 || vm.ThirdPartyPRs[1].IsBot {
		t.Fatalf("expected older user PR #40 second, got %+v", vm.ThirdPartyPRs[1])
	}
}

func TestPagePartialSecurityHeadersAndXSSEscaping(t *testing.T) {
	now := time.Now().UTC()
	src := &fakeSource{
		snapshot: &store.Snapshot{
			GeneratedAt: now,
			PullRequests: []store.PullRequest{
				{
					Repository:  "example-org/xss-repo",
					PRNumber:    7,
					Title:       `<script>alert(1)</script>`,
					HTMLURL:     `javascript:alert(1)`,
					AuthorLogin: `evil"><script>alert(2)</script>`,
					HeadRef:     `feat/<script>alert(3)</script>`,
					BaseRef:     "main",
					CheckState:  store.CheckStateFailing,
					UpdatedAt:   now,
				},
				{
					Repository:  "example-org/safe-repo",
					PRNumber:    8,
					Title:       "Bump actions/checkout from 4.0.0 to 4.1.0",
					HTMLURL:     "https://github.com/example-org/safe-repo/pull/8",
					AuthorLogin: "dependabot[bot]",
					HeadRef:     "dependabot/github_actions/actions/checkout-4.1.0",
					BaseRef:     "main",
					CheckState:  store.CheckStatePassing,
					UpdatedAt:   now,
				},
			},
		},
	}

	srv, err := NewServer(src, testConfig(), "test-ver", testLogger())
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	handler := srv.Handler()

	// Full page render GET /
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, body = %s", rec.Code, rec.Body.String())
	}

	// Verify strict security headers
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != cspHeader {
		t.Errorf("Content-Security-Policy = %q, want %q", got, cspHeader)
	}

	body := rec.Body.String()
	for _, want := range []string{
		"Pull Request Dashboard",
		"example-org",
		"Version test-ver",
		"https://github.com/UnitVectorY-Labs/ghprdashboard",
		"&lt;script&gt;alert(1)&lt;/script&gt;",
		"actions/checkout → 4.1.0",
		"https://github.com/example-org/safe-repo/pull/8",
		`id="dashboard"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET / body missing %q", want)
		}
	}

	// Ensure zero XSS injection and zero inline style attributes
	for _, forbidden := range []string{
		"<script>alert(",
		"javascript:alert(",
		`style="`,
	} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("GET / body contains forbidden content %q", forbidden)
		}
	}

	// Partial render GET /dashboard
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/dashboard", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /dashboard status = %d", rec.Code)
	}
	partial := rec.Body.String()
	if strings.Contains(partial, "<!doctype") || strings.Contains(partial, "<html") {
		t.Fatal("GET /dashboard must return partial HTML without document wrapper")
	}
	if !strings.Contains(partial, `id="dashboard"`) {
		t.Fatal("GET /dashboard missing #dashboard root")
	}
}

func TestUnavailableDoesNotLeakInternalError(t *testing.T) {
	src := &fakeSource{err: errors.New("postgres://admin:supersecret@db.internal:5432/prod")}
	srv, err := NewServer(src, testConfig(), "v1", testLogger())
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "supersecret") || strings.Contains(rec.Body.String(), "postgres://") {
		t.Fatalf("error response leaked internal details: %q", rec.Body.String())
	}
}

func TestEventStreamInitialAndBroadcastUpdate(t *testing.T) {
	now := time.Now().UTC()
	src := &fakeSource{
		snapshot: &store.Snapshot{
			GeneratedAt: now,
			PullRequests: []store.PullRequest{
				{
					Repository:  "example-org/repo-1",
					PRNumber:    1,
					Title:       "Initial PR",
					HTMLURL:     "https://github.com/example-org/repo-1/pull/1",
					AuthorLogin: "outside-user",
					HeadRef:     "patch-1",
					UpdatedAt:   now,
				},
			},
		},
	}

	srv, err := NewServer(src, testConfig(), "v1", testLogger())
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/events", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /events: %v", err)
	}
	defer resp.Body.Close()

	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	if got := resp.Header.Get("X-Accel-Buffering"); got != "no" {
		t.Fatalf("X-Accel-Buffering = %q, want no", got)
	}
	if got := resp.Header.Get("Content-Security-Policy"); got != cspHeader {
		t.Fatalf("CSP header missing on SSE response: %q", got)
	}

	reader := bufio.NewReader(resp.Body)
	readDashboardEvent := func() string {
		t.Helper()
		eventLine, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read event line: %v", err)
		}
		if eventLine != "event: dashboard\n" {
			t.Fatalf("event line = %q, want event: dashboard", eventLine)
		}
		dataLine, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read data line: %v", err)
		}
		_, _ = reader.ReadString('\n') // blank separator line
		var payload struct {
			HTML string `json:"html"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(dataLine, "data: ")), &payload); err != nil {
			t.Fatalf("unmarshal sse payload: %v", err)
		}
		return payload.HTML
	}

	firstHTML := readDashboardEvent()
	if !strings.Contains(firstHTML, "Initial PR") {
		t.Fatalf("initial SSE event missing Initial PR")
	}

	// Update snapshot and trigger broadcast
	src.mu.Lock()
	src.snapshot = &store.Snapshot{
		GeneratedAt: now.Add(time.Minute),
		PullRequests: []store.PullRequest{
			{
				Repository:  "example-org/repo-2",
				PRNumber:    2,
				Title:       "Broadcasted PR",
				HTMLURL:     "https://github.com/example-org/repo-2/pull/2",
				AuthorLogin: "outside-user",
				HeadRef:     "patch-2",
				UpdatedAt:   now.Add(time.Minute),
			},
		},
	}
	src.mu.Unlock()
	srv.broadcast()

	secondHTML := readDashboardEvent()
	if !strings.Contains(secondHTML, "Broadcasted PR") {
		t.Fatalf("broadcast SSE event missing Broadcasted PR")
	}

	// Disconnect and ensure client channel is cleaned up
	resp.Body.Close()
	cancel()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		srv.mu.Lock()
		n := len(srv.clients)
		srv.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("SSE client subscription was not cleaned up after disconnect")
}

func TestStaticAssetsAndSafeGitHubURL(t *testing.T) {
	srv, err := NewServer(&fakeSource{}, testConfig(), "v1", testLogger())
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	handler := srv.Handler()

	assets := []string{
		"/static/uvy.css",
		"/static/uvy.js",
		"/static/htmx.min.js",
		"/static/style.css",
		"/static/app.js",
		"/static/uvy-standalone-mark-light.svg",
		"/static/uvy-standalone-mark-dark.svg",
	}
	for _, path := range assets {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
			t.Errorf("GET %s: status=%d len=%d", path, rec.Code, rec.Body.Len())
		}
		if got := rec.Header().Get("Content-Security-Policy"); got != cspHeader {
			t.Errorf("GET %s: missing CSP header", path)
		}
	}

	unsafeURLs := []string{
		"",
		"javascript:alert(1)",
		"http://github.com/org/repo/pull/1",
		"https://github.com.evil.example/org/repo/pull/1",
		"https://user:pass@github.com/org/repo/pull/1",
		"//github.com/org/repo/pull/1",
	}
	for _, raw := range unsafeURLs {
		if got := SafeGitHubURL(raw); got != "" {
			t.Errorf("SafeGitHubURL(%q) = %q, want empty", raw, got)
		}
	}

	safe := "https://github.com/UnitVectorY-Labs/ghprdashboard/pull/42"
	if got := SafeGitHubURL(safe); got != safe {
		t.Errorf("SafeGitHubURL(%q) = %q, want %q", safe, got, safe)
	}
}
