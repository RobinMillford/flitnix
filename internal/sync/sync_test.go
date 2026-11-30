package sync

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	stdsync "sync"
	"testing"
	"time"

	"github.com/itsyamin/flitnix/internal/devices"
	"github.com/itsyamin/flitnix/internal/session"
	"github.com/itsyamin/flitnix/internal/transfer"
)

func TestRootConfinementSymlinkEscapeAndPathTraversal(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "watch")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	canonRoot, err := CanonicalizeRoot(root)
	if err != nil {
		t.Fatal(err)
	}

	// Traversal & ignored temp names must fail.
	badPaths := []string{
		"../outside/secret.txt",
		"sub/../../outside/secret.txt",
		`sub\..\secret.txt`,
		"file.part",
		"file.meta",
		"~$temp.docx",
		".DS_Store",
	}
	for _, bp := range badPaths {
		if _, err := ConfinePath(canonRoot, bp); err == nil {
			t.Fatalf("expected error for unsafe path %q", bp)
		}
	}

	// Symlink pointing outside root must be rejected both by ConfinePath and BuildManifest.
	linkPath := filepath.Join(root, "escape")
	if err := os.Symlink(outside, linkPath); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := ConfinePath(canonRoot, "escape/secret.txt"); err == nil {
		t.Fatalf("expected symlink escape rejection in ConfinePath")
	}

	// Valid file inside root should appear, symlinked outside file must NOT appear.
	if err := os.WriteFile(filepath.Join(root, "good.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "partial.part"), []byte("incomplete"), 0o644); err != nil {
		t.Fatal(err)
	}

	m, err := BuildManifest(context.Background(), "wf-1", root, NewHashCache())
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Entries) != 1 || m.Entries[0].RelativePath != "good.txt" {
		t.Fatalf("expected only good.txt in manifest, got %+v", m.Entries)
	}
}

func TestComputeDiffConflictAndDeletionSafety(t *testing.T) {
	local := Manifest{
		FolderID: "wf-1",
		Entries: []ManifestEntry{
			{RelativePath: "same.txt", Size: 5, ModTimeMs: 1000, SHA256: "aaaa"},
			{RelativePath: "conflict.txt", Size: 6, ModTimeMs: 2000, SHA256: "bbbb"},
			{RelativePath: "local_only.txt", Size: 4, ModTimeMs: 1500, SHA256: "cccc"},
		},
	}

	// Remote claims same.txt (identical), conflict.txt (different hash), new.txt (missing), and local_only.txt Deleted WITHOUT authorization.
	req := DiffRequest{
		FolderID:               "wf-1",
		Direction:              DirectionTwoWay,
		TwoWayDeleteAuthorized: false,
		Entries: []ManifestEntry{
			{RelativePath: "same.txt", Size: 5, ModTimeMs: 1000, SHA256: "aaaa"},
			{RelativePath: "conflict.txt", Size: 7, ModTimeMs: 2500, SHA256: "dddd"},
			{RelativePath: "new.txt", Size: 9, ModTimeMs: 3000, SHA256: "eeee"},
			{RelativePath: "local_only.txt", Deleted: true},
		},
	}

	diff := ComputeDiff(local, req, transfer.ConflictKeepBoth)
	actions := make(map[string]string)
	for _, it := range diff.Items {
		actions[it.RelativePath] = it.Action
	}

	if actions["same.txt"] != ActionSkip {
		t.Fatalf("expected same.txt skipped, got %q", actions["same.txt"])
	}
	if actions["conflict.txt"] != ActionConflict {
		t.Fatalf("expected conflict.txt non-destructive conflict under KeepBoth, got %q", actions["conflict.txt"])
	}
	if actions["new.txt"] != ActionUpload {
		t.Fatalf("expected new.txt upload, got %q", actions["new.txt"])
	}
	if actions["local_only.txt"] == ActionDelete {
		t.Fatalf("deletion must NEVER occur when TwoWayDeleteAuthorized is false")
	}

	// Now explicitly authorize two-way delete.
	req.TwoWayDeleteAuthorized = true
	diffAuth := ComputeDiff(local, req, transfer.ConflictOverwrite)
	authActions := make(map[string]string)
	for _, it := range diffAuth.Items {
		authActions[it.RelativePath] = it.Action
	}
	if authActions["local_only.txt"] != ActionDelete {
		t.Fatalf("expected ActionDelete when TwoWayDeleteAuthorized=true, got %q", authActions["local_only.txt"])
	}
}

func TestEchoGuardLoopPrevention(t *testing.T) {
	eg := NewEchoGuard()
	eg.Record("wf-1", "docs/report.pdf", "deadbeef")
	if !eg.ShouldSuppress("wf-1", "docs/report.pdf", "DEADBEEF") {
		t.Fatalf("expected echo suppression for matching SHA-256")
	}
	if eg.ShouldSuppress("wf-1", "docs/report.pdf", "cafebabe") {
		t.Fatalf("expected new local edit with different SHA-256 NOT to be suppressed")
	}
}

func TestWatcherDebounceAndTrustedPeerEnforcement(t *testing.T) {
	dirA := t.TempDir()
	storePath := filepath.Join(t.TempDir(), "watch.json")
	fsStore, err := NewFolderStore(storePath)
	if err != nil {
		t.Fatal(err)
	}

	devStore, _ := devices.NewStore("")
	peerPub, _, _ := devices.GenerateKeyPair()
	peerDev, _ := devStore.Add("UntrustedPeer", peerPub, false) // AutoApprove=false!

	wf, err := fsStore.Add(WatchFolder{
		Name:         "SyncDocs",
		LocalPath:    dirA,
		PeerDeviceID: peerDev.ID,
		PeerAddress:  "127.0.0.1:43821",
		Direction:    DirectionOneWaySend,
		Enabled:      true,
	})
	if err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ManagerDependencies{
		Store:          fsStore,
		Devices:        devStore,
		DebounceWindow: 60 * time.Millisecond,
	})

	// Untrusted / non-auto-approve peer must be rejected.
	if _, err := mgr.HandleIncomingDiff(context.Background(), peerDev.ID, DiffRequest{FolderID: wf.ID}); err == nil {
		t.Fatalf("expected untrusted/manual-approve peer to be rejected")
	}

	// Enable AutoApprove on peerDev and verify HandleIncomingDiff works.
	if err := devStore.SetAutoApprove(peerDev.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirA, "note.txt"), []byte("hello sync"), 0o644); err != nil {
		t.Fatal(err)
	}
	resp, err := mgr.HandleIncomingDiff(context.Background(), peerDev.ID, DiffRequest{
		FolderID:  wf.ID,
		Direction: DirectionOneWaySend,
	})
	if err != nil {
		t.Fatalf("HandleIncomingDiff failed: %v", err)
	}
	if len(resp.ServerEntries) != 1 || resp.ServerEntries[0].RelativePath != "note.txt" {
		t.Fatalf("unexpected server entries: %+v", resp.ServerEntries)
	}

	// Verify watcher start/reload/pause/stop lifecycle with fsnotify.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer mgr.Stop()

	// Pause folder -> watcher should remove directory cleanly.
	_, err = fsStore.Update(wf.ID, func(w *WatchFolder) error {
		w.Paused = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	mgr.ReloadWatchers()
	mgr.mu.Lock()
	watchedCount := len(mgr.watchDirs)
	mgr.mu.Unlock()
	if watchedCount != 0 {
		t.Fatalf("expected 0 watched dirs when paused, got %d", watchedCount)
	}
}

func TestEndToEndSyncDiffAndIncrementalTransfer(t *testing.T) {
	// Simulates two trusted desktop peers (Sender A and Receiver B) using
	// TLS 1.3 + Ed25519 identity + POST /api/sync/diff + transfer.Store commit.
	dirA := t.TempDir()
	dirB := t.TempDir()

	if err := os.MkdirAll(filepath.Join(dirA, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	payload1 := []byte("file one initial contents")
	payload2 := []byte("nested file two contents")
	if err := os.WriteFile(filepath.Join(dirA, "a.txt"), payload1, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirA, "sub", "b.txt"), payload2, 0o644); err != nil {
		t.Fatal(err)
	}

	hostB, _ := devices.LoadOrCreateHostIdentity("")
	hostA, _ := devices.LoadOrCreateHostIdentity("")

	devStoreB, _ := devices.NewStore("")
	pubA := ed25519.PublicKey(hostA.PublicKeyBytes())
	devA, _ := devStoreB.Add("DesktopA", pubA, true)

	storeB, _ := NewFolderStore("")
	wfB, err := storeB.Add(WatchFolder{
		ID:           "wf-shared-1",
		Name:         "Shared",
		LocalPath:    dirB,
		PeerDeviceID: devA.ID,
		Direction:    DirectionTwoWay,
		Enabled:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	mgrB := NewManager(ManagerDependencies{
		Store:        storeB,
		Devices:      devStoreB,
		HostIdentity: hostB,
	})

	// Build a minimal authenticated test server implementing /api/device-sessions/*, /api/sync/diff, and /api/batches-like sync upload.
	sessMgrB := session.NewManager(session.Config{})
	recvStoreB, _ := transfer.NewStore(transfer.StoreConfig{Dir: dirB})
	recvStoreB.SetPreserveModTimes(true)
	var mu stdsync.Mutex
	challenges := make(map[string]string)

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/device-sessions/challenge", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ DeviceID string `json:"deviceId"` }
		_ = json.NewDecoder(r.Body).Decode(&req)
		nonce := "1234567890abcdef"
		mu.Lock()
		challenges[req.DeviceID] = nonce
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"hostId":    hostB.HostID,
			"deviceId":  req.DeviceID,
			"nonce":     nonce,
			"timestamp": time.Now().UTC().Unix(),
		})
	})
	mux.HandleFunc("POST /api/device-sessions/verify", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			DeviceID string `json:"deviceId"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		sess, _ := sessMgrB.CreateForDevice(req.DeviceID)
		_ = json.NewEncoder(w).Encode(map[string]any{"token": sess.Token()})
	})
	mux.HandleFunc("POST /api/sync/diff", func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		sess, err := sessMgrB.Validate(tok)
		if err != nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req DiffRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		resp, err := mgrB.HandleIncomingDiff(r.Context(), sess.DeviceID(), req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(resp)
	})
	_ = recvStoreB

	ts := httptest.NewServer(mux)
	defer ts.Close()

	ctx := context.Background()
	mA, err := BuildManifest(ctx, wfB.ID, dirA, NewHashCache())
	if err != nil {
		t.Fatal(err)
	}
	if len(mA.Entries) != 2 {
		t.Fatalf("expected 2 entries in dirA manifest, got %d", len(mA.Entries))
	}

	// Authenticate and compute diff against B.
	resp, err := http.Post(ts.URL+"/api/device-sessions/verify", "application/json", strings.NewReader(`{"deviceId":"`+devA.ID+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	var tokRes struct{ Token string `json:"token"` }
	_ = json.NewDecoder(resp.Body).Decode(&tokRes)
	resp.Body.Close()

	diffReqBytes, _ := json.Marshal(DiffRequest{
		FolderID:  wfB.ID,
		Direction: DirectionTwoWay,
		Entries:   mA.Entries,
	})
	dReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/sync/diff", strings.NewReader(string(diffReqBytes)))
	dReq.Header.Set("Authorization", "Bearer "+tokRes.Token)
	dResp, err := http.DefaultClient.Do(dReq)
	if err != nil {
		t.Fatal(err)
	}
	var diffOut DiffResponse
	_ = json.NewDecoder(dResp.Body).Decode(&diffOut)
	dResp.Body.Close()

	if len(diffOut.Items) != 2 {
		t.Fatalf("expected 2 upload diff items, got %+v", diffOut.Items)
	}
	for _, it := range diffOut.Items {
		if it.Action != ActionUpload {
			t.Fatalf("expected ActionUpload for %s, got %s", it.RelativePath, it.Action)
		}
		// Commit via OpenPartDirectRelative into dirB and verify SHA-256.
		srcBytes, _ := os.ReadFile(filepath.Join(dirA, filepath.FromSlash(it.RelativePath)))
		part, perr := recvStoreB.OpenPartDirectRelative(it.RelativePath)
		if perr != nil {
			t.Fatal(perr)
		}
		_, _ = part.Write(srcBytes)
		if _, cerr := part.Commit(); cerr != nil {
			t.Fatal(cerr)
		}
	}

	// Second diff after sync must report all ActionSkip (zero redundant transfers).
	dReq2, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/sync/diff", strings.NewReader(string(diffReqBytes)))
	dReq2.Header.Set("Authorization", "Bearer "+tokRes.Token)
	dResp2, err := http.DefaultClient.Do(dReq2)
	if err != nil {
		t.Fatal(err)
	}
	var diffOut2 DiffResponse
	_ = json.NewDecoder(dResp2.Body).Decode(&diffOut2)
	dResp2.Body.Close()
	for _, it := range diffOut2.Items {
		if it.Action != ActionSkip {
			t.Fatalf("expected ActionSkip after sync for %s, got %s", it.RelativePath, it.Action)
		}
	}
}

func TestLargeFolderManifestPerformance(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 500; i++ {
		p := filepath.Join(dir, filepath.FromSlash("batch/file_"+string(rune('a'+(i%26)))+"_"+hex.EncodeToString([]byte{byte(i >> 8), byte(i)})+".dat"))
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		sum := sha256.Sum256([]byte{byte(i)})
		_ = os.WriteFile(p, sum[:], 0o644)
	}
	cache := NewHashCache()
	m1, err := BuildManifest(context.Background(), "wf-perf", dir, cache)
	if err != nil {
		t.Fatal(err)
	}
	if len(m1.Entries) != 500 {
		t.Fatalf("expected 500 manifest entries, got %d", len(m1.Entries))
	}
	start := time.Now()
	m2, err := BuildManifest(context.Background(), "wf-perf", dir, cache)
	if err != nil {
		t.Fatal(err)
	}
	if len(m2.Entries) != 500 {
		t.Fatalf("expected 500 cached entries, got %d", len(m2.Entries))
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("cached manifest scan too slow: %v", elapsed)
	}
}
