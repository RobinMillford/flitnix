package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMobileLocalesSyncedWithFrontend(t *testing.T) {
	frontendPath := filepath.Join("..", "..", "frontend", "src", "locales", "en.json")
	frontendBytes, err := os.ReadFile(frontendPath)
	if err != nil {
		t.Fatalf("read canonical frontend locale %s: %v", frontendPath, err)
	}
	embeddedBytes, err := pageAssets.ReadFile("assets/locales/en.json")
	if err != nil {
		t.Fatalf("read embedded mobile locale: %v", err)
	}
	if !bytes.Equal(bytes.TrimSpace(frontendBytes), bytes.TrimSpace(embeddedBytes)) {
		t.Fatal("embedded assets/locales/en.json is out of sync with frontend/src/locales/en.json")
	}

	var parsed struct {
		Mobile map[string]string `json:"mobile"`
	}
	if err := json.Unmarshal(embeddedBytes, &parsed); err != nil {
		t.Fatalf("parse locale JSON: %v", err)
	}
	required := []string{"tagline", "filesTitle", "searchPlaceholder", "filterAll", "filterImages", "filterVideos", "filterDocs", "themeSystem"}
	for _, k := range required {
		if strings.TrimSpace(parsed.Mobile[k]) == "" {
			t.Errorf("missing required mobile locale key %q", k)
		}
	}
}

func TestMobileLightThemeAccentContrast(t *testing.T) {
	css, err := pageAssets.ReadFile("assets/styles.css")
	if err != nil {
		t.Fatal(err)
	}
	text := string(css)
	// Light themes use white text on accent buttons and active filter pills.
	// WCAG AA requires at least 4.5:1 for normal-size text.
	for _, color := range []string{"#0e7490", "#0f766e"} {
		if !strings.Contains(text, color) {
			t.Errorf("light theme accent %q missing from styles.css", color)
		}
	}
	if strings.Contains(text, "#0891b2") || strings.Contains(text, "#0d9488") {
		t.Error("low-contrast light accent color still present")
	}
}

func TestMobileFolderViewHidesIrrelevantToolbar(t *testing.T) {
	js, err := pageAssets.ReadFile("assets/app.js")
	if err != nil {
		t.Fatal(err)
	}
	body := string(js)
	start := strings.Index(body, "function renderFolderView()")
	if start < 0 {
		t.Fatal("renderFolderView not found")
	}
	block := body[start:]
	if end := strings.Index(block, "\n  function "); end > 0 {
		block = block[:end]
	}
	if !strings.Contains(block, "filesToolbarEl.hidden = true") {
		t.Error("folder view leaves the top-level search/filter toolbar visible but inert")
	}
}

func TestMobileThemeLocaleAndFilterAssetsServed(t *testing.T) {
	env := newTestEnv(t)

	for _, check := range []struct {
		path     string
		contains []string
	}{
		{
			path: "/",
			contains: []string{
				`id="mobile-theme-select"`,
				`id="files-toolbar"`,
				`id="files-search"`,
				`data-filter="image"`,
				`data-filter="video"`,
				`data-filter="document"`,
				`data-i18n="mobile.filesTitle"`,
			},
		},
		{
			path: "/guest",
			contains: []string{
				`id="guest-theme-select"`,
				`content="dark light"`,
				`data-i18n="mobile.guestTitle"`,
			},
		},
		{
			path: "/static/styles.css",
			contains: []string{
				`:root[data-theme="light"]`,
				`:root[data-theme="dark"]`,
				`.files-toolbar`,
				`.filter-pill[aria-pressed="true"]`,
			},
		},
		{
			path: "/static/locales/en.json",
			contains: []string{
				`"searchPlaceholder"`,
				`"filterImages"`,
			},
		},
	} {
		req := httptest.NewRequest(http.MethodGet, check.path, nil)
		rec := httptest.NewRecorder()
		env.srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", check.path, rec.Code)
		}
		body := rec.Body.String()
		for _, want := range check.contains {
			if !strings.Contains(body, want) {
				t.Errorf("GET %s missing expected token %q", check.path, want)
			}
		}
	}
}
