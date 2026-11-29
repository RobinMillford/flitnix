package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/itsyamin/flitnix/internal/session"
	"github.com/itsyamin/flitnix/internal/transfer"
)

func TestBatchPreflightAndSkipIdentical(t *testing.T) {
	dir := t.TempDir()
	recvDir := filepath.Join(dir, "recv")
	if err := os.MkdirAll(recvDir, 0o700); err != nil {
		t.Fatal(err)
	}
	existing := []byte("already-present-bytes")
	if err := os.WriteFile(filepath.Join(recvDir, "photo.jpg"), existing, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(existing)
	existingSHA := hex.EncodeToString(sum[:])

	sessMgr := session.NewManager(session.Config{})
	store, _ := transfer.NewStore(transfer.StoreConfig{Dir: recvDir})
	transfers := transfer.NewService(transfer.Config{Store: store})
	transfers.SetConflictPolicy(transfer.ConflictSkipIdentical)
	coord := transfer.NewCoordinator(transfer.CoordinatorConfig{})

	srv := New(Config{
		Services: &Services{
			Sessions:    sessMgr,
			Transfers:   transfers,
			Coordinator: coord,
			Registry:    transfer.NewRegistry(),
			Downloads:   transfer.NewDownloadRegistry(),
		},
	})
	sess, _ := sessMgr.Create()
	token := sess.Token()

	// 1. Preflight detects identical file
	preBody, _ := json.Marshal(map[string]any{
		"kind": "files",
		"items": []map[string]any{
			{"displayName": "photo.jpg", "size": len(existing), "sha256": existingSHA},
			{"displayName": "new.jpg", "size": 10, "sha256": existingSHA},
		},
	})
	preReq := httptest.NewRequest(http.MethodPost, "/api/batches/preflight", bytes.NewReader(preBody))
	preReq.Header.Set("Authorization", "Bearer "+token)
	preRec := httptest.NewRecorder()
	srv.handler.ServeHTTP(preRec, preReq)
	if preRec.Code != http.StatusOK {
		t.Fatalf("preflight failed: %d %s", preRec.Code, preRec.Body.String())
	}
	var preOut struct {
		Policy     string `json:"policy"`
		Duplicates []struct {
			Index     int  `json:"index"`
			Identical bool `json:"identical"`
		} `json:"duplicates"`
	}
	_ = json.Unmarshal(preRec.Body.Bytes(), &preOut)
	if preOut.Policy != "skip_identical" || len(preOut.Duplicates) != 1 || !preOut.Duplicates[0].Identical {
		t.Fatalf("unexpected preflight output: %+v", preOut)
	}

	// 2. Create batch with identical file -> immediately marked skipped & batch completed
	batchBody, _ := json.Marshal(transfer.BatchManifest{
		Direction:      transfer.DirectionPhoneToDesktop,
		Kind:           transfer.BatchKindFiles,
		ConflictPolicy: "overwrite", // client must not escalate to overwrite!
		Items: []transfer.ManifestItem{
			{DisplayName: "photo.jpg", Size: int64(len(existing)), SHA256: existingSHA},
		},
	})
	bReq := httptest.NewRequest(http.MethodPost, "/api/batches", bytes.NewReader(batchBody))
	bReq.Header.Set("Authorization", "Bearer "+token)
	bRec := httptest.NewRecorder()
	srv.handler.ServeHTTP(bRec, bReq)
	if bRec.Code != http.StatusCreated {
		t.Fatalf("batch create failed: %d %s", bRec.Code, bRec.Body.String())
	}
	var batchOut transfer.BatchView
	_ = json.Unmarshal(bRec.Body.Bytes(), &batchOut)
	if batchOut.ConflictPolicy != transfer.ConflictSkipIdentical {
		t.Fatalf("expected host policy skip_identical (no client escalation), got %q", batchOut.ConflictPolicy)
	}
	if batchOut.State != transfer.BatchStateCompleted || batchOut.SkippedCount != 1 || batchOut.Items[0].State != transfer.ItemStateSkipped {
		t.Fatalf("expected skipped completed batch, got %+v", batchOut)
	}
}
