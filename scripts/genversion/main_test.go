package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
		ok    bool
	}{
		{name: "plain", input: "0.2.7.4", want: "0.2.7.4", ok: true},
		{name: "tagged", input: "v0.2.7.4", want: "0.2.7.4", ok: true},
		{name: "whitespace", input: " v1.2.3\n", want: "1.2.3", ok: true},
		{name: "prerelease", input: "v1.2.3-rc.1", want: "1.2.3-rc.1", ok: true},
		{name: "branch ref", input: "refs/heads/main", ok: false},
		{name: "branch name", input: "main", ok: false},
		{name: "empty", input: "", ok: false},
		{name: "partial", input: "1", ok: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := normalize(tc.input)
			if ok != tc.ok {
				t.Fatalf("normalize(%q) ok = %v, want %v", tc.input, ok, tc.ok)
			}
			if got != tc.want {
				t.Fatalf("normalize(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestResolveVersionExplicitWins(t *testing.T) {
	t.Setenv("FLITNIX_VERSION", "v9.9.9")
	t.Setenv("GITHUB_REF_NAME", "v1.1.1")

	got, err := resolveVersion(t.TempDir())
	if err != nil {
		t.Fatalf("resolveVersion: %v", err)
	}
	if got != "9.9.9" {
		t.Fatalf("resolveVersion = %q, want %q", got, "9.9.9")
	}
}

func TestResolveVersionRejectsInvalidExplicit(t *testing.T) {
	t.Setenv("FLITNIX_VERSION", "not-a-version")
	t.Setenv("GITHUB_REF_NAME", "")

	if _, err := resolveVersion(t.TempDir()); err == nil {
		t.Fatal("expected an error for an invalid FLITNIX_VERSION")
	}
}

func TestResolveVersionFromGitHubRef(t *testing.T) {
	t.Setenv("FLITNIX_VERSION", "")
	t.Setenv("GITHUB_REF_NAME", "v2.0.0")

	got, err := resolveVersion(t.TempDir())
	if err != nil {
		t.Fatalf("resolveVersion: %v", err)
	}
	if got != "2.0.0" {
		t.Fatalf("resolveVersion = %q, want %q", got, "2.0.0")
	}
}

func TestResolveVersionIgnoresBranchRef(t *testing.T) {
	t.Setenv("FLITNIX_VERSION", "")
	t.Setenv("GITHUB_REF_NAME", "refs/heads/main")

	got, err := resolveVersion(t.TempDir())
	if err != nil {
		t.Fatalf("resolveVersion: %v", err)
	}
	if got != "" {
		t.Fatalf("resolveVersion = %q, want empty outside a tag", got)
	}
}

func TestSyncVersionFiles(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"internal/version/version.go":               "package version\n\nvar (\n\tVersion = \"0.3.4.0\"\n)\n",
		"wails.json":                                "{\n  \"info\": {\n    \"productVersion\": \"0.3.4.0\"\n  }\n}\n",
		"frontend/package.json":                     "{\n  \"name\": \"frontend\",\n  \"version\": \"0.3.4.0\"\n}\n",
		"frontend/package-lock.json":                "{\n  \"version\": \"0.3.4.0\",\n  \"packages\": {\n    \"\": {\n      \"version\": \"0.3.4.0\"\n    },\n    \"node_modules/dep\": {\n      \"version\": \"1.2.3\"\n    }\n  }\n}\n",
		"frontend/src/App.svelte":                   "<UpdateModal currentVersion={appVersionInfo?.version || '0.3.4.0'} />\n",
		"frontend/src/components/UpdateModal.svelte": "export let currentVersion: string = '0.3.4.0';\n",
		"frontend/src/views/SettingsView.svelte":    "{appVersionInfo ? `Version ${appVersionInfo.version}` : 'Version 0.3.4.0'}\n",
		"frontend/src/locales/en.json":              "{\n  \"sidebar\": {\n    \"version\": \"v0.3.4.0\"\n  }\n}\n",
		"internal/server/assets/locales/en.json":    "{\n  \"sidebar\": {\n    \"version\": \"v0.3.4.0\"\n  }\n}\n",
		"install.sh":                                "#!/usr/bin/env sh\nDEFAULT_VERSION=\"0.3.4.0\"\n",
	}
	for rel, content := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if err := syncVersionFiles(root, "0.3.4.1"); err != nil {
		t.Fatalf("syncVersionFiles: %v", err)
	}

	for rel := range files {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		got := string(raw)
		if strings.Contains(got, "0.3.4.0") {
			t.Errorf("%s still contains old version:\n%s", rel, got)
		}
		if !strings.Contains(got, "0.3.4.1") {
			t.Errorf("%s missing new version:\n%s", rel, got)
		}
		if rel == "frontend/package-lock.json" && !strings.Contains(got, `"1.2.3"`) {
			t.Errorf("dependency version was clobbered in package-lock.json:\n%s", got)
		}
	}
}
