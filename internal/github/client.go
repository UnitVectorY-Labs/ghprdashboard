// Package github provides a minimal, standard-library-only GitHub REST API client
// for read-only organization backfill using GitHub App or static token authentication.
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
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/UnitVectorY-Labs/ghprdashboard/internal/events"
	"github.com/UnitVectorY-Labs/ghprdashboard/internal/store"
)

const (
	defaultBaseURL       = "https://api.github.com"
	defaultHTTPTimeout   = 30 * time.Second
	defaultWorkerCount   = 5
	tokenRefreshBuffer   = 2 * time.Minute
	maxResponseBodyBytes = 10 << 20 // 10 MiB
	githubAPIVersion     = "2022-11-28"
	userAgent            = "ghprdashboard"
)

// ErrRateLimited is returned when the GitHub API responds with a rate limit error (HTTP 403 or 429).
var ErrRateLimited = errors.New("github api rate limit exceeded")

// AuthConfig configures authentication and endpoint settings for Client.
type AuthConfig struct {
	// GitHub App authentication (read-only).
	AppID          int64
	InstallationID int64
	PrivateKeyPEM  []byte

	// Static token fallback (e.g. GITHUB_TOKEN) for local development or testing.
	Token string

	// Optional overrides (primarily for testing).
	BaseURL    string
	HTTPClient *http.Client
}

// Client is a read-only GitHub REST API client.
type Client struct {
	baseURL        *url.URL
	httpClient     *http.Client
	logger         *slog.Logger
	appID          int64
	installationID int64
	privateKey     *rsa.PrivateKey
	staticToken    string
	workerCount    int
	nowFunc        func() time.Time

	tokenMu        sync.Mutex
	cachedToken    string
	tokenExpiresAt time.Time
}

// NewClient creates a new GitHub API client from cfg.
// Either GitHub App credentials (AppID, InstallationID, PrivateKeyPEM) or a static Token must be provided.
func NewClient(cfg AuthConfig, logger *slog.Logger) (*Client, error) {
	if logger == nil {
		logger = slog.Default()
	}

	rawBase := strings.TrimSpace(cfg.BaseURL)
	if rawBase == "" {
		rawBase = defaultBaseURL
	}
	rawBase = strings.TrimRight(rawBase, "/")
	parsedBase, err := url.Parse(rawBase)
	if err != nil || (parsedBase.Scheme != "http" && parsedBase.Scheme != "https") || parsedBase.Host == "" {
		return nil, errors.New("invalid github api base url")
	}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultHTTPTimeout}
	}

	c := &Client{
		baseURL:     parsedBase,
		httpClient:  httpClient,
		logger:      logger,
		workerCount: defaultWorkerCount,
		nowFunc:     time.Now,
	}

	hasAppFields := cfg.AppID != 0 || cfg.InstallationID != 0 || len(cfg.PrivateKeyPEM) > 0
	if hasAppFields {
		if cfg.AppID <= 0 {
			return nil, errors.New("github app auth requires positive AppID")
		}
		if cfg.InstallationID <= 0 {
			return nil, errors.New("github app auth requires positive InstallationID")
		}
		if len(cfg.PrivateKeyPEM) == 0 {
			return nil, errors.New("github app auth requires PrivateKeyPEM")
		}
		key, err := parseRSAPrivateKey(cfg.PrivateKeyPEM)
		if err != nil {
			return nil, err
		}
		c.appID = cfg.AppID
		c.installationID = cfg.InstallationID
		c.privateKey = key
	} else if tok := strings.TrimSpace(cfg.Token); tok != "" {
		c.staticToken = tok
	} else {
		return nil, errors.New("github auth requires either GitHub App credentials or static token")
	}

	return c, nil
}

// parseRSAPrivateKey parses a PEM-encoded PKCS#1 (RSA PRIVATE KEY) or PKCS#8 (PRIVATE KEY) RSA private key.
// Error messages never include key material.
func parseRSAPrivateKey(pemBytes []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("invalid github app private key: failed to decode PEM block")
	}

	switch block.Type {
	case "RSA PRIVATE KEY":
		key, err := x509.ParsePKCS1PrivateKey(block.Bytes)
		if err != nil {
			return nil, errors.New("invalid github app private key: failed to parse PKCS#1 RSA key")
		}
		return key, nil
	case "PRIVATE KEY":
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err != nil {
			return nil, errors.New("invalid github app private key: failed to parse PKCS#8 key")
		}
		rsaKey, ok := parsed.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("invalid github app private key: PKCS#8 key is not RSA")
		}
		return rsaKey, nil
	default:
		return nil, fmt.Errorf("invalid github app private key: unsupported PEM block type %q", block.Type)
	}
}

type jwtHeader struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

type jwtClaims struct {
	IssuedAt  int64  `json:"iat"`
	ExpiresAt int64  `json:"exp"`
	Issuer    string `json:"iss"`
}

// signAppJWT constructs and signs an RS256 JWT for GitHub App authentication.
func signAppJWT(appID int64, key *rsa.PrivateKey, now time.Time) (string, error) {
	if key == nil {
		return "", errors.New("missing RSA private key")
	}

	headerBytes, err := json.Marshal(jwtHeader{Alg: "RS256", Typ: "JWT"})
	if err != nil {
		return "", errors.New("failed to encode JWT header")
	}

	claims := jwtClaims{
		IssuedAt:  now.Add(-60 * time.Second).Unix(),
		ExpiresAt: now.Add(9 * time.Minute).Unix(),
		Issuer:    strconv.FormatInt(appID, 10),
	}
	claimsBytes, err := json.Marshal(claims)
	if err != nil {
		return "", errors.New("failed to encode JWT claims")
	}

	signingInput := base64.RawURLEncoding.EncodeToString(headerBytes) + "." +
		base64.RawURLEncoding.EncodeToString(claimsBytes)

	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", errors.New("failed to sign GitHub App JWT")
	}

	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// getToken returns a valid bearer token, using the static token or exchanging/caching a GitHub App installation token.
func (c *Client) getToken(ctx context.Context) (string, error) {
	if c.privateKey == nil {
		return c.staticToken, nil
	}

	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()

	now := c.nowFunc().UTC()
	if c.cachedToken != "" && now.Add(tokenRefreshBuffer).Before(c.tokenExpiresAt) {
		return c.cachedToken, nil
	}

	token, expiresAt, err := c.exchangeInstallationToken(ctx, now)
	if err != nil {
		return "", err
	}

	c.cachedToken = token
	c.tokenExpiresAt = expiresAt
	return token, nil
}

func (c *Client) exchangeInstallationToken(ctx context.Context, now time.Time) (string, time.Time, error) {
	jwtToken, err := signAppJWT(c.appID, c.privateKey, now)
	if err != nil {
		return "", time.Time{}, err
	}

	endpoint := fmt.Sprintf("%s/app/installations/%d/access_tokens", c.baseURL.String(), c.installationID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return "", time.Time{}, errors.New("failed to create installation token request")
	}
	c.setCommonHeaders(req, jwtToken)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("github installation token exchange failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("failed to read installation token response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", time.Time{}, classifyHTTPError(resp, body, "installation token exchange")
	}

	var parsed struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", time.Time{}, errors.New("failed to decode installation token response")
	}
	if parsed.Token == "" {
		return "", time.Time{}, errors.New("github installation token response missing token")
	}
	expiresAt := parsed.ExpiresAt
	if expiresAt.IsZero() {
		expiresAt = now.Add(55 * time.Minute)
	}

	return parsed.Token, expiresAt, nil
}

func (c *Client) setCommonHeaders(req *http.Request, bearerToken string) {
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", githubAPIVersion)
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Authorization", "Bearer "+bearerToken)
}

func (c *Client) doGet(ctx context.Context, rawURL string, out any) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	token, err := c.getToken(ctx)
	if err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", fmt.Errorf("failed to construct github api request: %w", err)
	}
	c.setCommonHeaders(req, token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("github api request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes))
	if err != nil {
		return "", fmt.Errorf("failed to read github api response: %w", err)
	}

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", classifyHTTPError(resp, body, "api request")
	}

	if err := json.Unmarshal(body, out); err != nil {
		return "", fmt.Errorf("failed to decode github api response: %w", err)
	}

	nextRaw := parseNextLink(resp.Header.Get("Link"))
	if nextRaw == "" {
		return "", nil
	}
	nextURL, err := c.resolveSameOrigin(nextRaw)
	if err != nil {
		return "", err
	}
	return nextURL, nil
}

func (c *Client) resolveSameOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", errors.New("invalid pagination Link URL")
	}
	resolved := c.baseURL.ResolveReference(u)
	if resolved.Scheme != c.baseURL.Scheme || resolved.Host != c.baseURL.Host {
		return "", errors.New("pagination Link URL points to unexpected host")
	}
	return resolved.String(), nil
}

// parseNextLink extracts the URL for rel="next" from an HTTP Link header.
func parseNextLink(linkHeader string) string {
	if linkHeader == "" {
		return ""
	}
	for _, part := range strings.Split(linkHeader, ",") {
		segments := strings.Split(strings.TrimSpace(part), ";")
		if len(segments) < 2 {
			continue
		}
		link := strings.TrimSpace(segments[0])
		if !strings.HasPrefix(link, "<") || !strings.HasSuffix(link, ">") {
			continue
		}
		for _, param := range segments[1:] {
			p := strings.TrimSpace(param)
			if p == `rel="next"` || p == "rel=next" {
				return strings.TrimSpace(link[1 : len(link)-1])
			}
		}
	}
	return ""
}

func classifyHTTPError(resp *http.Response, body []byte, op string) error {
	var apiErr struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &apiErr)

	msgLower := strings.ToLower(apiErr.Message)
	isRateLimit := resp.StatusCode == http.StatusTooManyRequests ||
		(resp.StatusCode == http.StatusForbidden &&
			(resp.Header.Get("X-RateLimit-Remaining") == "0" ||
				resp.Header.Get("Retry-After") != "" ||
				strings.Contains(msgLower, "rate limit")))

	if isRateLimit {
		var details []string
		if ra := strings.TrimSpace(resp.Header.Get("Retry-After")); ra != "" {
			details = append(details, "retry_after="+ra)
		}
		if reset := strings.TrimSpace(resp.Header.Get("X-RateLimit-Reset")); reset != "" {
			details = append(details, "reset="+reset)
		}
		if len(details) > 0 {
			return fmt.Errorf("%w: %s returned status %d (%s)", ErrRateLimited, op, resp.StatusCode, strings.Join(details, ", "))
		}
		return fmt.Errorf("%w: %s returned status %d", ErrRateLimited, op, resp.StatusCode)
	}

	return fmt.Errorf("github %s failed with status %d", op, resp.StatusCode)
}

type apiRepo struct {
	FullName      string `json:"full_name"`
	Name          string `json:"name"`
	Private       bool   `json:"private"`
	Archived      bool   `json:"archived"`
	DefaultBranch string `json:"default_branch"`
	Owner         struct {
		Login string `json:"login"`
	} `json:"owner"`
}

type apiPullRequest struct {
	Number         int    `json:"number"`
	Title          string `json:"title"`
	HTMLURL        string `json:"html_url"`
	Draft          bool   `json:"draft"`
	MergeableState string `json:"mergeable_state"`
	User           struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
	Head struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Assignees []struct {
		Login string `json:"login"`
	} `json:"assignees"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type apiCheckRunsResponse struct {
	TotalCount int `json:"total_count"`
	CheckRuns  []struct {
		Name        string     `json:"name"`
		Status      string     `json:"status"`
		Conclusion  string     `json:"conclusion"`
		StartedAt   *time.Time `json:"started_at"`
		CompletedAt *time.Time `json:"completed_at"`
	} `json:"check_runs"`
}

type apiCombinedStatusResponse struct {
	Statuses []struct {
		Context   string    `json:"context"`
		State     string    `json:"state"`
		CreatedAt time.Time `json:"created_at"`
		UpdatedAt time.Time `json:"updated_at"`
	} `json:"statuses"`
}

type apiReview struct {
	State       string    `json:"state"`
	SubmittedAt time.Time `json:"submitted_at"`
	User        struct {
		Login string `json:"login"`
	} `json:"user"`
}

// BackfillOrganization lists all non-archived repositories (public and private) in org
// and fetches all open pull requests along with their check runs, commit statuses, and reviews.
// Returned repository full names and pull requests are sorted deterministically.
func (c *Client) BackfillOrganization(ctx context.Context, org string) ([]string, []store.BackfillPR, error) {
	org = strings.TrimSpace(org)
	if org == "" {
		return nil, nil, errors.New("organization name is required")
	}

	repos, err := c.listOrgRepos(ctx, org)
	if err != nil {
		return nil, nil, err
	}

	activeRepos := make([]apiRepo, 0, len(repos))
	repoFullNames := make([]string, 0, len(repos))
	for _, r := range repos {
		if r.Archived {
			continue
		}
		if r.FullName == "" {
			continue
		}
		activeRepos = append(activeRepos, r)
		repoFullNames = append(repoFullNames, r.FullName)
	}
	sort.Strings(repoFullNames)

	if len(activeRepos) == 0 {
		return repoFullNames, []store.BackfillPR{}, nil
	}

	workerCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobs := make(chan apiRepo, len(activeRepos))
	for _, r := range activeRepos {
		jobs <- r
	}
	close(jobs)

	workers := c.workerCount
	if workers <= 0 {
		workers = defaultWorkerCount
	}
	if workers > len(activeRepos) {
		workers = len(activeRepos)
	}

	var (
		mu       sync.Mutex
		allPRs   = make([]store.BackfillPR, 0)
		firstErr error
		errOnce  sync.Once
		wg       sync.WaitGroup
	)

	recordErr := func(err error) {
		errOnce.Do(func() {
			firstErr = err
			cancel()
		})
	}

	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for repo := range jobs {
				if workerCtx.Err() != nil {
					return
				}
				prs, err := c.fetchRepoOpenPRs(workerCtx, repo)
				if err != nil {
					recordErr(err)
					return
				}
				if len(prs) > 0 {
					mu.Lock()
					allPRs = append(allPRs, prs...)
					mu.Unlock()
				}
			}
		}()
	}

	wg.Wait()

	if firstErr != nil {
		return nil, nil, firstErr
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}

	sort.Slice(allPRs, func(i, j int) bool {
		if allPRs[i].Repository != allPRs[j].Repository {
			return allPRs[i].Repository < allPRs[j].Repository
		}
		return allPRs[i].PRNumber < allPRs[j].PRNumber
	})

	return repoFullNames, allPRs, nil
}

func (c *Client) listOrgRepos(ctx context.Context, org string) ([]apiRepo, error) {
	nextURL := fmt.Sprintf("%s/orgs/%s/repos?type=all&per_page=100", c.baseURL.String(), url.PathEscape(org))
	var repos []apiRepo
	for nextURL != "" {
		var page []apiRepo
		next, err := c.doGet(ctx, nextURL, &page)
		if err != nil {
			return nil, fmt.Errorf("list repos for org %s: %w", org, err)
		}
		repos = append(repos, page...)
		nextURL = next
	}
	return repos, nil
}

func (c *Client) fetchRepoOpenPRs(ctx context.Context, repo apiRepo) ([]store.BackfillPR, error) {
	owner, name := splitOwnerRepo(repo)
	if owner == "" || name == "" {
		return nil, fmt.Errorf("invalid repository name %q", repo.FullName)
	}

	nextURL := fmt.Sprintf("%s/repos/%s/%s/pulls?state=open&per_page=100",
		c.baseURL.String(), url.PathEscape(owner), url.PathEscape(name))

	var rawPRs []apiPullRequest
	for nextURL != "" {
		var page []apiPullRequest
		next, err := c.doGet(ctx, nextURL, &page)
		if err != nil {
			return nil, fmt.Errorf("list open pulls for %s: %w", repo.FullName, err)
		}
		rawPRs = append(rawPRs, page...)
		nextURL = next
	}

	result := make([]store.BackfillPR, 0, len(rawPRs))
	for _, pr := range rawPRs {
		labels := make([]string, 0, len(pr.Labels))
		for _, lbl := range pr.Labels {
			if n := strings.TrimSpace(lbl.Name); n != "" {
				labels = append(labels, n)
			}
		}

		assignees := make([]string, 0, len(pr.Assignees))
		seenAssignees := make(map[string]struct{}, len(pr.Assignees))
		for _, a := range pr.Assignees {
			login := strings.TrimSpace(a.Login)
			if login == "" {
				continue
			}
			key := strings.ToLower(login)
			if _, exists := seenAssignees[key]; exists {
				continue
			}
			seenAssignees[key] = struct{}{}
			assignees = append(assignees, login)
		}

		var checks []store.BackfillCheck
		if pr.Head.SHA != "" {
			checkRuns, err := c.fetchCheckRuns(ctx, owner, name, pr.Head.SHA, pr.UpdatedAt)
			if err != nil {
				return nil, fmt.Errorf("fetch check runs for %s#%d: %w", repo.FullName, pr.Number, err)
			}
			checks = append(checks, checkRuns...)

			statuses, err := c.fetchCommitStatuses(ctx, owner, name, pr.Head.SHA, pr.UpdatedAt)
			if err != nil {
				return nil, fmt.Errorf("fetch commit status for %s#%d: %w", repo.FullName, pr.Number, err)
			}
			checks = append(checks, statuses...)
		}

		reviews, err := c.fetchReviews(ctx, owner, name, pr.Number)
		if err != nil {
			return nil, fmt.Errorf("fetch reviews for %s#%d: %w", repo.FullName, pr.Number, err)
		}

		result = append(result, store.BackfillPR{
			Repository:     repo.FullName,
			PRNumber:       pr.Number,
			Title:          pr.Title,
			HTMLURL:        events.SafeGitHubURL(pr.HTMLURL),
			Draft:          pr.Draft,
			IsPrivate:      repo.Private,
			AuthorLogin:    pr.User.Login,
			AuthorType:     pr.User.Type,
			HeadRef:        pr.Head.Ref,
			HeadSHA:        pr.Head.SHA,
			BaseRef:        pr.Base.Ref,
			DefaultBranch:  repo.DefaultBranch,
			Labels:         labels,
			Assignees:      assignees,
			MergeableState: strings.ToLower(strings.TrimSpace(pr.MergeableState)),
			CreatedAt:      pr.CreatedAt,
			UpdatedAt:      pr.UpdatedAt,
			Checks:         checks,
			Reviews:        reviews,
		})
	}

	return result, nil
}

func (c *Client) fetchCheckRuns(ctx context.Context, owner, repo, sha string, fallbackTime time.Time) ([]store.BackfillCheck, error) {
	nextURL := fmt.Sprintf("%s/repos/%s/%s/commits/%s/check-runs?per_page=100",
		c.baseURL.String(), url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(sha))

	var checks []store.BackfillCheck
	for nextURL != "" {
		var page apiCheckRunsResponse
		next, err := c.doGet(ctx, nextURL, &page)
		if err != nil {
			return nil, err
		}
		for _, cr := range page.CheckRuns {
			if cr.Name == "" {
				continue
			}
			updatedAt := fallbackTime
			if cr.CompletedAt != nil && !cr.CompletedAt.IsZero() {
				updatedAt = *cr.CompletedAt
			} else if cr.StartedAt != nil && !cr.StartedAt.IsZero() {
				updatedAt = *cr.StartedAt
			}
			checks = append(checks, store.BackfillCheck{
				Name:       cr.Name,
				Status:     strings.ToLower(strings.TrimSpace(cr.Status)),
				Conclusion: strings.ToLower(strings.TrimSpace(cr.Conclusion)),
				UpdatedAt:  updatedAt,
			})
		}
		nextURL = next
	}
	return checks, nil
}

func (c *Client) fetchCommitStatuses(ctx context.Context, owner, repo, sha string, fallbackTime time.Time) ([]store.BackfillCheck, error) {
	nextURL := fmt.Sprintf("%s/repos/%s/%s/commits/%s/status",
		c.baseURL.String(), url.PathEscape(owner), url.PathEscape(repo), url.PathEscape(sha))

	var checks []store.BackfillCheck
	for nextURL != "" {
		var page apiCombinedStatusResponse
		next, err := c.doGet(ctx, nextURL, &page)
		if err != nil {
			return nil, err
		}
		for _, st := range page.Statuses {
			if st.Context == "" {
				continue
			}
			status, conclusion := mapCommitStatus(st.State)
			updatedAt := st.UpdatedAt
			if updatedAt.IsZero() {
				updatedAt = st.CreatedAt
			}
			if updatedAt.IsZero() {
				updatedAt = fallbackTime
			}
			checks = append(checks, store.BackfillCheck{
				Name:       "status:" + st.Context,
				Status:     status,
				Conclusion: conclusion,
				UpdatedAt:  updatedAt,
			})
		}
		nextURL = next
	}
	return checks, nil
}

func mapCommitStatus(state string) (status, conclusion string) {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "success":
		return "completed", "success"
	case "failure", "error":
		return "completed", "failure"
	case "pending":
		return "in_progress", ""
	default:
		return strings.ToLower(strings.TrimSpace(state)), ""
	}
}

func (c *Client) fetchReviews(ctx context.Context, owner, repo string, prNumber int) ([]store.BackfillReview, error) {
	nextURL := fmt.Sprintf("%s/repos/%s/%s/pulls/%d/reviews?per_page=100",
		c.baseURL.String(), url.PathEscape(owner), url.PathEscape(repo), prNumber)

	var reviews []store.BackfillReview
	for nextURL != "" {
		var page []apiReview
		next, err := c.doGet(ctx, nextURL, &page)
		if err != nil {
			return nil, err
		}
		for _, r := range page {
			state := strings.ToLower(strings.TrimSpace(r.State))
			if state == "" {
				continue
			}
			reviews = append(reviews, store.BackfillReview{
				ReviewerLogin: r.User.Login,
				State:         state,
				SubmittedAt:   r.SubmittedAt,
			})
		}
		nextURL = next
	}
	return reviews, nil
}

func splitOwnerRepo(repo apiRepo) (string, string) {
	if repo.Owner.Login != "" && repo.Name != "" {
		return repo.Owner.Login, repo.Name
	}
	parts := strings.SplitN(repo.FullName, "/", 2)
	if len(parts) != 2 {
		return "", ""
	}
	return parts[0], parts[1]
}
