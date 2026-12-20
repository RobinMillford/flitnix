package server

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestResumedDownloadMarksCompletedOnlyAtEOF(t *testing.T) {
	t.Run("mutable_tier2", func(t *testing.T) {
		runResumedDownloadCompletionTest(t, false)
	})
	t.Run("immutable_tier1", func(t *testing.T) {
		mockImmutable(t)
		runResumedDownloadCompletionTest(t, true)
	})
}

func runResumedDownloadCompletionTest(t *testing.T, immutable bool) {
	t.Helper()
	env := newTestEnv(t)
	tok := env.token()

	payload := make([]byte, 256*1024)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sum[:])

	p := filepath.Join(t.TempDir(), "movie.bin")
	if err := os.WriteFile(p, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	var sourceID string
	if immutable {
		sf, err := env.reg.AddImmutable(p, "movie.bin", "", sumHex)
		if err != nil {
			t.Fatal(err)
		}
		sourceID = sf.ID
	} else {
		sf, err := env.reg.Add(p, "movie.bin", "")
		if err != nil {
			t.Fatal(err)
		}
		sourceID = sf.ID
	}

	g, initialCookie := env.grantFor(tok, sourceID)
	grantID := extractGrantID(g.DownloadURL)

	// Initial GET redeems grant and issues the continuation cookie.
	initReq := httptest.NewRequest(http.MethodGet, g.DownloadURL, nil)
	initReq.AddCookie(initialCookie)
	initRec := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(initRec, initReq)
	if initRec.Code != http.StatusOK {
		t.Fatalf("initial GET status=%d body=%s", initRec.Code, initRec.Body.String())
	}
	contCookie := extractContinuationCookie(t, initRec, grantID)

	// Helper to fetch /api/download-progress/{id}.
	getProgressState := func() (state, sha string) {
		req := httptest.NewRequest(http.MethodGet, "/api/download-progress/"+g.ProgressID, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		env.srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("progress GET status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out struct {
			State  string `json:"state"`
			SHA256 string `json:"sha256"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.State, out.SHA256
	}

	// Simulate an interrupted download in progress so we can verify Range completion transitions.
	env.srv.grants.mu.Lock()
	if prog := env.srv.grants.progress[g.ProgressID]; prog != nil {
		prog.mu.Lock()
		prog.State = progressTransferring
		prog.Processed = 0
		prog.SHA256 = ""
		prog.mu.Unlock()
	}
	env.srv.grants.mu.Unlock()

	// Partial prefix Range (bytes=0-1023) MUST NOT mark the download completed.
	prefixReq := httptest.NewRequest(http.MethodGet, g.DownloadURL, nil)
	prefixReq.AddCookie(contCookie)
	prefixReq.Header.Set("Range", "bytes=0-1023")
	prefixRec := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(prefixRec, prefixReq)
	if prefixRec.Code != http.StatusPartialContent {
		t.Fatalf("prefix range status=%d body=%s", prefixRec.Code, prefixRec.Body.String())
	}
	if st, _ := getProgressState(); st == progressCompleted {
		t.Fatalf("partial prefix range must not mark completed (got %q)", st)
	}

	// Resumed tail Range (bytes=100000-) reaching EOF MUST return exact tail and mark completed.
	resumeOffset := int64(100000)
	resReq := httptest.NewRequest(http.MethodGet, g.DownloadURL, nil)
	resReq.AddCookie(contCookie)
	resReq.Header.Set("Range", "bytes="+strconv.FormatInt(resumeOffset, 10)+"-")
	resRec := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(resRec, resReq)
	if resRec.Code != http.StatusPartialContent {
		t.Fatalf("resume range status=%d body=%s", resRec.Code, resRec.Body.String())
	}
	tail, err := io.ReadAll(resRec.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(tail, payload[resumeOffset:]) {
		t.Fatalf("resumed tail mismatch: got %d bytes, want %d", len(tail), len(payload)-int(resumeOffset))
	}
	st, gotSHA := getProgressState()
	if st != progressCompleted {
		t.Fatalf("resumed download reaching EOF must mark completed, got %q", st)
	}
	if immutable && gotSHA != sumHex {
		t.Fatalf("immutable resumed download digest = %q, want %q", gotSHA, sumHex)
	}
}
