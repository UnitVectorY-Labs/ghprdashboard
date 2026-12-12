package web

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/UnitVectorY-Labs/ghprdashboard/internal/config"
	"github.com/UnitVectorY-Labs/ghprdashboard/internal/dependabot"
	"github.com/UnitVectorY-Labs/ghprdashboard/internal/store"
)

// ViewModel is the presentation model rendered by the dashboard templates.
type ViewModel struct {
	Version        string
	Organization   string
	GeneratedAt    time.Time
	GeneratedAtISO string

	TotalPRs             int
	RepoCount            int
	FailingPRs           int
	PendingPRs           int
	ReadyPRs             int
	DraftPRs             int
	OldestAgeLabel       string
	Stale30dPRs          int
	Stale7dPRs           int
	DependabotPRs        int
	DependabotGroupCount int
	TrustedPRs           int
	TrustedGroupCount    int
	ThirdPartyCount      int

	Providers        []ProviderFacet
	DependabotGroups []DependabotGroup
	TrustedAuthors   []AuthorFacet
	TrustedGroups    []BranchGroup
	ThirdPartyPRs    []PRItem
}

// ProviderFacet summarizes open Dependabot pull requests for a single ecosystem.
type ProviderFacet struct {
	Key        string
	Label      string
	PRCount    int
	GroupCount int
}

// AuthorFacet summarizes open pull requests for a trusted contributor.
type AuthorFacet struct {
	Login   string
	PRCount int
}

// DependabotGroup aggregates matching Dependabot bump PRs across repositories.
type DependabotGroup struct {
	Key                     string
	ProviderKey             string
	ProviderLabel           string
	BumpTitle               string
	Package                 string
	ToVersion               string
	PRCount                 int
	PassingCount            int
	FailingCount            int
	PendingCount            int
	CommonHeadRef           string
	MergeCommand            string
	RebaseCommand           string
	LatestUpdatedAt         time.Time
	LatestUpdatedAtISO      string
	LatestUpdatedAtRelative string
	PRs                     []PRItem
	SearchText              string
}

// BranchGroup aggregates trusted contributor PRs sharing an exact head branch name.
type BranchGroup struct {
	HeadRef                 string
	Authors                 []string
	AuthorsCSV              string
	PRCount                 int
	PassingCount            int
	FailingCount            int
	PendingCount            int
	MergeCommand            string
	RebaseCommand           string
	LatestUpdatedAt         time.Time
	LatestUpdatedAtISO      string
	LatestUpdatedAtRelative string
	PRs                     []PRItem
	SearchText              string
}

// PRItem is a normalized pull request row for template rendering.
type PRItem struct {
	Repository        string
	RepoShortName     string
	PRNumber          int
	Title             string
	HTMLURL           string
	Draft             bool
	IsPrivate         bool
	AuthorLogin       string
	IsBot             bool
	CoAuthored        bool
	CoAuthorBot       string
	HeadRef           string
	BaseRef           string
	NonDefaultBase    bool
	CheckState        store.CheckState
	CheckSummary      string
	ReviewState       store.ReviewState
	ReviewLabel       string
	UpdatedAt         time.Time
	UpdatedAtISO      string
	UpdatedAtDate     string
	UpdatedAtRelative string
	SearchText        string
}

// BuildViewModel transforms a point-in-time snapshot into grouped, sorted view data.
func BuildViewModel(snap *store.Snapshot, cfg *config.Config, version string) ViewModel {
	now := time.Now().UTC()
	var prs []store.PullRequest
	if snap != nil {
		if !snap.GeneratedAt.IsZero() {
			now = snap.GeneratedAt.UTC()
		}
		prs = snap.PullRequests
	}

	org := ""
	if cfg != nil {
		org = strings.TrimSpace(cfg.Organization)
	}

	vm := ViewModel{
		Version:        version,
		Organization:   org,
		GeneratedAt:    now,
		GeneratedAtISO: now.Format(time.RFC3339Nano),
	}

	type depAcc struct {
		group   DependabotGroup
		authors map[string]struct{}
	}
	type branchAcc struct {
		group   BranchGroup
		authors map[string]struct{}
	}

	depGroups := make(map[string]*depAcc)
	trustedGroups := make(map[string]*branchAcc)
	trustedAuthorCounts := make(map[string]int)
	repos := make(map[string]struct{})
	var oldestCreated time.Time

	for _, pr := range prs {
		class, effectiveAuthor, coAuthored := cfg.ClassifyPR(pr.AuthorLogin, pr.HeadRef, pr.Assignees)
		if class == config.ClassIgnored {
			continue
		}

		item := buildPRItem(pr, now, effectiveAuthor, coAuthored)
		vm.TotalPRs++
		if pr.Repository != "" {
			repos[strings.ToLower(pr.Repository)] = struct{}{}
		}
		switch item.CheckState {
		case store.CheckStateFailing:
			vm.FailingPRs++
		case store.CheckStatePending:
			vm.PendingPRs++
		}
		if item.Draft {
			vm.DraftPRs++
		} else if item.CheckState == store.CheckStatePassing || item.CheckState == store.CheckStateNone {
			vm.ReadyPRs++
		}
		created := pr.CreatedAt.UTC()
		if created.IsZero() {
			created = pr.UpdatedAt.UTC()
		}
		if !created.IsZero() {
			if oldestCreated.IsZero() || created.Before(oldestCreated) {
				oldestCreated = created
			}
			age := now.Sub(created)
			if age > 30*24*time.Hour {
				vm.Stale30dPRs++
			}
			if age > 7*24*time.Hour {
				vm.Stale7dPRs++
			}
		}

		switch class {
		case config.ClassDependabot:
			vm.DependabotPRs++
			info := dependabot.Parse(pr.Title, pr.HeadRef, pr.Labels)
			acc, ok := depGroups[info.BumpKey]
			if !ok {
				acc = &depAcc{
					group: DependabotGroup{
						Key:           info.BumpKey,
						ProviderKey:   info.ProviderKey,
						ProviderLabel: info.ProviderLabel,
						BumpTitle:     info.BumpTitle,
						Package:       info.Package,
						ToVersion:     info.ToVersion,
					},
					authors: make(map[string]struct{}),
				}
				depGroups[info.BumpKey] = acc
			}
			acc.group.PRCount++
			acc.group.PRs = append(acc.group.PRs, item)
			if pr.AuthorLogin != "" {
				acc.authors[pr.AuthorLogin] = struct{}{}
			}
			countCheckState(pr.CheckState, &acc.group.PassingCount, &acc.group.FailingCount, &acc.group.PendingCount)
			if pr.UpdatedAt.After(acc.group.LatestUpdatedAt) {
				acc.group.LatestUpdatedAt = pr.UpdatedAt.UTC()
			}

		case config.ClassTrusted:
			vm.TrustedPRs++
			if item.AuthorLogin != "" {
				trustedAuthorCounts[item.AuthorLogin]++
			}
			acc, ok := trustedGroups[pr.HeadRef]
			if !ok {
				acc = &branchAcc{
					group: BranchGroup{
						HeadRef: pr.HeadRef,
					},
					authors: make(map[string]struct{}),
				}
				trustedGroups[pr.HeadRef] = acc
			}
			acc.group.PRCount++
			acc.group.PRs = append(acc.group.PRs, item)
			if item.AuthorLogin != "" {
				acc.authors[item.AuthorLogin] = struct{}{}
			}
			countCheckState(pr.CheckState, &acc.group.PassingCount, &acc.group.FailingCount, &acc.group.PendingCount)
			if pr.UpdatedAt.After(acc.group.LatestUpdatedAt) {
				acc.group.LatestUpdatedAt = pr.UpdatedAt.UTC()
			}

		default:
			vm.ThirdPartyPRs = append(vm.ThirdPartyPRs, item)
		}
	}

	vm.RepoCount = len(repos)
	vm.OldestAgeLabel = formatOldestAge(now, oldestCreated)

	// Finalize Dependabot groups and provider facets.
	providerMap := make(map[string]*ProviderFacet)
	vm.DependabotGroups = make([]DependabotGroup, 0, len(depGroups))
	for _, acc := range depGroups {
		g := acc.group
		slices.SortFunc(g.PRs, comparePRsByRepo)
		g.CommonHeadRef = commonDependabotHeadRef(g.PRs)
		groupOrg := resolveCommandOrg(org, g.PRs)
		author := resolveDependabotAuthor(acc.authors)
		g.MergeCommand = buildDependabotCommand("merge", groupOrg, author, g.CommonHeadRef)
		g.RebaseCommand = buildDependabotCommand("rebase", groupOrg, author, g.CommonHeadRef)
		if !g.LatestUpdatedAt.IsZero() {
			g.LatestUpdatedAtISO = g.LatestUpdatedAt.Format(time.RFC3339Nano)
			g.LatestUpdatedAtRelative = formatRelativeTime(now, g.LatestUpdatedAt)
		}
		g.SearchText = buildDependabotGroupSearchText(g)
		vm.DependabotGroups = append(vm.DependabotGroups, g)

		pf, ok := providerMap[g.ProviderKey]
		if !ok {
			pf = &ProviderFacet{
				Key:   g.ProviderKey,
				Label: g.ProviderLabel,
			}
			providerMap[g.ProviderKey] = pf
		}
		pf.PRCount += g.PRCount
		pf.GroupCount++
	}
	slices.SortFunc(vm.DependabotGroups, func(a, b DependabotGroup) int {
		if a.PRCount != b.PRCount {
			return b.PRCount - a.PRCount
		}
		if c := strings.Compare(strings.ToLower(a.ProviderLabel), strings.ToLower(b.ProviderLabel)); c != 0 {
			return c
		}
		return strings.Compare(strings.ToLower(a.BumpTitle), strings.ToLower(b.BumpTitle))
	})
	vm.DependabotGroupCount = len(vm.DependabotGroups)

	vm.Providers = make([]ProviderFacet, 0, len(providerMap))
	for _, pf := range providerMap {
		vm.Providers = append(vm.Providers, *pf)
	}
	slices.SortFunc(vm.Providers, func(a, b ProviderFacet) int {
		if a.PRCount != b.PRCount {
			return b.PRCount - a.PRCount
		}
		return strings.Compare(strings.ToLower(a.Label), strings.ToLower(b.Label))
	})

	// Finalize Trusted groups and author facets.
	vm.TrustedGroups = make([]BranchGroup, 0, len(trustedGroups))
	for _, acc := range trustedGroups {
		g := acc.group
		slices.SortFunc(g.PRs, comparePRsByRepo)
		g.Authors = make([]string, 0, len(acc.authors))
		for login := range acc.authors {
			g.Authors = append(g.Authors, login)
		}
		slices.SortFunc(g.Authors, func(a, b string) int {
			return strings.Compare(strings.ToLower(a), strings.ToLower(b))
		})
		g.AuthorsCSV = strings.Join(g.Authors, ",")
		groupOrg := resolveCommandOrg(org, g.PRs)
		g.MergeCommand = buildBranchCommand("merge", groupOrg, g.HeadRef)
		g.RebaseCommand = buildBranchCommand("rebase", groupOrg, g.HeadRef)
		if !g.LatestUpdatedAt.IsZero() {
			g.LatestUpdatedAtISO = g.LatestUpdatedAt.Format(time.RFC3339Nano)
			g.LatestUpdatedAtRelative = formatRelativeTime(now, g.LatestUpdatedAt)
		}
		g.SearchText = buildBranchGroupSearchText(g)
		vm.TrustedGroups = append(vm.TrustedGroups, g)
	}
	slices.SortFunc(vm.TrustedGroups, func(a, b BranchGroup) int {
		if a.PRCount != b.PRCount {
			return b.PRCount - a.PRCount
		}
		return strings.Compare(strings.ToLower(a.HeadRef), strings.ToLower(b.HeadRef))
	})
	vm.TrustedGroupCount = len(vm.TrustedGroups)

	vm.TrustedAuthors = make([]AuthorFacet, 0, len(trustedAuthorCounts))
	for login, count := range trustedAuthorCounts {
		vm.TrustedAuthors = append(vm.TrustedAuthors, AuthorFacet{
			Login:   login,
			PRCount: count,
		})
	}
	slices.SortFunc(vm.TrustedAuthors, func(a, b AuthorFacet) int {
		if a.PRCount != b.PRCount {
			return b.PRCount - a.PRCount
		}
		return strings.Compare(strings.ToLower(a.Login), strings.ToLower(b.Login))
	})

	// Finalize 3rd party PRs sorted newest first.
	slices.SortFunc(vm.ThirdPartyPRs, func(a, b PRItem) int {
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			if a.UpdatedAt.After(b.UpdatedAt) {
				return -1
			}
			return 1
		}
		return comparePRsByRepo(a, b)
	})
	vm.ThirdPartyCount = len(vm.ThirdPartyPRs)

	return vm
}

func buildPRItem(pr store.PullRequest, now time.Time, effectiveAuthor string, coAuthored bool) PRItem {
	checkState := pr.CheckState
	if checkState == "" {
		checkState = store.CheckStateNone
	}
	reviewState := pr.ReviewState
	if reviewState == "" {
		reviewState = store.ReviewStateNone
	}

	updatedAt := pr.UpdatedAt.UTC()
	updatedISO := ""
	updatedDate := ""
	updatedRel := ""
	if !updatedAt.IsZero() {
		updatedISO = updatedAt.Format(time.RFC3339Nano)
		updatedDate = updatedAt.Format("2006-01-02")
		updatedRel = formatRelativeTime(now, updatedAt)
	}

	authorLogin := pr.AuthorLogin
	isBot := isBotAuthor(pr.AuthorLogin, pr.AuthorType)
	coAuthorBot := ""
	if coAuthored {
		authorLogin = effectiveAuthor
		isBot = false
		coAuthorBot = pr.AuthorLogin
		if coAuthorBot == "" {
			coAuthorBot = "Copilot"
		}
	}

	item := PRItem{
		Repository:        pr.Repository,
		RepoShortName:     repoShortName(pr.Repository),
		PRNumber:          pr.PRNumber,
		Title:             pr.Title,
		HTMLURL:           pr.HTMLURL,
		Draft:             pr.Draft,
		IsPrivate:         pr.IsPrivate,
		AuthorLogin:       authorLogin,
		IsBot:             isBot,
		CoAuthored:        coAuthored,
		CoAuthorBot:       coAuthorBot,
		HeadRef:           pr.HeadRef,
		BaseRef:           pr.BaseRef,
		NonDefaultBase:    pr.BaseRef != "" && pr.DefaultBranch != "" && pr.BaseRef != pr.DefaultBranch,
		CheckState:        checkState,
		CheckSummary:      formatCheckSummary(checkState, pr.ChecksPassing, pr.ChecksFailing, pr.ChecksPending),
		ReviewState:       reviewState,
		ReviewLabel:       formatReviewLabel(reviewState, pr.Approvals),
		UpdatedAt:         updatedAt,
		UpdatedAtISO:      updatedISO,
		UpdatedAtDate:     updatedDate,
		UpdatedAtRelative: updatedRel,
	}
	searchParts := []string{
		item.Repository,
		fmt.Sprintf("#%d", item.PRNumber),
		item.Title,
		item.AuthorLogin,
		item.HeadRef,
		item.BaseRef,
	}
	if item.CoAuthored {
		searchParts = append(searchParts, item.CoAuthorBot, "coauthor", "copilot")
	}
	item.SearchText = strings.ToLower(strings.Join(searchParts, " "))
	return item
}

func comparePRsByRepo(a, b PRItem) int {
	if c := strings.Compare(strings.ToLower(a.Repository), strings.ToLower(b.Repository)); c != 0 {
		return c
	}
	return a.PRNumber - b.PRNumber
}

func countCheckState(state store.CheckState, passing, failing, pending *int) {
	switch state {
	case store.CheckStatePassing:
		*passing++
	case store.CheckStateFailing:
		*failing++
	case store.CheckStatePending:
		*pending++
	}
}

func repoShortName(repo string) string {
	_, name, found := strings.Cut(repo, "/")
	if found && name != "" {
		return name
	}
	return repo
}

func isBotAuthor(login, authorType string) bool {
	if strings.EqualFold(strings.TrimSpace(authorType), "bot") {
		return true
	}
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(login)), "[bot]")
}

func formatCheckSummary(state store.CheckState, passing, failing, pending int) string {
	switch state {
	case store.CheckStatePassing:
		if passing > 0 {
			return fmt.Sprintf("%d passing", passing)
		}
		return "Passing"
	case store.CheckStateFailing:
		if failing > 0 {
			return fmt.Sprintf("%d failing", failing)
		}
		return "Failing"
	case store.CheckStatePending:
		if pending > 0 {
			return fmt.Sprintf("%d pending", pending)
		}
		return "Pending"
	default:
		return "No checks"
	}
}

func formatReviewLabel(state store.ReviewState, approvals int) string {
	switch state {
	case store.ReviewStateApproved:
		if approvals > 1 {
			return fmt.Sprintf("Approved (%d)", approvals)
		}
		return "Approved"
	case store.ReviewStateChangesRequested:
		return "Changes requested"
	case store.ReviewStateCommented:
		return "Commented"
	default:
		return "No reviews"
	}
}

func formatOldestAge(now, oldest time.Time) string {
	if oldest.IsZero() {
		return "—"
	}
	d := now.Sub(oldest)
	if d < time.Hour {
		return "<1h"
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}
	return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
}

func formatRelativeTime(now, t time.Time) string {
	d := now.Sub(t)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d/time.Hour))
	default:
		return fmt.Sprintf("%dd ago", int(d/(24*time.Hour)))
	}
}

func commonDependabotHeadRef(prs []PRItem) string {
	if len(prs) == 0 {
		return ""
	}
	first := prs[0].HeadRef
	allSame := true
	for _, pr := range prs[1:] {
		if pr.HeadRef != first {
			allSame = false
			break
		}
	}
	if allSame {
		return first
	}

	prefix := first
	for _, pr := range prs[1:] {
		prefix = longestCommonPrefix(prefix, pr.HeadRef)
		if prefix == "" {
			return ""
		}
	}
	if !strings.HasPrefix(prefix, "dependabot/") {
		return ""
	}
	prefix = strings.TrimRight(prefix, "/")
	if prefix == "dependabot" {
		return "dependabot/"
	}
	return prefix
}

func longestCommonPrefix(a, b string) string {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	return a[:i]
}

func resolveCommandOrg(configuredOrg string, prs []PRItem) string {
	if configuredOrg != "" {
		return configuredOrg
	}
	if len(prs) > 0 {
		if owner, _, ok := strings.Cut(prs[0].Repository, "/"); ok && owner != "" {
			return owner
		}
	}
	return ""
}

func resolveDependabotAuthor(authors map[string]struct{}) string {
	if len(authors) == 1 {
		for login := range authors {
			return login
		}
	}
	return "dependabot[bot]"
}

func buildDependabotCommand(action, org, author, headRef string) string {
	var parts []string
	parts = append(parts, "ghprmerge", action)
	if org != "" {
		parts = append(parts, "--org", shellArg(org))
	}
	if author != "" {
		parts = append(parts, "--author", shellArg(author))
	}
	if headRef != "" {
		parts = append(parts, "--source-branch", shellArg(headRef))
	}
	if action == "merge" {
		parts = append(parts, "--confirm")
	}
	return strings.Join(parts, " ")
}

func buildBranchCommand(action, org, headRef string) string {
	var parts []string
	parts = append(parts, "ghprmerge", action)
	if org != "" {
		parts = append(parts, "--org", shellArg(org))
	}
	if headRef != "" {
		parts = append(parts, "--source-branch", shellArg(headRef))
	}
	if action == "merge" {
		parts = append(parts, "--confirm")
	}
	return strings.Join(parts, " ")
}

func shellArg(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '/' || c == '.' || c == '-' || c == '_' || c == '@' || c == ':') {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func buildDependabotGroupSearchText(g DependabotGroup) string {
	parts := []string{g.ProviderLabel, g.ProviderKey, g.BumpTitle, g.Package, g.ToVersion, g.CommonHeadRef}
	for _, pr := range g.PRs {
		parts = append(parts, pr.Repository, pr.Title, pr.HeadRef)
	}
	return strings.ToLower(strings.Join(parts, " "))
}

func buildBranchGroupSearchText(g BranchGroup) string {
	parts := []string{g.HeadRef}
	parts = append(parts, g.Authors...)
	for _, pr := range g.PRs {
		parts = append(parts, pr.Repository, pr.Title, pr.AuthorLogin)
		if pr.CoAuthored {
			parts = append(parts, pr.CoAuthorBot, "coauthor", "copilot")
		}
	}
	return strings.ToLower(strings.Join(parts, " "))
}
