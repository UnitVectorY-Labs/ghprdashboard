package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestLoadEmptyPathDefaults(t *testing.T) {
	t.Setenv(envOrganization, "")
	t.Setenv(envTrustedContributors, "")

	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load(\"\") error = %v", err)
	}
	if cfg.Organization != "" {
		t.Fatalf("Organization = %q, want empty", cfg.Organization)
	}
	wantDependabot := []string{"dependabot[bot]"}
	if !reflect.DeepEqual(cfg.DependabotAuthors, wantDependabot) {
		t.Fatalf("DependabotAuthors = %v, want %v", cfg.DependabotAuthors, wantDependabot)
	}
	if !cfg.IsDependabot("Dependabot[bot]", "main") {
		t.Fatalf("expected Dependabot[bot] to match default dependabot authors")
	}
	if !cfg.IsDependabot("someone", "dependabot/go_modules/foo") {
		t.Fatalf("expected dependabot/ headRef prefix to match")
	}
	if cfg.Classify("external-user", "feature/foo") != ClassThirdParty {
		t.Fatalf("expected third_party classification")
	}
}

func TestLoadFromYAML(t *testing.T) {
	t.Setenv(envOrganization, "")
	t.Setenv(envTrustedContributors, "")

	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `
organization: "  ExampleOrg  "
trusted_contributors:
  - " Alice "
  - "bob"
  - ""
dependabot_authors:
  - "dependabot[bot]"
  - "custom-dep-bot[bot]"
ignored_authors:
  - " noisy-bot[bot] "
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.Organization != "ExampleOrg" {
		t.Fatalf("Organization = %q, want %q", cfg.Organization, "ExampleOrg")
	}
	if !reflect.DeepEqual(cfg.TrustedContributors, []string{"Alice", "bob"}) {
		t.Fatalf("TrustedContributors = %v, want [Alice bob]", cfg.TrustedContributors)
	}
	if !reflect.DeepEqual(cfg.DependabotAuthors, []string{"dependabot[bot]", "custom-dep-bot[bot]"}) {
		t.Fatalf("DependabotAuthors = %v", cfg.DependabotAuthors)
	}
	if !reflect.DeepEqual(cfg.IgnoredAuthors, []string{"noisy-bot[bot]"}) {
		t.Fatalf("IgnoredAuthors = %v", cfg.IgnoredAuthors)
	}

	tests := []struct {
		name    string
		login   string
		headRef string
		want    string
	}{
		{name: "ignored takes precedence", login: "NOISY-BOT[BOT]", headRef: "dependabot/npm/foo", want: ClassIgnored},
		{name: "dependabot author case insensitive", login: "Custom-Dep-Bot[bot]", headRef: "main", want: ClassDependabot},
		{name: "dependabot headRef prefix", login: "alice", headRef: "dependabot/github_actions/actions/checkout-5", want: ClassDependabot},
		{name: "trusted contributor case insensitive", login: "ALICE", headRef: "feat/add-tests", want: ClassTrusted},
		{name: "trusted with whitespace", login: "  bob  ", headRef: "fix/bug", want: ClassTrusted},
		{name: "third party", login: "contributor", headRef: "patch-1", want: ClassThirdParty},
		{name: "empty login", login: "", headRef: "patch-1", want: ClassThirdParty},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := cfg.Classify(tc.login, tc.headRef); got != tc.want {
				t.Fatalf("Classify(%q, %q) = %q, want %q", tc.login, tc.headRef, got, tc.want)
			}
		})
	}
}

func TestLoadEnvOverrides(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	content := `
organization: "FileOrg"
trusted_contributors:
  - "from-file"
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write temp config: %v", err)
	}

	t.Setenv(envOrganization, "  EnvOrg  ")
	t.Setenv(envTrustedContributors, " carol , dave , , ")

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Organization != "EnvOrg" {
		t.Fatalf("Organization = %q, want EnvOrg", cfg.Organization)
	}
	if !reflect.DeepEqual(cfg.TrustedContributors, []string{"carol", "dave"}) {
		t.Fatalf("TrustedContributors = %v, want [carol dave]", cfg.TrustedContributors)
	}
	if cfg.IsTrusted("from-file") {
		t.Fatalf("expected env override to replace file trusted contributors")
	}
	if !cfg.IsTrusted("Carol") || !cfg.IsTrusted("DAVE") {
		t.Fatalf("expected env trusted contributors to match case-insensitively")
	}
}

func TestLoadErrors(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "does-not-exist.yaml")); err == nil {
		t.Fatalf("expected error for missing file")
	}

	badPath := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(badPath, []byte(":\n\tinvalid: [yaml"), 0o600); err != nil {
		t.Fatalf("write bad yaml: %v", err)
	}
	if _, err := Load(badPath); err == nil {
		t.Fatalf("expected error for invalid yaml")
	}
}

func TestNilAndUnloadedConfigSafety(t *testing.T) {
	var nilCfg *Config
	if nilCfg.IsTrusted("alice") {
		t.Fatalf("nil config IsTrusted should be false")
	}
	if nilCfg.IsIgnored("alice") {
		t.Fatalf("nil config IsIgnored should be false")
	}
	if nilCfg.IsDependabot("dependabot[bot]", "main") {
		t.Fatalf("nil config IsDependabot without dependabot/ prefix should be false")
	}
	if !nilCfg.IsDependabot("someone", "dependabot/pip/requests") {
		t.Fatalf("nil config IsDependabot with dependabot/ prefix should be true")
	}

	direct := &Config{
		TrustedContributors: []string{"Alice"},
		IgnoredAuthors:      []string{"Bot"},
	}
	if !direct.IsTrusted("alice") {
		t.Fatalf("direct Config IsTrusted should work without Load")
	}
	if !direct.IsIgnored("bot") {
		t.Fatalf("direct Config IsIgnored should work without Load")
	}
	if !direct.IsDependabot("dependabot[bot]", "main") {
		t.Fatalf("direct Config IsDependabot should default to dependabot[bot]")
	}
}
