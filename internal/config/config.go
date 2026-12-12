// Package config loads and evaluates dashboard contributor classification settings.
package config

import (
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	envOrganization        = "GHPR_DASHBOARD_ORGANIZATION"
	envTrustedContributors = "GHPR_DASHBOARD_TRUSTED_CONTRIBUTORS"

	defaultDependabotAuthor = "dependabot[bot]"
)

var defaultCoAuthorBots = []string{"Copilot", "copilot-swe-agent[bot]"}

// Classification constants returned by Config.Classify.
const (
	ClassIgnored    = "ignored"
	ClassDependabot = "dependabot"
	ClassTrusted    = "trusted"
	ClassThirdParty = "third_party"
)

// Config holds organization and contributor classification rules.
type Config struct {
	Organization        string   `yaml:"organization"`
	TrustedContributors []string `yaml:"trusted_contributors"`
	DependabotAuthors   []string `yaml:"dependabot_authors"`
	IgnoredAuthors      []string `yaml:"ignored_authors"`
	CoAuthorBots        []string `yaml:"co_author_bots"`

	trustedSet     map[string]struct{}
	dependabotSet  map[string]struct{}
	ignoredSet     map[string]struct{}
	coAuthorBotSet map[string]struct{}
}

// Load reads optional YAML configuration from path, applies environment overrides,
// normalizes values, and builds case-insensitive lookup maps.
func Load(path string) (*Config, error) {
	cfg := &Config{}

	if strings.TrimSpace(path) != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read config file: %w", err)
		}
		if err := yaml.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("parse config yaml: %w", err)
		}
	}

	if org := strings.TrimSpace(os.Getenv(envOrganization)); org != "" {
		cfg.Organization = org
	}
	if trusted := strings.TrimSpace(os.Getenv(envTrustedContributors)); trusted != "" {
		cfg.TrustedContributors = splitCSV(trusted)
	}

	cfg.normalize()
	return cfg, nil
}

// RebuildIndexes normalizes fields and refreshes internal lookup maps after programmatic mutation.
func (c *Config) RebuildIndexes() {
	if c == nil {
		return
	}
	c.normalize()
}

func (c *Config) normalize() {
	c.Organization = strings.TrimSpace(c.Organization)
	c.TrustedContributors = cleanList(c.TrustedContributors)
	c.DependabotAuthors = cleanList(c.DependabotAuthors)
	c.IgnoredAuthors = cleanList(c.IgnoredAuthors)
	c.CoAuthorBots = cleanList(c.CoAuthorBots)

	if len(c.DependabotAuthors) == 0 {
		c.DependabotAuthors = []string{defaultDependabotAuthor}
	}
	if len(c.CoAuthorBots) == 0 {
		c.CoAuthorBots = append([]string(nil), defaultCoAuthorBots...)
	}

	c.trustedSet = buildSet(c.TrustedContributors)
	c.dependabotSet = buildSet(c.DependabotAuthors)
	c.ignoredSet = buildSet(c.IgnoredAuthors)
	c.coAuthorBotSet = buildSet(c.CoAuthorBots)
}

// IsTrusted reports whether login matches a configured trusted contributor.
func (c *Config) IsTrusted(login string) bool {
	if c == nil {
		return false
	}
	key := normalizeLogin(login)
	if key == "" {
		return false
	}
	if c.trustedSet != nil {
		_, ok := c.trustedSet[key]
		return ok
	}
	return containsFold(c.TrustedContributors, key)
}

// IsDependabot reports whether the PR author matches a configured Dependabot
// author or the head branch uses the dependabot/ prefix.
func (c *Config) IsDependabot(login, headRef string) bool {
	if strings.HasPrefix(headRef, "dependabot/") {
		return true
	}
	if c == nil {
		return false
	}
	key := normalizeLogin(login)
	if key == "" {
		return false
	}
	if c.dependabotSet != nil {
		_, ok := c.dependabotSet[key]
		return ok
	}
	if len(c.DependabotAuthors) == 0 {
		return key == defaultDependabotAuthor
	}
	return containsFold(c.DependabotAuthors, key)
}

// IsIgnored reports whether login matches a configured ignored author.
func (c *Config) IsIgnored(login string) bool {
	if c == nil {
		return false
	}
	key := normalizeLogin(login)
	if key == "" {
		return false
	}
	if c.ignoredSet != nil {
		_, ok := c.ignoredSet[key]
		return ok
	}
	return containsFold(c.IgnoredAuthors, key)
}

// IsCoAuthorBot reports whether the PR author matches a configured co-author bot
// or the head branch uses the copilot/ prefix.
func (c *Config) IsCoAuthorBot(login, headRef string) bool {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(headRef)), "copilot/") {
		return true
	}
	if c == nil {
		return false
	}
	key := normalizeLogin(login)
	if key == "" {
		return false
	}
	if c.coAuthorBotSet != nil {
		_, ok := c.coAuthorBotSet[key]
		return ok
	}
	if len(c.CoAuthorBots) == 0 {
		return containsFold(defaultCoAuthorBots, key)
	}
	return containsFold(c.CoAuthorBots, key)
}

// Classify categorizes a pull request author and head ref into one of
// "ignored", "dependabot", "trusted", or "third_party".
func (c *Config) Classify(login, headRef string) string {
	if c.IsIgnored(login) {
		return ClassIgnored
	}
	if c.IsDependabot(login, headRef) {
		return ClassDependabot
	}
	if c.IsTrusted(login) {
		return ClassTrusted
	}
	return ClassThirdParty
}

// ClassifyPR categorizes a pull request and determines its effective author and
// whether it was co-authored by a bot on behalf of a trusted assignee.
func (c *Config) ClassifyPR(authorLogin, headRef string, assignees []string) (category string, effectiveAuthor string, coAuthored bool) {
	if c.IsIgnored(authorLogin) {
		return ClassIgnored, authorLogin, false
	}
	if c.IsDependabot(authorLogin, headRef) {
		return ClassDependabot, authorLogin, false
	}
	if c.IsTrusted(authorLogin) {
		return ClassTrusted, authorLogin, false
	}
	if c.IsCoAuthorBot(authorLogin, headRef) {
		for _, assignee := range assignees {
			if c.IsTrusted(assignee) {
				return ClassTrusted, strings.TrimSpace(assignee), true
			}
		}
	}
	return ClassThirdParty, authorLogin, false
}

func splitCSV(raw string) []string {
	parts := strings.Split(raw, ",")
	return cleanList(parts)
}

func cleanList(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func buildSet(items []string) map[string]struct{} {
	set := make(map[string]struct{}, len(items))
	for _, item := range items {
		key := normalizeLogin(item)
		if key != "" {
			set[key] = struct{}{}
		}
	}
	return set
}

func normalizeLogin(login string) string {
	return strings.ToLower(strings.TrimSpace(login))
}

func containsFold(items []string, normalizedKey string) bool {
	for _, item := range items {
		if normalizeLogin(item) == normalizedKey {
			return true
		}
	}
	return false
}
