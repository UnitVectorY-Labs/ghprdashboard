// Package dependabot parses Dependabot pull request metadata into normalized
// ecosystem and bump identifiers for cross-repository aggregation.
package dependabot

import (
	"regexp"
	"strings"
)

// Info describes a parsed Dependabot pull request.
type Info struct {
	ProviderKey   string
	ProviderLabel string
	Package       string
	FromVersion   string
	ToVersion     string
	BumpKey       string
	BumpTitle     string
}

type providerDef struct {
	key   string
	label string
}

var (
	providerLabels = map[string]string{
		"github_actions": "GitHub Actions",
		"go_modules":     "Go",
		"npm_and_yarn":   "npm",
		"docker":         "Docker",
		"pip":            "Python",
		"maven":          "Maven",
		"gradle":         "Gradle",
		"cargo":          "Cargo",
		"terraform":      "Terraform",
		"bundler":        "Ruby",
		"composer":       "PHP",
		"nuget":          "NuGet",
		"submodules":     "Submodules",
		"devcontainers":  "Dev Containers",
		"other":          "Other",
	}

	providerAliases = map[string]string{
		"github_actions": "github_actions",
		"githubactions":  "github_actions",
		"actions":        "github_actions",

		"go_modules": "go_modules",
		"gomod":      "go_modules",
		"go":         "go_modules",
		"golang":     "go_modules",

		"npm_and_yarn": "npm_and_yarn",
		"npm":          "npm_and_yarn",
		"yarn":         "npm_and_yarn",
		"pnpm":         "npm_and_yarn",
		"javascript":   "npm_and_yarn",
		"js":           "npm_and_yarn",
		"typescript":   "npm_and_yarn",
		"ts":           "npm_and_yarn",
		"node":         "npm_and_yarn",
		"nodejs":       "npm_and_yarn",
		"bun":          "npm_and_yarn",

		"docker":         "docker",
		"docker_compose": "docker",
		"dockerfile":     "docker",

		"pip":    "pip",
		"python": "pip",
		"uv":     "pip",
		"poetry": "pip",
		"pipenv": "pip",

		"maven": "maven",
		"java":  "maven",

		"gradle": "gradle",

		"cargo": "cargo",
		"rust":  "cargo",

		"terraform": "terraform",
		"hcl":       "terraform",
		"opentofu":  "terraform",

		"bundler":  "bundler",
		"ruby":     "bundler",
		"rubygems": "bundler",

		"composer": "composer",
		"php":      "composer",

		"nuget":  "nuget",
		"dotnet": "nuget",
		"csharp": "nuget",

		"submodules":     "submodules",
		"submodule":      "submodules",
		"gitsubmodule":   "submodules",
		"git_submodules": "submodules",
		"git_submodule":  "submodules",

		"devcontainers":  "devcontainers",
		"devcontainer":   "devcontainers",
		"dev_containers": "devcontainers",
		"dev_container":  "devcontainers",
	}

	conventionalPrefixRe = regexp.MustCompile(`(?i)^(?:chore|build|ci|fix|feat|deps|refactor|style|test|docs|perf)(?:\([^)]*\))?!?:\s*`)
	trailingDirSuffixRe  = regexp.MustCompile(`\s+in\s+/\S*$`)
	bumpPatternRe        = regexp.MustCompile(`(?i)^bump\s+(.+?)\s+from\s+(.+?)\s+to\s+(.+)$`)
	updateReqPatternRe   = regexp.MustCompile(`(?i)^update\s+(.+?)\s+requirement\s+from\s+(.+?)\s+to\s+(.+)$`)
)

// Parse extracts Dependabot ecosystem, package, version, and aggregation fields
// from a PR title, head branch ref, and labels.
func Parse(title, headRef string, labels []string) Info {
	provider := detectProvider(headRef, labels)
	normalizedTitle := normalizeTitle(title)

	info := Info{
		ProviderKey:   provider.key,
		ProviderLabel: provider.label,
	}

	if pkg, fromVer, toVer, ok := parseBump(normalizedTitle); ok {
		info.Package = pkg
		info.FromVersion = fromVer
		info.ToVersion = toVer
		info.BumpKey = info.ProviderKey + "|" + strings.ToLower(pkg) + "|" + toVer
		info.BumpTitle = pkg + " → " + toVer
		return info
	}

	info.BumpKey = info.ProviderKey + "|" + strings.ToLower(normalizedTitle)
	info.BumpTitle = normalizedTitle
	return info
}

func detectProvider(headRef string, labels []string) providerDef {
	if strings.HasPrefix(headRef, "dependabot/") {
		rest := strings.TrimPrefix(headRef, "dependabot/")
		ecosystem := rest
		if idx := strings.IndexByte(rest, '/'); idx >= 0 {
			ecosystem = rest[:idx]
		}
		if key, ok := lookupProvider(ecosystem); ok {
			return providerDef{key: key, label: providerLabels[key]}
		}
	}

	for _, label := range labels {
		if key, ok := lookupProvider(label); ok {
			return providerDef{key: key, label: providerLabels[key]}
		}
	}

	return providerDef{key: "other", label: providerLabels["other"]}
}

func lookupProvider(raw string) (string, bool) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	norm = strings.ReplaceAll(norm, "-", "_")
	norm = strings.ReplaceAll(norm, " ", "_")
	key, ok := providerAliases[norm]
	return key, ok
}

func normalizeTitle(title string) string {
	s := strings.TrimSpace(title)
	s = conventionalPrefixRe.ReplaceAllString(s, "")
	s = strings.TrimSpace(s)
	s = trailingDirSuffixRe.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

func parseBump(normalizedTitle string) (pkg, fromVer, toVer string, ok bool) {
	if m := bumpPatternRe.FindStringSubmatch(normalizedTitle); len(m) == 4 {
		pkg = strings.TrimSpace(m[1])
		fromVer = strings.TrimSpace(m[2])
		toVer = strings.TrimSpace(m[3])
		if pkg != "" && toVer != "" {
			return pkg, fromVer, toVer, true
		}
	}
	if m := updateReqPatternRe.FindStringSubmatch(normalizedTitle); len(m) == 4 {
		pkg = strings.TrimSpace(m[1])
		fromVer = strings.TrimSpace(m[2])
		toVer = strings.TrimSpace(m[3])
		if pkg != "" && toVer != "" {
			return pkg, fromVer, toVer, true
		}
	}
	return "", "", "", false
}
