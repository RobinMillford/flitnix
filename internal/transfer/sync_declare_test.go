package transfer

import "testing"

// Sync batches publish through a per-upload Store override
// (SetUploadTargetDir), so they intentionally declare an empty receive root
// with a non-empty relative path. That pair must be accepted; otherwise every
// inbound folder sync fails at declaration before any bytes are streamed.
func TestDeclareBatchItemPreReservedSyncRelativePath(t *testing.T) {
	svc, _ := newTestService(t)
	const key = "sess-sync"

	up, err := svc.DeclareBatchItemPreReserved(key, "", "sub/report.txt", "report.txt", 12, "", "dev-1")
	if err != nil {
		t.Fatalf("sync-style declaration (empty root, relative path): %v", err)
	}
	if up.RelativePath != "sub/report.txt" {
		t.Fatalf("declared record = %+v; want preserved relative path", up)
	}
	if u, ok := svc.Get(up.ID); !ok || u.RelativePath != "sub/report.txt" {
		t.Fatalf("stored record = %+v, ok=%v", u, ok)
	}

	// The conflict policy for a sync folder must reach this record so the
	// commit path updates in place instead of creating "name (1)" duplicates.
	if err := svc.SetUploadConflictPolicy(up.ID, NormalizeConflictPolicy("overwrite")); err != nil {
		t.Fatalf("SetUploadConflictPolicy: %v", err)
	}
	st, err := NewStore(StoreConfig{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetUploadTargetDir(up.ID, "folder-1", st.Dir()); err != nil {
		t.Fatalf("SetUploadTargetDir: %v", err)
	}
	u, ok := svc.Get(up.ID)
	if !ok || u.SyncFolderID != "folder-1" || u.RelativePath != "sub/report.txt" {
		t.Fatalf("sync upload record = %+v, ok=%v", u, ok)
	}

	// The genuinely inconsistent pair (root set, no relative path) stays invalid.
	if _, err := svc.DeclareBatchItemPreReserved(key, "Folder", "", "file.txt", 1, "", "dev-1"); err == nil {
		t.Fatal("expected root-without-relative-path declaration to be rejected")
	}
}
