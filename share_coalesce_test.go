package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestShareBatchCoalescerMergesRapidInvocationsIntoOneBatch(t *testing.T) {
	var mu sync.Mutex
	var batches [][]string
	done := make(chan struct{}, 4)

	c := newShareBatchCoalescer(40*time.Millisecond, func(paths []string) {
		mu.Lock()
		batches = append(batches, paths)
		mu.Unlock()
		select {
		case done <- struct{}{}:
		default:
		}
	})
	defer c.Close()

	// Simulate 10 rapid Windows Explorer / macOS Finder single-file invocations
	// including duplicate entries.
	for i := 0; i < 10; i++ {
		p := fmt.Sprintf("/tmp/share-%02d.txt", i)
		c.Enqueue([]string{p})
		if i == 3 {
			c.Enqueue([]string{p}) // duplicate within same burst
		}
		time.Sleep(2 * time.Millisecond)
	}

	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for coalesced batch flush")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(batches) != 1 {
		t.Fatalf("expected 1 coalesced batch, got %d batches (%v)", len(batches), batches)
	}
	if len(batches[0]) != 10 {
		t.Fatalf("expected 10 unique paths in batch, got %d", len(batches[0]))
	}
}

func TestAppOnSecondInstanceCoalescesMultiFileSelection(t *testing.T) {
	dir := t.TempDir()
	var files []string
	for i := 0; i < 5; i++ {
		fp := filepath.Join(dir, fmt.Sprintf("img-%d.png", i))
		if err := os.WriteFile(fp, []byte("png"), 0o600); err != nil {
			t.Fatal(err)
		}
		files = append(files, fp)
	}

	app, err := NewApp()
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	defer app.shutdown(context.Background())
	app.startupMu.Lock()
	app.startupDone = true
	app.startupMu.Unlock()

	var logs []string
	// Verify ExtractSharePaths validates safe paths and skips flags/unknowns.
	norm := ExtractSharePaths(append([]string{"--flag"}, files...), "", func(raw string, err error) {
		logs = append(logs, raw)
	})
	if len(norm) != 5 {
		t.Fatalf("ExtractSharePaths returned %d paths, want 5", len(norm))
	}

	for _, fp := range files {
		app.onMacFileOpen(fp)
	}
	time.Sleep(450 * time.Millisecond)

	shared := app.ListSharedFiles()
	sources := app.ListSharedSources()
	if len(shared)+len(sources) < 5 {
		t.Fatalf("expected >=5 coalesced shared items, got shared=%d sources=%d", len(shared), len(sources))
	}
}
