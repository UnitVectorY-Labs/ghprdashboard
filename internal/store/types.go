package store

import "time"

// CheckState summarizes CI checks and commit statuses on a pull request's head commit.
type CheckState string

const (
	CheckStatePassing CheckState = "passing"
	CheckStateFailing CheckState = "failing"
	CheckStatePending CheckState = "pending"
	CheckStateNone    CheckState = "none"
)

// ReviewState summarizes the latest review decision on a pull request.
type ReviewState string

const (
	ReviewStateApproved         ReviewState = "approved"
	ReviewStateChangesRequested ReviewState = "changes_requested"
	ReviewStateCommented        ReviewState = "commented"
	ReviewStateNone             ReviewState = "none"
)

// PullRequest represents an open pull request in a dashboard snapshot.
type PullRequest struct {
	Repository       string
	PRNumber         int
	Title            string
	HTMLURL          string
	State            string
	Draft            bool
	IsPrivate        bool
	AuthorLogin      string
	AuthorType       string
	HeadRef          string
	HeadSHA          string
	BaseRef          string
	DefaultBranch    string
	Labels           []string
	Assignees        []string
	MergeableState   string
	CreatedAt        time.Time
	UpdatedAt        time.Time
	CheckState       CheckState
	ChecksPassing    int
	ChecksFailing    int
	ChecksPending    int
	ReviewState      ReviewState
	Approvals        int
	ChangesRequested int
}

// Snapshot is a point-in-time read of all open pull requests.
type Snapshot struct {
	GeneratedAt  time.Time
	PullRequests []PullRequest
}

// BackfillCheck represents a single check run or commit status fetched during backfill.
type BackfillCheck struct {
	Name       string
	Status     string
	Conclusion string
	UpdatedAt  time.Time
}

// BackfillReview represents a single review fetched during backfill.
type BackfillReview struct {
	ReviewerLogin string
	State         string
	SubmittedAt   time.Time
}

// BackfillPR represents a pull request and its associated checks/reviews fetched from GitHub API.
type BackfillPR struct {
	Repository     string
	PRNumber       int
	Title          string
	HTMLURL        string
	Draft          bool
	IsPrivate      bool
	AuthorLogin    string
	AuthorType     string
	HeadRef        string
	HeadSHA        string
	BaseRef        string
	DefaultBranch  string
	Labels         []string
	Assignees      []string
	MergeableState string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	Checks         []BackfillCheck
	Reviews        []BackfillReview
}

// BackfillResult summarizes changes applied during a backfill run.
type BackfillResult struct {
	Upserted int
	Closed   int
}
