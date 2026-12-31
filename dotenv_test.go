package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadDotEnv(t *testing.T) {
	dir := t.TempDir()

	// Missing file is a no-op.
	loadDotEnv(filepath.Join(dir, "missing.env"))

	good := filepath.Join(dir, ".env")
	contents := "" +
		"# comment\n" +
		"\n" +
		"RADIANCE_API_KEY=secret123\n" +
		"QUOTED='quoted value'\n" +
		"SPACED = trimmed \n" +
		"DOTENV_TEST_SET=ignored\n"
	if err := os.WriteFile(good, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}

	os.Unsetenv("RADIANCE_API_KEY")
	os.Unsetenv("QUOTED")
	os.Unsetenv("SPACED")
	os.Setenv("DOTENV_TEST_SET", "real-env-wins")
	t.Cleanup(func() {
		os.Unsetenv("RADIANCE_API_KEY")
		os.Unsetenv("QUOTED")
		os.Unsetenv("SPACED")
		os.Unsetenv("DOTENV_TEST_SET")
	})

	loadDotEnv(good)

	if got := os.Getenv("RADIANCE_API_KEY"); got != "secret123" {
		t.Errorf("RADIANCE_API_KEY: want secret123, got %q", got)
	}
	if got := os.Getenv("QUOTED"); got != "quoted value" {
		t.Errorf("QUOTED: want quoted value, got %q", got)
	}
	if got := os.Getenv("SPACED"); got != "trimmed" {
		t.Errorf("SPACED: want trimmed, got %q", got)
	}
	if got := os.Getenv("DOTENV_TEST_SET"); got != "real-env-wins" {
		t.Errorf("existing env should win, got %q", got)
	}
}

func TestParseDotEnvMalformed(t *testing.T) {
	tests := []struct {
		name    string
		content string
	}{
		{"no equals", "not-a-pair\n"},
		{"empty key", "=value\n"},
		{"multiline mixed", "good=1\nbadline\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := parseDotEnv(strings.NewReader(tt.content), "test.env")
			if err == nil {
				t.Fatal("expected error for malformed input")
			}
			if !strings.Contains(err.Error(), "malformed") {
				t.Errorf("error %q should mention malformed", err.Error())
			}
		})
	}
}
