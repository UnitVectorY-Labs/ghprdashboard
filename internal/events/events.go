// Package events decodes the bounded GitHub webhook contract published by ghook2pubsub.
package events

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"
)

// MaxPayloadBytes bounds both compressed input and decompressed webhook payloads.
const MaxPayloadBytes = 25 << 20

// ErrUnsupportedEvent is returned when gh_event is not handled by this dashboard.
var ErrUnsupportedEvent = errors.New("unsupported github event")

// Event is the decoded representation of a supported GitHub webhook delivery.
type Event struct {
	DeliveryID   string
	EventType    string
	Action       string
	ReceivedAt   time.Time
	PullRequest  *PullRequestEvent
	Review       *ReviewEvent
	CheckRun     *CheckRunEvent
	CommitStatus *CommitStatusEvent
	Repository   *RepositoryEvent
}

// PullRequestEvent carries normalized fields from a GitHub pull_request webhook.
type PullRequestEvent struct {
	Repository     string
	PRNumber       int
	Title          string
	HTMLURL        string
	State          string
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
	ClosedAt       *time.Time
	MergedAt       *time.Time
	EventTime      time.Time
}

// ReviewEvent carries normalized fields from a GitHub pull_request_review webhook.
type ReviewEvent struct {
	Repository    string
	PRNumber      int
	ReviewerLogin string
	State         string
	SubmittedAt   time.Time
}

// CheckRunEvent carries normalized fields from a GitHub check_run webhook.
type CheckRunEvent struct {
	Repository string
	HeadSHA    string
	CheckName  string
	Status     string
	Conclusion string
	UpdatedAt  time.Time
}

// CommitStatusEvent carries normalized fields from a GitHub status webhook.
type CommitStatusEvent struct {
	Repository string
	HeadSHA    string
	Context    string
	State      string
	UpdatedAt  time.Time
}

// RepositoryEvent carries normalized fields from a GitHub repository webhook.
type RepositoryEvent struct {
	Repository    string
	Action        string
	Archived      bool
	Deleted       bool
	IsPrivate     bool
	DefaultBranch string
	EventTime     time.Time
}

// SafeGitHubURL validates that raw is an HTTPS github.com URL with no userinfo.
// Invalid URLs return the empty string.
func SafeGitHubURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != "github.com" || u.User != nil {
		return ""
	}
	return u.String()
}

// Decode parses a ghook2pubsub message into a typed Event.
// Errors never include payload content.
func Decode(attributes map[string]string, payload []byte) (*Event, error) {
	if len(payload) > MaxPayloadBytes {
		return nil, errors.New("webhook exceeds size limit")
	}

	eventType := attributes["gh_event"]
	switch eventType {
	case "pull_request", "pull_request_review", "check_run", "status", "repository":
	default:
		return nil, ErrUnsupportedEvent
	}

	body, err := decompress(attributes["compression"], payload)
	if err != nil {
		return nil, err
	}

	if !json.Valid(body) {
		form, err := url.ParseQuery(string(body))
		if err != nil || len(form["payload"]) != 1 {
			return nil, errors.New("invalid webhook payload")
		}
		body = []byte(form.Get("payload"))
	}

	var wire struct {
		Action     string `json:"action"`
		Number     int    `json:"number"`
		Repository struct {
			FullName      string    `json:"full_name"`
			Private       bool      `json:"private"`
			Archived      bool      `json:"archived"`
			DefaultBranch string    `json:"default_branch"`
			UpdatedAt     time.Time `json:"updated_at"`
		} `json:"repository"`
		PullRequest *struct {
			Number         int    `json:"number"`
			Title          string `json:"title"`
			HTMLURL        string `json:"html_url"`
			State          string `json:"state"`
			Draft          bool   `json:"draft"`
			Merged         bool   `json:"merged"`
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
			CreatedAt time.Time  `json:"created_at"`
			UpdatedAt time.Time  `json:"updated_at"`
			ClosedAt  *time.Time `json:"closed_at"`
			MergedAt  *time.Time `json:"merged_at"`
		} `json:"pull_request"`
		Review *struct {
			State string `json:"state"`
			User  struct {
				Login string `json:"login"`
			} `json:"user"`
			SubmittedAt time.Time `json:"submitted_at"`
		} `json:"review"`
		CheckRun *struct {
			HeadSHA     string     `json:"head_sha"`
			Name        string     `json:"name"`
			Status      string     `json:"status"`
			Conclusion  string     `json:"conclusion"`
			StartedAt   *time.Time `json:"started_at"`
			CompletedAt *time.Time `json:"completed_at"`
		} `json:"check_run"`
		// Commit status webhook fields (top-level).
		SHA       string    `json:"sha"`
		Context   string    `json:"context"`
		State     string    `json:"state"`
		CreatedAt time.Time `json:"created_at"`
		UpdatedAt time.Time `json:"updated_at"`
	}

	if err := json.Unmarshal(body, &wire); err != nil {
		return nil, errors.New("invalid webhook JSON")
	}

	if !validRepository(wire.Repository.FullName) {
		return nil, errors.New("invalid repository")
	}

	if attrAction := attributes["action"]; attrAction != "" && wire.Action != "" && attrAction != wire.Action {
		return nil, errors.New("mismatched webhook action")
	}

	receivedAt := time.Now().UTC()
	deliveryID := attributes["gh_delivery"]
	if deliveryID == "" {
		sum := sha256.Sum256(append([]byte(eventType+":"), body...))
		deliveryID = hex.EncodeToString(sum[:])
	}

	ev := &Event{
		DeliveryID: deliveryID,
		EventType:  eventType,
		Action:     wire.Action,
		ReceivedAt: receivedAt,
	}

	switch eventType {
	case "pull_request":
		if wire.PullRequest == nil {
			return nil, errors.New("missing pull_request payload")
		}
		prNum := wire.PullRequest.Number
		if prNum <= 0 {
			prNum = wire.Number
		}
		if prNum <= 0 {
			return nil, errors.New("missing pull request number")
		}

		state := strings.ToLower(strings.TrimSpace(wire.PullRequest.State))
		if wire.PullRequest.Merged || wire.PullRequest.MergedAt != nil {
			state = "merged"
		} else if state != "open" && state != "closed" {
			return nil, errors.New("invalid pull request state")
		}

		labels := make([]string, 0, len(wire.PullRequest.Labels))
		for _, lbl := range wire.PullRequest.Labels {
			if name := strings.TrimSpace(lbl.Name); name != "" {
				labels = append(labels, name)
			}
		}

		assignees := make([]string, 0, len(wire.PullRequest.Assignees))
		seenAssignees := make(map[string]struct{}, len(wire.PullRequest.Assignees))
		for _, a := range wire.PullRequest.Assignees {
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

		createdAt := wire.PullRequest.CreatedAt
		updatedAt := wire.PullRequest.UpdatedAt
		eventTime := updatedAt
		if eventTime.IsZero() && wire.PullRequest.MergedAt != nil {
			eventTime = *wire.PullRequest.MergedAt
		}
		if eventTime.IsZero() && wire.PullRequest.ClosedAt != nil {
			eventTime = *wire.PullRequest.ClosedAt
		}
		if eventTime.IsZero() {
			eventTime = createdAt
		}
		if eventTime.IsZero() {
			eventTime = receivedAt
		}
		if createdAt.IsZero() {
			createdAt = receivedAt
		}
		if updatedAt.IsZero() {
			updatedAt = eventTime
		}

		ev.PullRequest = &PullRequestEvent{
			Repository:     wire.Repository.FullName,
			PRNumber:       prNum,
			Title:          wire.PullRequest.Title,
			HTMLURL:        SafeGitHubURL(wire.PullRequest.HTMLURL),
			State:          state,
			Draft:          wire.PullRequest.Draft,
			IsPrivate:      wire.Repository.Private,
			AuthorLogin:    wire.PullRequest.User.Login,
			AuthorType:     wire.PullRequest.User.Type,
			HeadRef:        wire.PullRequest.Head.Ref,
			HeadSHA:        wire.PullRequest.Head.SHA,
			BaseRef:        wire.PullRequest.Base.Ref,
			DefaultBranch:  wire.Repository.DefaultBranch,
			Labels:         labels,
			Assignees:      assignees,
			MergeableState: strings.ToLower(strings.TrimSpace(wire.PullRequest.MergeableState)),
			CreatedAt:      createdAt,
			UpdatedAt:      updatedAt,
			ClosedAt:       wire.PullRequest.ClosedAt,
			MergedAt:       wire.PullRequest.MergedAt,
			EventTime:      eventTime,
		}

	case "pull_request_review":
		if wire.PullRequest == nil || wire.Review == nil {
			return nil, errors.New("missing pull_request_review payload")
		}
		prNum := wire.PullRequest.Number
		if prNum <= 0 {
			prNum = wire.Number
		}
		if prNum <= 0 {
			return nil, errors.New("missing pull request number")
		}
		reviewState := strings.ToLower(strings.TrimSpace(wire.Review.State))
		if reviewState == "" {
			return nil, errors.New("missing review state")
		}
		submittedAt := wire.Review.SubmittedAt
		if submittedAt.IsZero() {
			submittedAt = receivedAt
		}
		ev.Review = &ReviewEvent{
			Repository:    wire.Repository.FullName,
			PRNumber:      prNum,
			ReviewerLogin: wire.Review.User.Login,
			State:         reviewState,
			SubmittedAt:   submittedAt,
		}

	case "check_run":
		if wire.CheckRun == nil {
			return nil, errors.New("missing check_run payload")
		}
		if wire.CheckRun.HeadSHA == "" || wire.CheckRun.Name == "" {
			return nil, errors.New("missing check_run identity")
		}
		updatedAt := receivedAt
		if wire.CheckRun.CompletedAt != nil && !wire.CheckRun.CompletedAt.IsZero() {
			updatedAt = *wire.CheckRun.CompletedAt
		} else if wire.CheckRun.StartedAt != nil && !wire.CheckRun.StartedAt.IsZero() {
			updatedAt = *wire.CheckRun.StartedAt
		}
		ev.CheckRun = &CheckRunEvent{
			Repository: wire.Repository.FullName,
			HeadSHA:    wire.CheckRun.HeadSHA,
			CheckName:  wire.CheckRun.Name,
			Status:     strings.ToLower(strings.TrimSpace(wire.CheckRun.Status)),
			Conclusion: strings.ToLower(strings.TrimSpace(wire.CheckRun.Conclusion)),
			UpdatedAt:  updatedAt,
		}

	case "status":
		if wire.SHA == "" || wire.Context == "" || wire.State == "" {
			return nil, errors.New("missing commit status fields")
		}
		updatedAt := wire.UpdatedAt
		if updatedAt.IsZero() {
			updatedAt = wire.CreatedAt
		}
		if updatedAt.IsZero() {
			updatedAt = receivedAt
		}
		ev.CommitStatus = &CommitStatusEvent{
			Repository: wire.Repository.FullName,
			HeadSHA:    wire.SHA,
			Context:    wire.Context,
			State:      strings.ToLower(strings.TrimSpace(wire.State)),
			UpdatedAt:  updatedAt,
		}

	case "repository":
		archived := wire.Repository.Archived
		if wire.Action == "archived" {
			archived = true
		} else if wire.Action == "unarchived" {
			archived = false
		}
		isPrivate := wire.Repository.Private
		if wire.Action == "privatized" {
			isPrivate = true
		} else if wire.Action == "publicized" {
			isPrivate = false
		}
		eventTime := wire.Repository.UpdatedAt
		if eventTime.IsZero() {
			eventTime = receivedAt
		}
		ev.Repository = &RepositoryEvent{
			Repository:    wire.Repository.FullName,
			Action:        wire.Action,
			Archived:      archived,
			Deleted:       wire.Action == "deleted",
			IsPrivate:     isPrivate,
			DefaultBranch: wire.Repository.DefaultBranch,
			EventTime:     eventTime,
		}
	}

	return ev, nil
}

func decompress(compression string, payload []byte) ([]byte, error) {
	var reader io.Reader = bytes.NewReader(payload)
	switch compression {
	case "", "none":
	case "gzip":
		r, err := gzip.NewReader(reader)
		if err != nil {
			return nil, errors.New("invalid gzip payload")
		}
		defer r.Close()
		reader = r
	case "zstd":
		r, err := zstd.NewReader(reader, zstd.WithDecoderMaxMemory(64<<20), zstd.WithDecoderConcurrency(1))
		if err != nil {
			return nil, errors.New("invalid zstd payload")
		}
		defer r.Close()
		reader = r
	default:
		return nil, errors.New("unsupported compression")
	}

	body, err := io.ReadAll(io.LimitReader(reader, MaxPayloadBytes+1))
	if err != nil {
		return nil, errors.New("payload decompression failed")
	}
	if len(body) > MaxPayloadBytes {
		return nil, errors.New("decoded webhook exceeds size limit")
	}
	return body, nil
}

func validRepository(fullName string) bool {
	parts := strings.Split(fullName, "/")
	return len(parts) == 2 && parts[0] != "" && parts[1] != ""
}
