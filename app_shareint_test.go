package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestGetFileManagerIntegrationStatus(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Setenv("HOME", t.TempDir())
	}
	app := newIsolatedApp(t)
	st := app.GetFileManagerIntegrationStatus()
	if st.Platform != runtime.GOOS {
		t.Fatalf("expected platform %q, got %q", runtime.GOOS, st.Platform)
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		if !st.Supported {
			t.Fatalf("expected Supported=true on %s, got %+v", runtime.GOOS, st)
		}
	}
}

func TestHandleExternalShareAddedHeadless(t *testing.T) {
	app := newIsolatedApp(t)
	app.startup(context.Background())

	dir := t.TempDir()
	f := filepath.Join(dir, "share_me.txt")
	if err := os.WriteFile(f, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Empty views should be a safe no-op.
	app.handleExternalShareAdded(nil, nil)

	views, err := app.AddDroppedSources([]string{f})
	if err != nil {
		t.Fatalf("AddDroppedSources: %v", err)
	}
	if len(views) != 1 {
		t.Fatalf("expected 1 view, got %d", len(views))
	}

	// Headless context (no "frontend" value) must not emit Wails events or auto-start a server.
	app.handleExternalShareAdded(views, nil)
	if got := app.sessions.Len(); got != 0 {
		t.Fatalf("expected no session started in headless mode, got %d", got)
	}
}
