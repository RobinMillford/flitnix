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
