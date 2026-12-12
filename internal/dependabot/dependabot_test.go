package dependabot

import "testing"

func TestParseEcosystemFromBranch(t *testing.T) {
	tests := []struct {
		name      string
		headRef   string
		wantKey   string
		wantLabel string
	}{
		{name: "github_actions", headRef: "dependabot/github_actions/actions/checkout-5", wantKey: "github_actions", wantLabel: "GitHub Actions"},
		{name: "go_modules", headRef: "dependabot/go_modules/golang.org/x/net-0.30.0", wantKey: "go_modules", wantLabel: "Go"},
		{name: "gomod alias", headRef: "dependabot/gomod/github.com/foo/bar-1.2.3", wantKey: "go_modules", wantLabel: "Go"},
		{name: "npm_and_yarn", headRef: "dependabot/npm_and_yarn/vite-6.0.0", wantKey: "npm_and_yarn", wantLabel: "npm"},
		{name: "docker", headRef: "dependabot/docker/golang-1.24-alpine", wantKey: "docker", wantLabel: "Docker"},
		{name: "docker_compose alias", headRef: "dependabot/docker_compose/postgres-17", wantKey: "docker", wantLabel: "Docker"},
		{name: "pip", headRef: "dependabot/pip/requests-2.32.3", wantKey: "pip", wantLabel: "Python"},
		{name: "uv alias", headRef: "dependabot/uv/ruff-0.9.0", wantKey: "pip", wantLabel: "Python"},
		{name: "maven", headRef: "dependabot/maven/org.junit-5.11.0", wantKey: "maven", wantLabel: "Maven"},
		{name: "gradle", headRef: "dependabot/gradle/org.springframework-3.4.0", wantKey: "gradle", wantLabel: "Gradle"},
		{name: "cargo", headRef: "dependabot/cargo/serde-1.0.217", wantKey: "cargo", wantLabel: "Cargo"},
		{name: "terraform", headRef: "dependabot/terraform/hashicorp/google-6.0.0", wantKey: "terraform", wantLabel: "Terraform"},
		{name: "bundler", headRef: "dependabot/bundler/rails-8.0.0", wantKey: "bundler", wantLabel: "Ruby"},
		{name: "composer", headRef: "dependabot/composer/symfony/console-7.2.0", wantKey: "composer", wantLabel: "PHP"},
		{name: "nuget", headRef: "dependabot/nuget/Newtonsoft.Json-13.0.3", wantKey: "nuget", wantLabel: "NuGet"},
		{name: "submodules", headRef: "dependabot/submodules/vendor/foo-abc123", wantKey: "submodules", wantLabel: "Submodules"},
		{name: "devcontainers", headRef: "dependabot/devcontainers/ghcr.io/devcontainers/go-1", wantKey: "devcontainers", wantLabel: "Dev Containers"},
		{name: "unknown ecosystem", headRef: "dependabot/elm/elm-json-1.0.0", wantKey: "other", wantLabel: "Other"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			info := Parse("Bump foo from 1 to 2", tc.headRef, nil)
			if info.ProviderKey != tc.wantKey || info.ProviderLabel != tc.wantLabel {
				t.Fatalf("Parse() provider = (%q, %q), want (%q, %q)", info.ProviderKey, info.ProviderLabel, tc.wantKey, tc.wantLabel)
			}
		})
	}
}

func TestParseEcosystemLabelFallback(t *testing.T) {
	tests := []struct {
		name      string
		labels    []string
		wantKey   string
		wantLabel string
	}{
		{name: "github_actions label", labels: []string{"dependencies", "github_actions"}, wantKey: "github_actions", wantLabel: "GitHub Actions"},
		{name: "go label", labels: []string{"dependencies", "go"}, wantKey: "go_modules", wantLabel: "Go"},
		{name: "javascript label", labels: []string{"dependencies", "javascript"}, wantKey: "npm_and_yarn", wantLabel: "npm"},
		{name: "npm label", labels: []string{"npm"}, wantKey: "npm_and_yarn", wantLabel: "npm"},
		{name: "docker label", labels: []string{"docker"}, wantKey: "docker", wantLabel: "Docker"},
		{name: "python label", labels: []string{"python"}, wantKey: "pip", wantLabel: "Python"},
		{name: "rust label", labels: []string{"rust"}, wantKey: "cargo", wantLabel: "Cargo"},
		{name: "java label", labels: []string{"java"}, wantKey: "maven", wantLabel: "Maven"},
		{name: "terraform label", labels: []string{"terraform"}, wantKey: "terraform", wantLabel: "Terraform"},
		{name: "no matching label", labels: []string{"dependencies", "automated"}, wantKey: "other", wantLabel: "Other"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			info := Parse("Bump pkg from 1.0 to 2.0", "feature/manual", tc.labels)
			if info.ProviderKey != tc.wantKey || info.ProviderLabel != tc.wantLabel {
				t.Fatalf("Parse() provider = (%q, %q), want (%q, %q)", info.ProviderKey, info.ProviderLabel, tc.wantKey, tc.wantLabel)
			}
		})
	}
}

func TestParseTitlesAndAggregationKeys(t *testing.T) {
	tests := []struct {
		name          string
		title         string
		headRef       string
		labels        []string
		wantPkg       string
		wantFrom      string
		wantTo        string
		wantBumpKey   string
		wantBumpTitle string
	}{
		{
			name:          "standard bump with conventional prefix and dir suffix",
			title:         "chore(deps): Bump actions/checkout from 4 to 5 in /.github/workflows",
			headRef:       "dependabot/github_actions/actions/checkout-5",
			wantPkg:       "actions/checkout",
			wantFrom:      "4",
			wantTo:        "5",
			wantBumpKey:   "github_actions|actions/checkout|5",
			wantBumpTitle: "actions/checkout → 5",
		},
		{
			name:          "build(deps-dev) prefix lowercase bump",
			title:         "build(deps-dev): bump @types/node from 20.11.0 to 22.10.1 in /web",
			headRef:       "dependabot/npm_and_yarn/web/types/node-22.10.1",
			wantPkg:       "@types/node",
			wantFrom:      "20.11.0",
			wantTo:        "22.10.1",
			wantBumpKey:   "npm_and_yarn|@types/node|22.10.1",
			wantBumpTitle: "@types/node → 22.10.1",
		},
		{
			name:          "ci(deps) prefix with mixed case package",
			title:         "ci(deps): Bump GitHub/CodeQL-Action from 3.27.0 to 3.28.0",
			headRef:       "dependabot/github_actions/github/codeql-action-3.28.0",
			wantPkg:       "GitHub/CodeQL-Action",
			wantFrom:      "3.27.0",
			wantTo:        "3.28.0",
			wantBumpKey:   "github_actions|github/codeql-action|3.28.0",
			wantBumpTitle: "GitHub/CodeQL-Action → 3.28.0",
		},
		{
			name:          "update requirement pattern",
			title:         "fix(deps): Update pytest requirement from ~=7.4.0 to ~=8.3.0 in /backend",
			headRef:       "dependabot/pip/pytest-8.3.0",
			wantPkg:       "pytest",
			wantFrom:      "~=7.4.0",
			wantTo:        "~=8.3.0",
			wantBumpKey:   "pip|pytest|~=8.3.0",
			wantBumpTitle: "pytest → ~=8.3.0",
		},
		{
			name:          "grouped bump fallback",
			title:         "build(deps): Bump the go-modules group with 2 updates in /cmd/api",
			headRef:       "dependabot/go_modules/go-modules-abcdef1234",
			wantPkg:       "",
			wantFrom:      "",
			wantTo:        "",
			wantBumpKey:   "go_modules|bump the go-modules group with 2 updates",
			wantBumpTitle: "Bump the go-modules group with 2 updates",
		},
		{
			name:          "breaking conventional prefix",
			title:         "chore(deps)!: Bump golang.org/x/crypto from 0.30.0 to 0.31.0",
			headRef:       "dependabot/go_modules/golang.org/x/crypto-0.31.0",
			wantPkg:       "golang.org/x/crypto",
			wantFrom:      "0.30.0",
			wantTo:        "0.31.0",
			wantBumpKey:   "go_modules|golang.org/x/crypto|0.31.0",
			wantBumpTitle: "golang.org/x/crypto → 0.31.0",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			info := Parse(tc.title, tc.headRef, tc.labels)
			if info.Package != tc.wantPkg {
				t.Fatalf("Package = %q, want %q", info.Package, tc.wantPkg)
			}
			if info.FromVersion != tc.wantFrom {
				t.Fatalf("FromVersion = %q, want %q", info.FromVersion, tc.wantFrom)
			}
			if info.ToVersion != tc.wantTo {
				t.Fatalf("ToVersion = %q, want %q", info.ToVersion, tc.wantTo)
			}
			if info.BumpKey != tc.wantBumpKey {
				t.Fatalf("BumpKey = %q, want %q", info.BumpKey, tc.wantBumpKey)
			}
			if info.BumpTitle != tc.wantBumpTitle {
				t.Fatalf("BumpTitle = %q, want %q", info.BumpTitle, tc.wantBumpTitle)
			}
		})
	}
}

func TestParseConsistentBumpKeyAcrossRepos(t *testing.T) {
	a := Parse("chore(deps): Bump actions/checkout from 4 to 5", "dependabot/github_actions/actions/checkout-5", nil)
	b := Parse("Bump actions/checkout from 3 to 5 in /.github/workflows", "dependabot/github_actions/actions/checkout-5", nil)
	if a.BumpKey != b.BumpKey {
		t.Fatalf("expected identical BumpKey across repos, got %q vs %q", a.BumpKey, b.BumpKey)
	}
	if a.BumpTitle != b.BumpTitle {
		t.Fatalf("expected identical BumpTitle across repos, got %q vs %q", a.BumpTitle, b.BumpTitle)
	}
}
