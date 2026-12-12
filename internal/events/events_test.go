package events

import (
	"bytes"
	"compress/gzip"
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

func TestSafeGitHubURL(t *testing.T) {
	tests := []struct {
		raw  string
		want string
	}{
		{raw: "https://github.com/org/repo/pull/42", want: "https://github.com/org/repo/pull/42"},
		{raw: "http://github.com/org/repo/pull/42", want: ""},
		{raw: "https://evil.example.com/org/repo/pull/42", want: ""},
		{raw: "https://user:pass@github.com/org/repo/pull/42", want: ""},
		{raw: "https://github.com:8443/org/repo/pull/42", want: ""},
		{raw: "javascript:alert(1)", want: ""},
		{raw: "", want: ""},
	}
	for _, tc := range tests {
		if got := SafeGitHubURL(tc.raw); got != tc.want {
			t.Fatalf("SafeGitHubURL(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestDecodePullRequest(t *testing.T) {
	raw := []byte(`{
		"action": "opened",
		"repository": {
			"full_name": "org/repo",
			"private": true,
			"default_branch": "main"
		},
		"pull_request": {
			"number": 17,
			"title": "Add feature",
			"html_url": "https://github.com/org/repo/pull/17",
			"state": "open",
			"draft": true,
			"merged": false,
			"mergeable_state": "CLEAN",
			"user": {"login": "alice", "type": "User"},
			"head": {"ref": "feat/add", "sha": "abc123"},
			"base": {"ref": "main"},
			"labels": [{"name": "enhancement"}, {"name": "  "}, {"name": "go"}],
			"assignees": [{"login": " alice "}, {"login": "bob"}, {"login": "ALICE"}, {"login": "   "}],
			"created_at": "2026-01-01T10:00:00Z",
			"updated_at": "2026-01-01T11:00:00Z"
		}
	}`)

	ev, err := Decode(map[string]string{
		"gh_event":    "pull_request",
		"gh_delivery": "deliv-1",
		"compression": "none",
	}, raw)
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if ev.DeliveryID != "deliv-1" || ev.EventType != "pull_request" || ev.Action != "opened" {
		t.Fatalf("unexpected event header: %+v", ev)
	}
	if ev.PullRequest == nil {
		t.Fatalf("expected PullRequest to be populated")
	}
	pr := ev.PullRequest
	if pr.Repository != "org/repo" || pr.PRNumber != 17 || pr.State != "open" || !pr.Draft || !pr.IsPrivate {
		t.Fatalf("unexpected PR metadata: %+v", pr)
	}
	if pr.AuthorLogin != "alice" || pr.AuthorType != "User" {
		t.Fatalf("unexpected author: %+v", pr)
	}
	if pr.HeadRef != "feat/add" || pr.HeadSHA != "abc123" || pr.BaseRef != "main" || pr.DefaultBranch != "main" {
		t.Fatalf("unexpected refs: %+v", pr)
	}
	if pr.MergeableState != "clean" {
		t.Fatalf("MergeableState = %q, want clean", pr.MergeableState)
	}
	if !reflect.DeepEqual(pr.Labels, []string{"enhancement", "go"}) {
		t.Fatalf("Labels = %v, want [enhancement go]", pr.Labels)
	}
	if !reflect.DeepEqual(pr.Assignees, []string{"alice", "bob"}) {
		t.Fatalf("Assignees = %v, want [alice bob]", pr.Assignees)
	}
	if pr.HTMLURL != "https://github.com/org/repo/pull/17" {
		t.Fatalf("HTMLURL = %q", pr.HTMLURL)
	}
	wantUpdated := time.Date(2026, 1, 1, 11, 0, 0, 0, time.UTC)
	if !pr.EventTime.Equal(wantUpdated) {
		t.Fatalf("EventTime = %v, want %v", pr.EventTime, wantUpdated)
	}
}

func TestDecodePullRequestMergedState(t *testing.T) {
	raw := []byte(`{
		"action": "closed",
		"repository": {"full_name": "org/repo"},
		"pull_request": {
			"number": 9,
			"title": "Fix bug",
			"html_url": "https://evil.example/pr/9",
			"state": "closed",
			"merged": true,
			"merged_at": "2026-01-02T12:00:00Z",
			"closed_at": "2026-01-02T12:00:00Z",
			"created_at": "2026-01-01T12:00:00Z",
			"updated_at": "2026-01-02T12:00:00Z"
		}
	}`)

	ev, err := Decode(map[string]string{"gh_event": "pull_request"}, raw)
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if ev.PullRequest.State != "merged" {
		t.Fatalf("State = %q, want merged", ev.PullRequest.State)
	}
	if ev.PullRequest.HTMLURL != "" {
		t.Fatalf("expected unsafe URL to be cleared, got %q", ev.PullRequest.HTMLURL)
	}
	if ev.DeliveryID == "" {
		t.Fatalf("expected deterministic DeliveryID fallback when gh_delivery is empty")
	}
}

func TestDecodePullRequestReview(t *testing.T) {
	raw := []byte(`{
		"action": "submitted",
		"repository": {"full_name": "org/repo"},
		"pull_request": {"number": 5},
		"review": {
			"state": "CHANGES_REQUESTED",
			"user": {"login": "reviewer1"},
			"submitted_at": "2026-01-03T09:30:00Z"
		}
	}`)

	ev, err := Decode(map[string]string{"gh_event": "pull_request_review", "gh_delivery": "rev-1"}, raw)
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if ev.Review == nil {
		t.Fatalf("expected Review to be populated")
	}
	if ev.Review.Repository != "org/repo" || ev.Review.PRNumber != 5 || ev.Review.ReviewerLogin != "reviewer1" || ev.Review.State != "changes_requested" {
		t.Fatalf("unexpected review: %+v", ev.Review)
	}
}

func TestDecodeCheckRun(t *testing.T) {
	raw := []byte(`{
		"action": "completed",
		"repository": {"full_name": "org/repo"},
		"check_run": {
			"head_sha": "deadbeef",
			"name": "ci / test",
			"status": "COMPLETED",
			"conclusion": "SUCCESS",
			"started_at": "2026-01-03T09:00:00Z",
			"completed_at": "2026-01-03T09:05:00Z"
		}
	}`)

	ev, err := Decode(map[string]string{"gh_event": "check_run", "gh_delivery": "cr-1"}, raw)
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if ev.CheckRun == nil {
		t.Fatalf("expected CheckRun to be populated")
	}
	cr := ev.CheckRun
	if cr.Repository != "org/repo" || cr.HeadSHA != "deadbeef" || cr.CheckName != "ci / test" || cr.Status != "completed" || cr.Conclusion != "success" {
		t.Fatalf("unexpected check run: %+v", cr)
	}
	want := time.Date(2026, 1, 3, 9, 5, 0, 0, time.UTC)
	if !cr.UpdatedAt.Equal(want) {
		t.Fatalf("UpdatedAt = %v, want %v", cr.UpdatedAt, want)
	}
}

func TestDecodeCommitStatus(t *testing.T) {
	raw := []byte(`{
		"repository": {"full_name": "org/repo"},
		"sha": "cafebabe",
		"context": "ci/build",
		"state": "FAILURE",
		"updated_at": "2026-01-03T10:00:00Z"
	}`)

	ev, err := Decode(map[string]string{"gh_event": "status", "gh_delivery": "st-1"}, raw)
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if ev.CommitStatus == nil {
		t.Fatalf("expected CommitStatus to be populated")
	}
	st := ev.CommitStatus
	if st.Repository != "org/repo" || st.HeadSHA != "cafebabe" || st.Context != "ci/build" || st.State != "failure" {
		t.Fatalf("unexpected commit status: %+v", st)
	}
}

func TestDecodeRepository(t *testing.T) {
	raw := []byte(`{
		"action": "archived",
		"repository": {
			"full_name": "org/repo",
			"archived": true,
			"private": false,
			"default_branch": "main",
			"updated_at": "2026-01-04T08:00:00Z"
		}
	}`)

	ev, err := Decode(map[string]string{"gh_event": "repository", "gh_delivery": "repo-1"}, raw)
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if ev.Repository == nil {
		t.Fatalf("expected Repository to be populated")
	}
	r := ev.Repository
	if r.Repository != "org/repo" || r.Action != "archived" || !r.Archived || r.Deleted || r.IsPrivate || r.DefaultBranch != "main" {
		t.Fatalf("unexpected repository event: %+v", r)
	}
}

func TestDecodeCompressionAndFormEncoding(t *testing.T) {
	jsonPayload := `{"repository":{"full_name":"org/repo"},"sha":"1234","context":"lint","state":"success"}`
	formEncoded := []byte(url.Values{"payload": {jsonPayload}}.Encode())

	t.Run("form encoded", func(t *testing.T) {
		ev, err := Decode(map[string]string{"gh_event": "status"}, formEncoded)
		if err != nil {
			t.Fatalf("Decode(form) error = %v", err)
		}
		if ev.CommitStatus.Context != "lint" {
			t.Fatalf("Context = %q, want lint", ev.CommitStatus.Context)
		}
	})

	t.Run("gzip", func(t *testing.T) {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		if _, err := zw.Write([]byte(jsonPayload)); err != nil {
			t.Fatalf("gzip write: %v", err)
		}
		if err := zw.Close(); err != nil {
			t.Fatalf("gzip close: %v", err)
		}
		ev, err := Decode(map[string]string{"gh_event": "status", "compression": "gzip"}, buf.Bytes())
		if err != nil {
			t.Fatalf("Decode(gzip) error = %v", err)
		}
		if ev.CommitStatus.HeadSHA != "1234" {
			t.Fatalf("HeadSHA = %q, want 1234", ev.CommitStatus.HeadSHA)
		}
	})

	t.Run("zstd", func(t *testing.T) {
		enc, err := zstd.NewWriter(nil)
		if err != nil {
			t.Fatalf("zstd writer: %v", err)
		}
		compressed := enc.EncodeAll([]byte(jsonPayload), nil)
		_ = enc.Close()

		ev, err := Decode(map[string]string{"gh_event": "status", "compression": "zstd"}, compressed)
		if err != nil {
			t.Fatalf("Decode(zstd) error = %v", err)
		}
		if ev.CommitStatus.HeadSHA != "1234" {
			t.Fatalf("HeadSHA = %q, want 1234", ev.CommitStatus.HeadSHA)
		}
	})
}

func TestDecodeErrorsAndNoPayloadLeak(t *testing.T) {
	t.Run("unsupported event", func(t *testing.T) {
		_, err := Decode(map[string]string{"gh_event": "push"}, []byte(`{}`))
		if !errors.Is(err, ErrUnsupportedEvent) {
			t.Fatalf("err = %v, want ErrUnsupportedEvent", err)
		}
	})

	t.Run("unsupported compression", func(t *testing.T) {
		_, err := Decode(map[string]string{"gh_event": "status", "compression": "brotli"}, []byte(`{}`))
		if err == nil {
			t.Fatalf("expected error for unsupported compression")
		}
	})

	t.Run("oversized payload", func(t *testing.T) {
		big := make([]byte, MaxPayloadBytes+1)
		_, err := Decode(map[string]string{"gh_event": "status"}, big)
		if err == nil {
			t.Fatalf("expected error for oversized payload")
		}
	})

	t.Run("errors never leak payload content", func(t *testing.T) {
		secret := "SUPER_SECRET_TOKEN_VALUE_12345"
		_, err := Decode(map[string]string{"gh_event": "status"}, []byte("not-json-"+secret))
		if err == nil {
			t.Fatalf("expected error for invalid payload")
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error leaked payload content: %v", err)
		}
	})

	t.Run("invalid repository", func(t *testing.T) {
		_, err := Decode(map[string]string{"gh_event": "status"}, []byte(`{"repository":{"full_name":"noslash"},"sha":"1","context":"c","state":"success"}`))
		if err == nil {
			t.Fatalf("expected error for invalid repository")
		}
	})
}
