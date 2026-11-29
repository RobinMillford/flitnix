package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/itsyamin/flitnix/internal/transfer"
)

func TestBandwidthLimitThrottlesAndRespectsLowSpeedStall(t *testing.T) {
	env := newTestEnv(t)
	// Simulate 512 KB/s limit with a tight base stall; effectiveStall scales cleanly
	// so throttling never triggers false stall disconnects.
	const bps = 512 * 1024
	env.srv.Handler()
	// Configure bandwidth directly on a fresh server with Bandwidth wired into Services.
	bw := transfer.NewBandwidthController(bps, bps)
	srv := New(Config{
		ListenAddr:    "127.0.0.1:0",
		TransferStall: 2 * time.Second,
		Services: &Services{
			Sessions:    env.sess,
			Transfers:   env.trans,
			Coordinator: env.coord,
			Registry:    env.reg,
			Downloads:   env.dls,
			Bandwidth:   bw,
		},
	})
	tok := env.token()

	// Upload 384 KiB batch item under 512 KB/s limit.
	size := int64(384 * 1024)
	bodyJSON, _ := json.Marshal(transfer.BatchManifest{
		Direction: transfer.DirectionPhoneToDesktop,
		Kind:      transfer.BatchKindFiles,
		Items:     []transfer.ManifestItem{{DisplayName: "throttled.bin", Size: size}},
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/batches", bytes.NewReader(bodyJSON))
	req.Header.Set("Authorization", "Bearer "+tok)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create batch = %d %s", rec.Code, rec.Body.String())
	}
	var b transfer.BatchView
	_ = json.Unmarshal(rec.Body.Bytes(), &b)
	env.approveBatch(env.tokenKey(tok), b)

	start := time.Now()
	payload := bytes.Repeat([]byte("R"), int(size))
	putRec := httptest.NewRecorder()
	putReq := httptest.NewRequest(http.MethodPut, "/api/batches/"+b.ID+"/items/"+b.Items[0].ID+"/content", bytes.NewReader(payload))
	putReq.Header.Set("Authorization", "Bearer "+tok)
	srv.Handler().ServeHTTP(putRec, putReq)
	elapsed := time.Since(start)
	if putRec.Code != http.StatusOK {
		t.Fatalf("throttled upload failed = %d %s", putRec.Code, putRec.Body.String())
	}
	if elapsed < 250*time.Millisecond {
		t.Fatalf("expected upload to pace under 512 KB/s limit, took only %s", elapsed)
	}

	// Share a 384 KiB file and verify download pacing too.
	srcPath := filepath.Join(t.TempDir(), "dl.bin")
	if err := os.WriteFile(srcPath, payload, 0o600); err != nil {
		t.Fatal(err)
	}
	sf, err := env.reg.Add(srcPath, "dl.bin", "")
	if err != nil {
		t.Fatal(err)
	}
	dlStart := time.Now()
	dlRec := httptest.NewRecorder()
	dlReq := httptest.NewRequest(http.MethodGet, "/api/files/"+sf.ID+"/download", nil)
	dlReq.Header.Set("Authorization", "Bearer "+tok)
	srv.Handler().ServeHTTP(dlRec, dlReq)
	dlElapsed := time.Since(dlStart)
	if dlRec.Code != http.StatusOK {
		t.Fatalf("throttled download failed = %d", dlRec.Code)
	}
	got, _ := io.ReadAll(dlRec.Body)
	if len(got) != len(payload) {
		t.Fatalf("downloaded %d bytes, want %d", len(got), len(payload))
	}
	if dlElapsed < 250*time.Millisecond {
		t.Fatalf("expected download to pace under 512 KB/s limit, took only %s", dlElapsed)
	}
}
