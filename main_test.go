package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestParseOptionsSubcommandsAndEnv(t *testing.T) {
	t.Run("version flag", func(t *testing.T) {
		opts, err := parseOptions([]string{"--version"}, func(string) string { return "" })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !opts.ShowVersion {
			t.Fatal("expected ShowVersion to be true")
		}
	})

	t.Run("version subcommand", func(t *testing.T) {
		opts, err := parseOptions([]string{"version"}, func(string) string { return "" })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !opts.ShowVersion {
			t.Fatal("expected ShowVersion to be true")
		}
	})

	t.Run("default web mode from env", func(t *testing.T) {
		env := map[string]string{
			"DATABASE_URL": "postgresql://localhost/ghprdashboard_test",
			"CONFIG_PATH":  "/etc/ghprdashboard/config.yaml",
		}
		opts, err := parseOptions(nil, func(k string) string { return env[k] })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if opts.Mode != "web" {
			t.Fatalf("expected web mode, got %q", opts.Mode)
		}
		if opts.HTTPAddr != ":8080" {
			t.Fatalf("expected default :8080, got %q", opts.HTTPAddr)
		}
		if opts.ConfigPath != "/etc/ghprdashboard/config.yaml" {
			t.Fatalf("unexpected config path %q", opts.ConfigPath)
		}
	})

	t.Run("consumer subcommand requires pubsub env", func(t *testing.T) {
		env := map[string]string{
			"DATABASE_URL": "postgresql://localhost/ghprdashboard_test",
		}
		_, err := parseOptions([]string{"consumer"}, func(k string) string { return env[k] })
		if err == nil || !strings.Contains(err.Error(), "PUBSUB_PROJECT_ID") {
			t.Fatalf("expected PUBSUB_PROJECT_ID error, got %v", err)
		}
	})

	t.Run("consumer flags override env", func(t *testing.T) {
		env := map[string]string{
			"DATABASE_URL": "postgresql://localhost/ghprdashboard_test",
		}
		opts, err := parseOptions([]string{
			"consumer",
			"--pubsub-project", "proj-1",
			"--pubsub-subscription", "sub-1",
			"--retention", "48h",
		}, func(k string) string { return env[k] })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if opts.Mode != "consumer" || opts.PubSubProjectID != "proj-1" || opts.PubSubSubscriptionID != "sub-1" {
			t.Fatalf("unexpected opts: %+v", opts)
		}
		if opts.Retention != 48*time.Hour {
			t.Fatalf("expected 48h retention, got %v", opts.Retention)
		}
	})

	t.Run("backfill subcommand with github app env", func(t *testing.T) {
		env := map[string]string{
			"DATABASE_URL":               "postgresql://localhost/ghprdashboard_test",
			"GITHUB_APP_ID":              "12345",
			"GITHUB_APP_INSTALLATION_ID": "67890",
			"GITHUB_APP_PRIVATE_KEY":     "pem-data",
		}
		opts, err := parseOptions([]string{"backfill", "--organization", "example-org"}, func(k string) string { return env[k] })
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if opts.Mode != "backfill" || opts.Organization != "example-org" || opts.GitHubAppID != 12345 || opts.GitHubAppInstallationID != 67890 {
			t.Fatalf("unexpected opts: %+v", opts)
		}
	})

	t.Run("unknown subcommand rejected", func(t *testing.T) {
		_, err := parseOptions([]string{"bogus"}, func(string) string { return "" })
		if err == nil || !strings.Contains(err.Error(), "unknown subcommand") {
			t.Fatalf("expected unknown subcommand error, got %v", err)
		}
	})

	t.Run("missing database url rejected", func(t *testing.T) {
		_, err := parseOptions([]string{"migrate"}, func(string) string { return "" })
		if err == nil || !strings.Contains(err.Error(), "DATABASE_URL") {
			t.Fatalf("expected DATABASE_URL error, got %v", err)
		}
	})
}

func TestRunVersion(t *testing.T) {
	var buf bytes.Buffer
	if err := run([]string{"--version"}, &buf, nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.TrimSpace(buf.String()) != Version {
		t.Fatalf("expected %q, got %q", Version, buf.String())
	}
}

func TestBuildGitHubAuthValidation(t *testing.T) {
	if _, err := buildGitHubAuth(runtimeOptions{}); err == nil {
		t.Fatal("expected error when no auth configured")
	}

	cfg, err := buildGitHubAuth(runtimeOptions{GitHubToken: "tok"})
	if err != nil || cfg.Token != "tok" {
		t.Fatalf("expected token auth, got cfg=%+v err=%v", cfg, err)
	}

	if _, err := buildGitHubAuth(runtimeOptions{GitHubAppID: 1}); err == nil {
		t.Fatal("expected error when installation id missing")
	}
}
