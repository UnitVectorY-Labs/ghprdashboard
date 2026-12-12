package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func generateTestRSAKey(t *testing.T) (*rsa.PrivateKey, []byte, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("failed to generate RSA key: %v", err)
	}

	pkcs1PEM := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})

	pkcs8DER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("failed to marshal PKCS#8 key: %v", err)
	}
	pkcs8PEM := pem.EncodeToMemory(&pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: pkcs8DER,
	})

	return key, pkcs1PEM, pkcs8PEM
}

func verifyRS256JWT(t *testing.T, token string, pub *rsa.PublicKey, expectedAppID string, now time.Time) {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("JWT has %d parts, want 3", len(parts))
	}

	headerJSON, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		t.Fatalf("failed to decode JWT header: %v", err)
	}
	var hdr jwtHeader
	if err := json.Unmarshal(headerJSON, &hdr); err != nil {
		t.Fatalf("failed to unmarshal JWT header: %v", err)
	}
	if hdr.Alg != "RS256" || hdr.Typ != "JWT" {
		t.Fatalf("unexpected JWT header: %+v", hdr)
	}

	claimsJSON, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("failed to decode JWT claims: %v", err)
	}
	var claims jwtClaims
	if err := json.Unmarshal(claimsJSON, &claims); err != nil {
		t.Fatalf("failed to unmarshal JWT claims: %v", err)
	}
	if claims.Issuer != expectedAppID {
		t.Fatalf("JWT iss = %q, want %q", claims.Issuer, expectedAppID)
	}
	if wantIAT := now.Add(-60 * time.Second).Unix(); claims.IssuedAt != wantIAT {
		t.Fatalf("JWT iat = %d, want %d", claims.IssuedAt, wantIAT)
	}
	if wantEXP := now.Add(9 * time.Minute).Unix(); claims.ExpiresAt != wantEXP {
		t.Fatalf("JWT exp = %d, want %d", claims.ExpiresAt, wantEXP)
	}

	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatalf("failed to decode JWT signature: %v", err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig); err != nil {
		t.Fatalf("JWT RS256 signature verification failed: %v", err)
	}
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestSignAppJWT_PKCS1AndPKCS8(t *testing.T) {
	key, pkcs1PEM, pkcs8PEM := generateTestRSAKey(t)
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name string
		pem  []byte
	}{
		{name: "PKCS#1 RSA PRIVATE KEY", pem: pkcs1PEM},
		{name: "PKCS#8 PRIVATE KEY", pem: pkcs8PEM},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := parseRSAPrivateKey(tc.pem)
			if err != nil {
				t.Fatalf("parseRSAPrivateKey(%s) failed: %v", tc.name, err)
			}

			tok, err := signAppJWT(424242, parsed, now)
			if err != nil {
				t.Fatalf("signAppJWT failed: %v", err)
			}

			verifyRS256JWT(t, tok, &key.PublicKey, "424242", now)
		})
	}
}

func TestNewClient_Validation(t *testing.T) {
	_, pkcs1PEM, _ := generateTestRSAKey(t)

	if _, err := NewClient(AuthConfig{}, discardLogger()); err == nil {
		t.Fatal("expected error when no auth configured")
	}

	if _, err := NewClient(AuthConfig{AppID: 123}, discardLogger()); err == nil {
		t.Fatal("expected error when InstallationID and PrivateKeyPEM missing")
	}

	badPEM := []byte("not-a-valid-pem-secret-material")
	_, err := NewClient(AuthConfig{
		AppID:          123,
		InstallationID: 456,
		PrivateKeyPEM:  badPEM,
	}, discardLogger())
	if err == nil {
		t.Fatal("expected error for invalid PEM")
	}
	if strings.Contains(err.Error(), "secret-material") {
		t.Fatalf("error message leaked private key content: %v", err)
	}

	if _, err := NewClient(AuthConfig{
		AppID:          123,
		InstallationID: 456,
		PrivateKeyPEM:  pkcs1PEM,
		BaseURL:        "://bad-url",
	}, discardLogger()); err == nil {
		t.Fatal("expected error for invalid BaseURL")
	}
}

func TestGitHubAppTokenExchangeAndCaching(t *testing.T) {
	key, _, pkcs8PEM := generateTestRSAKey(t)
	const appID int64 = 98765
	const installID int64 = 54321

	var (
		mu          sync.Mutex
		currentTime = time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
		tokenCalls  atomic.Int32
	)
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return currentTime
	}
	setTime := func(ts time.Time) {
		mu.Lock()
		defer mu.Unlock()
		currentTime = ts
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != fmt.Sprintf("/app/installations/%d/access_tokens", installID) {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
			t.Errorf("Accept = %q", got)
		}
		if got := r.Header.Get("X-GitHub-Api-Version"); got != githubAPIVersion {
			t.Errorf("X-GitHub-Api-Version = %q", got)
		}
		if got := r.Header.Get("User-Agent"); got != userAgent {
			t.Errorf("User-Agent = %q", got)
		}
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Bearer ") {
			t.Errorf("missing Bearer auth header")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		verifyRS256JWT(t, strings.TrimPrefix(auth, "Bearer "), &key.PublicKey, "98765", nowFn())

		n := tokenCalls.Add(1)
		exp := nowFn().Add(1 * time.Hour)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token":      fmt.Sprintf("ghs_install_token_%d", n),
			"expires_at": exp.Format(time.RFC3339),
		})
	}))
	defer srv.Close()

	client, err := NewClient(AuthConfig{
		AppID:          appID,
		InstallationID: installID,
		PrivateKeyPEM:  pkcs8PEM,
		BaseURL:        srv.URL,
		HTTPClient:     srv.Client(),
	}, discardLogger())
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}
	client.nowFunc = nowFn

	ctx := context.Background()

	// Concurrent initial fetches should exchange only once.
	var wg sync.WaitGroup
	tokens := make([]string, 5)
	errs := make([]error, 5)
	for i := range 5 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			tokens[idx], errs[idx] = client.getToken(ctx)
		}(i)
	}
	wg.Wait()

	for i := range 5 {
		if errs[i] != nil {
			t.Fatalf("getToken[%d] failed: %v", i, errs[i])
		}
		if tokens[i] != "ghs_install_token_1" {
			t.Fatalf("getToken[%d] = %q, want ghs_install_token_1", i, tokens[i])
		}
	}
	if got := tokenCalls.Load(); got != 1 {
		t.Fatalf("token exchange count = %d, want 1", got)
	}

	// Still outside 2-minute refresh window (57m elapsed, 3m remaining): should stay cached.
	setTime(currentTime.Add(57 * time.Minute))
	tok, err := client.getToken(ctx)
	if err != nil {
		t.Fatalf("getToken failed: %v", err)
	}
	if tok != "ghs_install_token_1" || tokenCalls.Load() != 1 {
		t.Fatalf("expected cached token, got %q (calls=%d)", tok, tokenCalls.Load())
	}

	// Within 2-minute refresh window (58m30s elapsed, 1m30s remaining): should refresh.
	setTime(currentTime.Add(90 * time.Second))
	tok, err = client.getToken(ctx)
	if err != nil {
		t.Fatalf("getToken refresh failed: %v", err)
	}
	if tok != "ghs_install_token_2" || tokenCalls.Load() != 2 {
		t.Fatalf("expected refreshed token ghs_install_token_2, got %q (calls=%d)", tok, tokenCalls.Load())
	}
}

func TestBackfillOrganization(t *testing.T) {
	const testToken = "ghp_test_static_token_do_not_leak"
	t1 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 5, 2, 12, 30, 0, 0, time.UTC)
	t3 := time.Date(2026, 5, 2, 13, 0, 0, 0, time.UTC)

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Verify standard headers on every request.
		if got := r.Header.Get("Accept"); got != "application/vnd.github+json" {
			t.Errorf("Accept = %q", got)
		}
		if got := r.Header.Get("X-GitHub-Api-Version"); got != githubAPIVersion {
			t.Errorf("X-GitHub-Api-Version = %q", got)
		}
		if got := r.Header.Get("User-Agent"); got != userAgent {
			t.Errorf("User-Agent = %q", got)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+testToken {
			t.Errorf("Authorization header mismatch")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/orgs/acme/repos":
			if got := r.URL.Query().Get("type"); got != "all" {
				t.Errorf("repos query type = %q, want all", got)
			}
			if got := r.URL.Query().Get("per_page"); got != "100" {
				t.Errorf("repos query per_page = %q, want 100", got)
			}
			page := r.URL.Query().Get("page")
			if page == "" || page == "1" {
				w.Header().Set("Link", fmt.Sprintf(`<%s/orgs/acme/repos?type=all&per_page=100&page=2>; rel="next", <%s/orgs/acme/repos?type=all&per_page=100&page=2>; rel="last"`, srvURL, srvURL))
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{
						"full_name":      "acme/zeta-private",
						"name":           "zeta-private",
						"private":        true,
						"archived":       false,
						"default_branch": "main",
						"owner":          map[string]any{"login": "acme"},
					},
					{
						"full_name":      "acme/archived-repo",
						"name":           "archived-repo",
						"private":        false,
						"archived":       true,
						"default_branch": "main",
						"owner":          map[string]any{"login": "acme"},
					},
				})
				return
			}
			if page == "2" {
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{
						"full_name":      "acme/alpha-public",
						"name":           "alpha-public",
						"private":        false,
						"archived":       false,
						"default_branch": "trunk",
						"owner":          map[string]any{"login": "acme"},
					},
					{
						"full_name":      "acme/empty-repo",
						"name":           "empty-repo",
						"private":        false,
						"archived":       false,
						"default_branch": "main",
						"owner":          map[string]any{"login": "acme"},
					},
				})
				return
			}

		case "/repos/acme/archived-repo/pulls":
			t.Errorf("archived repo should not have pulls fetched")
			http.Error(w, "should not be called", http.StatusInternalServerError)
			return

		case "/repos/acme/empty-repo/pulls":
			_ = json.NewEncoder(w).Encode([]any{})
			return

		case "/repos/acme/zeta-private/pulls":
			if got := r.URL.Query().Get("state"); got != "open" {
				t.Errorf("pulls query state = %q, want open", got)
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"number":          12,
					"title":           "Private feature",
					"html_url":        "https://github.com/acme/zeta-private/pull/12",
					"draft":           true,
					"mergeable_state": "CLEAN",
					"user":            map[string]any{"login": "alice", "type": "User"},
					"head":            map[string]any{"ref": "feat/private", "sha": "sha-priv-12"},
					"base":            map[string]any{"ref": "main"},
					"labels":          []map[string]any{{"name": "backend"}, {"name": " "}},
					"assignees":       []map[string]any{{"login": " alice "}, {"login": "bob"}, {"login": "ALICE"}, {"login": " "}},
					"created_at":      t1.Format(time.RFC3339),
					"updated_at":      t2.Format(time.RFC3339),
				},
			})
			return

		case "/repos/acme/alpha-public/pulls":
			page := r.URL.Query().Get("page")
			if page == "" || page == "1" {
				w.Header().Set("Link", fmt.Sprintf(`<%s/repos/acme/alpha-public/pulls?state=open&per_page=100&page=2>; rel="next"`, srvURL))
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{
						"number":          7,
						"title":           "Second PR returned first",
						"html_url":        "javascript:alert(1)", // should be sanitized to ""
						"draft":           false,
						"mergeable_state": "dirty",
						"user":            map[string]any{"login": "dependabot[bot]", "type": "Bot"},
						"head":            map[string]any{"ref": "deps/go", "sha": "sha-pub-7"},
						"base":            map[string]any{"ref": "trunk"},
						"labels":          []map[string]any{{"name": "dependencies"}},
						"created_at":      t1.Format(time.RFC3339),
						"updated_at":      t2.Format(time.RFC3339),
					},
				})
				return
			}
			if page == "2" {
				_ = json.NewEncoder(w).Encode([]map[string]any{
					{
						"number":          3,
						"title":           "First PR returned second",
						"html_url":        "https://github.com/acme/alpha-public/pull/3",
						"draft":           false,
						"mergeable_state": "clean",
						"user":            map[string]any{"login": "bob", "type": "User"},
						"head":            map[string]any{"ref": "fix/bug", "sha": "sha-pub-3"},
						"base":            map[string]any{"ref": "trunk"},
						"labels":          []map[string]any{},
						"created_at":      t1.Format(time.RFC3339),
						"updated_at":      t2.Format(time.RFC3339),
					},
				})
				return
			}

		case "/repos/acme/zeta-private/commits/sha-priv-12/check-runs":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"total_count": 1,
				"check_runs": []map[string]any{
					{
						"name":         "unit-tests",
						"status":       "COMPLETED",
						"conclusion":   "SUCCESS",
						"started_at":   t2.Format(time.RFC3339),
						"completed_at": t3.Format(time.RFC3339),
					},
				},
			})
			return

		case "/repos/acme/zeta-private/commits/sha-priv-12/status":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"statuses": []map[string]any{
					{
						"context":    "ci/legacy",
						"state":      "failure",
						"created_at": t2.Format(time.RFC3339),
						"updated_at": t3.Format(time.RFC3339),
					},
					{
						"context":    "ci/pending-job",
						"state":      "pending",
						"created_at": t2.Format(time.RFC3339),
					},
				},
			})
			return

		case "/repos/acme/zeta-private/pulls/12/reviews":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"state":        "APPROVED",
					"submitted_at": t2.Format(time.RFC3339),
					"user":         map[string]any{"login": "carol"},
				},
				{
					"state":        "CHANGES_REQUESTED",
					"submitted_at": t3.Format(time.RFC3339),
					"user":         map[string]any{"login": "dave"},
				},
				{
					"state":        "COMMENTED",
					"submitted_at": t3.Format(time.RFC3339),
					"user":         map[string]any{"login": "eve"},
				},
				{
					"state":        "DISMISSED",
					"submitted_at": t3.Format(time.RFC3339),
					"user":         map[string]any{"login": "frank"},
				},
			})
			return

		case "/repos/acme/alpha-public/commits/sha-pub-7/check-runs",
			"/repos/acme/alpha-public/commits/sha-pub-3/check-runs":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 0, "check_runs": []any{}})
			return

		case "/repos/acme/alpha-public/commits/sha-pub-7/status",
			"/repos/acme/alpha-public/commits/sha-pub-3/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"statuses": []any{}})
			return

		case "/repos/acme/alpha-public/pulls/7/reviews",
			"/repos/acme/alpha-public/pulls/3/reviews":
			_ = json.NewEncoder(w).Encode([]any{})
			return
		}

		t.Errorf("unexpected path: %s", r.URL.Path)
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()
	srvURL = srv.URL

	client, err := NewClient(AuthConfig{
		Token:      testToken,
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	}, discardLogger())
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}

	repos, prs, err := client.BackfillOrganization(context.Background(), "acme")
	if err != nil {
		t.Fatalf("BackfillOrganization failed: %v", err)
	}

	// Verify deterministic sorted non-archived repos.
	wantRepos := []string{"acme/alpha-public", "acme/empty-repo", "acme/zeta-private"}
	if len(repos) != len(wantRepos) {
		t.Fatalf("repos = %v, want %v", repos, wantRepos)
	}
	for i := range wantRepos {
		if repos[i] != wantRepos[i] {
			t.Fatalf("repos[%d] = %q, want %q", i, repos[i], wantRepos[i])
		}
	}

	// Verify deterministic sorted PRs: alpha-public#3, alpha-public#7, zeta-private#12.
	if len(prs) != 3 {
		t.Fatalf("got %d PRs, want 3", len(prs))
	}

	if prs[0].Repository != "acme/alpha-public" || prs[0].PRNumber != 3 {
		t.Fatalf("prs[0] = %s#%d, want acme/alpha-public#3", prs[0].Repository, prs[0].PRNumber)
	}
	if prs[0].IsPrivate || prs[0].DefaultBranch != "trunk" || prs[0].HTMLURL != "https://github.com/acme/alpha-public/pull/3" {
		t.Fatalf("unexpected prs[0] fields: %+v", prs[0])
	}

	if prs[1].Repository != "acme/alpha-public" || prs[1].PRNumber != 7 {
		t.Fatalf("prs[1] = %s#%d, want acme/alpha-public#7", prs[1].Repository, prs[1].PRNumber)
	}
	if prs[1].HTMLURL != "" {
		t.Fatalf("expected unsafe HTMLURL to be sanitized to empty string, got %q", prs[1].HTMLURL)
	}
	if prs[1].AuthorLogin != "dependabot[bot]" || prs[1].AuthorType != "Bot" {
		t.Fatalf("unexpected author on prs[1]: %q (%q)", prs[1].AuthorLogin, prs[1].AuthorType)
	}

	pr12 := prs[2]
	if pr12.Repository != "acme/zeta-private" || pr12.PRNumber != 12 {
		t.Fatalf("prs[2] = %s#%d, want acme/zeta-private#12", pr12.Repository, pr12.PRNumber)
	}
	if !pr12.IsPrivate || !pr12.Draft || pr12.MergeableState != "clean" {
		t.Fatalf("unexpected prs[2] metadata: %+v", pr12)
	}
	if len(pr12.Labels) != 1 || pr12.Labels[0] != "backend" {
		t.Fatalf("unexpected labels: %v", pr12.Labels)
	}
	if len(pr12.Assignees) != 2 || pr12.Assignees[0] != "alice" || pr12.Assignees[1] != "bob" {
		t.Fatalf("unexpected assignees: %v", pr12.Assignees)
	}

	// Verify check runs + commit statuses.
	if len(pr12.Checks) != 3 {
		t.Fatalf("got %d checks, want 3: %+v", len(pr12.Checks), pr12.Checks)
	}
	if pr12.Checks[0].Name != "unit-tests" || pr12.Checks[0].Status != "completed" || pr12.Checks[0].Conclusion != "success" {
		t.Fatalf("unexpected check run: %+v", pr12.Checks[0])
	}
	if pr12.Checks[1].Name != "status:ci/legacy" || pr12.Checks[1].Status != "completed" || pr12.Checks[1].Conclusion != "failure" {
		t.Fatalf("unexpected legacy commit status: %+v", pr12.Checks[1])
	}
	if pr12.Checks[2].Name != "status:ci/pending-job" || pr12.Checks[2].Status != "in_progress" || pr12.Checks[2].Conclusion != "" {
		t.Fatalf("unexpected pending commit status: %+v", pr12.Checks[2])
	}

	// Verify reviews lowercased.
	wantStates := []string{"approved", "changes_requested", "commented", "dismissed"}
	if len(pr12.Reviews) != len(wantStates) {
		t.Fatalf("got %d reviews, want %d", len(pr12.Reviews), len(wantStates))
	}
	for i, want := range wantStates {
		if pr12.Reviews[i].State != want {
			t.Fatalf("review[%d].State = %q, want %q", i, pr12.Reviews[i].State, want)
		}
	}
}

func TestRateLimitHandling(t *testing.T) {
	const secretToken = "ghp_super_secret_token_value"

	tests := []struct {
		name    string
		status  int
		headers map[string]string
		body    string
	}{
		{
			name:   "HTTP 429 with Retry-After",
			status: http.StatusTooManyRequests,
			headers: map[string]string{
				"Retry-After": "60",
			},
			body: `{"message":"You have exceeded a secondary rate limit."}`,
		},
		{
			name:   "HTTP 403 with X-RateLimit-Remaining 0",
			status: http.StatusForbidden,
			headers: map[string]string{
				"X-RateLimit-Remaining": "0",
				"X-RateLimit-Reset":     "1700000000",
			},
			body: `{"message":"API rate limit exceeded"}`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			client, err := NewClient(AuthConfig{
				Token:      secretToken,
				BaseURL:    srv.URL,
				HTTPClient: srv.Client(),
			}, discardLogger())
			if err != nil {
				t.Fatalf("NewClient failed: %v", err)
			}

			_, _, err = client.BackfillOrganization(context.Background(), "acme")
			if err == nil {
				t.Fatal("expected rate limit error")
			}
			if !errors.Is(err, ErrRateLimited) {
				t.Fatalf("expected ErrRateLimited, got: %v", err)
			}
			if strings.Contains(err.Error(), secretToken) {
				t.Fatalf("error leaked secret token: %v", err)
			}
		})
	}
}

func TestBackfillOrganization_ContextCancellation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "should not be reached", http.StatusInternalServerError)
	}))
	defer srv.Close()

	client, err := NewClient(AuthConfig{
		Token:      "ghp_test",
		BaseURL:    srv.URL,
		HTTPClient: srv.Client(),
	}, discardLogger())
	if err != nil {
		t.Fatalf("NewClient failed: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, _, err = client.BackfillOrganization(ctx, "acme")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got: %v", err)
	}
}

func TestParseNextLink(t *testing.T) {
	header := `<https://api.github.com/orgs/acme/repos?page=2>; rel="next", <https://api.github.com/orgs/acme/repos?page=5>; rel="last"`
	if got := parseNextLink(header); got != "https://api.github.com/orgs/acme/repos?page=2" {
		t.Fatalf("parseNextLink = %q", got)
	}

	lastOnly := `<https://api.github.com/orgs/acme/repos?page=1>; rel="prev", <https://api.github.com/orgs/acme/repos?page=1>; rel="first"`
	if got := parseNextLink(lastOnly); got != "" {
		t.Fatalf("parseNextLink(lastOnly) = %q, want empty", got)
	}
}
