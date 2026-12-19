package server

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itsyamin/flitnix/internal/session"
	"github.com/itsyamin/flitnix/internal/transfer"
)

// TestPredictArchiveSizeMatchesWireBytes verifies over a real HTTP/1.1 server
// that predictArchiveSize produces the exact Content-Length emitted by
// writeArchive across empty files, files with/without ModTime, empty dirs,
// unicode names, spaces, and multiple entries, and that real extractors pass.
func TestPredictArchiveSizeMatchesWireBytes(t *testing.T) {
	live := newLiveEnv(t)
	tok := live.token()
	root := filepath.Join(t.TempDir(), "Mixed Archive Set")
	writeTree(t, root, map[string]string{
		"empty.txt":                   "",
		"notes with spaces.txt":       strings.Repeat("hello zip world!\n", 50),
		"nested/café 日本語.bin":       strings.Repeat("\x00\x01\x02\x03\xfe\xff", 200),
		"nested/deep/large-ish.dat":   strings.Repeat("FLITNIX-FAST-STREAMING-", 20000),
		"already-a-zip-inside.zip":    "PK\x03\x04fake-inner-zip-bytes",
	})
	if err := os.MkdirAll(filepath.Join(root, "empty-dir"), 0o700); err != nil {
		t.Fatal(err)
	}

	source, err := live.reg.AddFolder(root, "")
	if err != nil {
		t.Fatal(err)
	}

	g, cookie := live.grantFor(tok, source.ID)
	if !g.Archive {
		t.Fatal("expected archive grant")
	}

	// Verify HEAD returns the same exact Content-Length via continuation? No,
	// first GET redeems the grant and receives the exact Content-Length.
	resp, err := live.get(g, cookie)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if tr := resp.Header.Get("Trailer"); tr != "" {
		t.Fatalf("unexpected Trailer %q with Content-Length", tr)
	}
	if resp.ContentLength <= 0 {
		t.Fatalf("expected positive Content-Length on streaming zip.Store archive, got %d", resp.ContentLength)
	}

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read zip body: %v", err)
	}
	if int64(len(data)) != resp.ContentLength {
		t.Fatalf("wire byte count = %d, Content-Length = %d", len(data), resp.ContentLength)
	}

	// Verify Go's archive/zip reader validates every entry CRC.
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("zip.NewReader failed: %v", err)
	}
	for _, f := range zr.File {
		rc, oerr := f.Open()
		if oerr != nil {
			t.Fatalf("open %q: %v", f.Name, oerr)
		}
		_, rerr := io.Copy(io.Discard, rc)
		_ = rc.Close()
		if rerr != nil {
			t.Fatalf("read/CRC %q: %v", f.Name, rerr)
		}
	}

	// Verify system unzip extractor if installed.
	if unzipBin, lerr := exec.LookPath("unzip"); lerr == nil {
		zipPath := filepath.Join(t.TempDir(), "downloaded.zip")
		if err := os.WriteFile(zipPath, data, 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command(unzipBin, "-t", zipPath).CombinedOutput()
		if err != nil {
			t.Fatalf("unzip -t failed: %v\n%s", err, string(out))
		}
	}

	// Progress endpoint must report completed with matching SHA-256.
	sum := sha256.Sum256(data)
	wantHex := hex.EncodeToString(sum[:])
	live.waitIdle(tok)
	code, p := live.progress(tok, g.ProgressID)
	if code != http.StatusOK || p["state"] != "completed" || p["sha256"] != wantHex {
		t.Fatalf("progress = %d %v, want completed with sha256=%s", code, p, wantHex)
	}
}

// TestPredictArchiveSizeMatchesZeroAndSetModTime ensures predictArchiveSize
// matches writeArchive byte-for-byte even when an entry's ModTime is zero.
func TestPredictArchiveSizeMatchesZeroAndSetModTime(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sample.txt")
	content := []byte("exact length check")
	if err := os.WriteFile(p, content, 0o600); err != nil {
		t.Fatal(err)
	}
	entries := []archiveEntry{
		{Name: "zero-mod.txt", Path: p, Size: int64(len(content)), ModTime: time.Time{}},
		{Name: "set-mod.txt", Path: p, Size: int64(len(content)), ModTime: time.Unix(1700000000, 0).Truncate(2 * time.Second)},
		{Name: "empty-dir/", Dir: true, ModTime: time.Unix(0, 0)},
		{Name: "empty-dir-zero/", Dir: true, ModTime: time.Time{}},
	}
	want := predictArchiveSize(entries)
	var buf bytes.Buffer
	grant := downloadGrant{Entries: entries}
	if err := writeArchive(t.Context(), &buf, grant, nil); err != nil {
		t.Fatalf("writeArchive: %v", err)
	}
	if int64(buf.Len()) != want {
		t.Fatalf("writeArchive len = %d, predictArchiveSize = %d", buf.Len(), want)
	}
}

// TestPredictArchiveSizeZip64BoundaryMath validates the exact 32-bit vs 64-bit
// data-descriptor (> uint32max) and central-directory (>= uint32max) thresholds.
func TestPredictArchiveSizeZip64BoundaryMath(t *testing.T) {
	const u32 uint64 = 0xffffffff
	// Entry of size exactly uint32max:
	// - data descriptor stays 16 bytes (archive/zip checks > uint32max)
	// - CD extra adds Zip64 field (4 + 8 + 8 = 20 bytes; Writer.Close checks >= uint32max)
	// - Zip64 EOCD (56) + Locator (20) are emitted because usedZip64 is true
	eExact := archiveEntry{Name: "a", Size: int64(u32)}
	gotExact := predictArchiveSize([]archiveEntry{eExact})
	wantExact := int64((30 + 1) + u32 + 16 + (46 + 1 + 20) + 56 + 20 + 22)
	if gotExact != wantExact {
		t.Fatalf("exact u32max size = %d, want %d", gotExact, wantExact)
	}

	// Entry of size uint32max + 1:
	// - data descriptor becomes 24 bytes
	eOver := archiveEntry{Name: "a", Size: int64(u32 + 1)}
	gotOver := predictArchiveSize([]archiveEntry{eOver})
	wantOver := int64((30 + 1) + (u32 + 1) + 24 + (46 + 1 + 20) + 56 + 20 + 22)
	if gotOver != wantOver {
		t.Fatalf("u32max+1 size = %d, want %d", gotOver, wantOver)
	}
}

// TestArchiveSameSizeInPlaceMutationAborts verifies that a file modified in-place
// with identical byte length inside a streamed ZIP triggers abortResponse instead
// of silently sealing torn bytes into the archive.
func TestArchiveSameSizeInPlaceMutationAborts(t *testing.T) {
	env := newTestEnv(t)
	tok := env.token()
	root := filepath.Join(t.TempDir(), "SameSize")
	target := filepath.Join(root, "data.bin")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	orig := bytes.Repeat([]byte("A"), 512*1024)
	if err := os.WriteFile(target, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	source, err := env.reg.AddFolder(root, "")
	if err != nil {
		t.Fatal(err)
	}
	g, cookie := env.grantFor(tok, source.ID)

	// Overwrite with exact same size and explicitly advance mtime.
	replaced := bytes.Repeat([]byte("B"), 512*1024)
	future := time.Now().Add(5 * time.Second).Truncate(time.Second)

	grantObj := env.srv.grants.grants[extractGrantID(g.DownloadURL)]
	entry := grantObj.Entries[0]
	f, info, err := openTrustedSource(entry.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	snap := captureFileSnapshot(f, entry.Path, info)

	// Mutate after snapshot capture.
	if err := os.WriteFile(target, replaced, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(target, future, future); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	h := &zip.FileHeader{Name: entry.Name, Method: zip.Store}
	part, err := zw.CreateHeader(h)
	if err != nil {
		t.Fatal(err)
	}
	src := &guardedReader{r: io.LimitReader(f, entry.Size), f: f, snap: snap, ctx: t.Context()}
	_, copyErr := io.CopyBuffer(part, src, make([]byte, 256*1024))
	if copyErr == nil {
		t.Fatal("expected errSourceChanged on same-size in-place mutation during ZIP streaming")
	}
	_ = cookie
}

// TestRangePartialReadDoesNotCompleteDownload verifies that fetching only the
// last byte of a file via Range does NOT consume download quota or mark the
// download completed.
func TestRangePartialReadDoesNotCompleteDownload(t *testing.T) {
	mockImmutable(t)
	env := newTestEnv(t)
	sess, err := env.sess.CreateWithPolicy(session.PolicyOptions{MaxDownloads: 1})
	if err != nil {
		t.Fatal(err)
	}
	tok := sess.Token()

	content := []byte("0123456789ABCDEF")
	sum := sha256.Sum256(content)
	sumHex := hex.EncodeToString(sum[:])
	p := filepath.Join(t.TempDir(), "quota.bin")
	if err := os.WriteFile(p, content, 0o600); err != nil {
		t.Fatal(err)
	}
	sf, err := env.reg.AddImmutable(p, "quota.bin", "", sumHex)
	if err != nil {
		t.Fatal(err)
	}

	// Direct endpoint: Range request for just the final byte.
	req := httptest.NewRequest(http.MethodGet, "/api/files/"+sf.ID+"/download", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", len(content)-1, len(content)-1))
	rec := httptest.NewRecorder()
	env.srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("status = %d, want 206", rec.Code)
	}
	if _, comp, rem := sess.DownloadQuotaStats(); comp != 0 || rem != 1 {
		t.Fatalf("partial tail Range consumed quota: completed=%d remaining=%d", comp, rem)
	}
}

// TestParallelResumablePatchChunksSucceed sends two files concurrently via
// resumable PATCH with X-Flitnix-Stream: parallel and verifies both complete
// without spurious 409 queue_busy errors and with exact SHA-256 verification.
func TestParallelResumablePatchChunksSucceed(t *testing.T) {
	env := newTestEnv(t)
	tok := env.token()
	ts := httptest.NewServer(env.srv.Handler())
	defer ts.Close()

	dataA := bytes.Repeat([]byte("ALPHA-"), 1024)
	dataB := bytes.Repeat([]byte("BRAVO-"), 1024)
	manifest := transfer.BatchManifest{
		Direction: transfer.DirectionPhoneToDesktop,
		Kind:      transfer.BatchKindFiles,
		Items: []transfer.ManifestItem{
			{DisplayName: "alpha.bin", Size: int64(len(dataA))},
			{DisplayName: "bravo.bin", Size: int64(len(dataB))},
		},
	}
	mBody, _ := json.Marshal(manifest)
	createRec := env.do(http.MethodPost, "/api/batches", tok, mBody)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("create batch = %d %s", createRec.Code, createRec.Body.String())
	}
	var batch transfer.BatchView
	decodeBody(t, createRec, &batch)

	sess, _ := env.sess.Validate(tok)
	var contentIDs []string
	for _, it := range batch.Items {
		cid, err := env.coord.ItemContentID(sess.Key(), batch.ID, it.ID)
		if err != nil {
			t.Fatal(err)
		}
		contentIDs = append(contentIDs, cid)
	}
	if err := env.trans.DecideBatchItems(contentIDs, true); err != nil {
		t.Fatal(err)
	}
	if _, err := env.coord.ApproveBatch(sess.Key(), batch.ID); err != nil {
		t.Fatal(err)
	}

	payloads := [][]byte{dataA, dataB}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := range payloads {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			url := fmt.Sprintf("%s/api/batches/%s/items/%s/content", ts.URL, batch.ID, batch.Items[idx].ID)
			req, _ := http.NewRequest(http.MethodPatch, url, bytes.NewReader(payloads[idx]))
			req.Header.Set("Authorization", "Bearer "+tok)
			req.Header.Set("Content-Type", "application/offset+octet-stream")
			req.Header.Set("Upload-Offset", "0")
			req.Header.Set("X-Flitnix-Stream", "parallel")
			req.ContentLength = int64(len(payloads[idx]))
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				errs <- err
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				b, _ := io.ReadAll(resp.Body)
				errs <- fmt.Errorf("item %d PATCH status=%d body=%s", idx, resp.StatusCode, string(b))
				return
			}
			var res struct {
				Written int64  `json:"written"`
				SHA256  string `json:"sha256"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
				errs <- err
				return
			}
			wantSum := sha256.Sum256(payloads[idx])
			if res.Written != int64(len(payloads[idx])) || res.SHA256 != hex.EncodeToString(wantSum[:]) {
				errs <- fmt.Errorf("item %d integrity mismatch: got %+v", idx, res)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

// TestDirectFileDownloadWireFraming verifies real HTTP/1.1 framing on both
// small (<= 1 MiB) and large (> 1 MiB) direct file downloads.
func TestDirectFileDownloadWireFraming(t *testing.T) {
	live := newLiveEnv(t)
	tok := live.token()
	for _, tc := range []struct {
		name string
		size int
	}{
		{"small.bin", 64 * 1024},
		{"large.bin", 2 * 1024 * 1024},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := bytes.Repeat([]byte("Z"), tc.size)
			sf := live.shareFile(t.TempDir(), tc.name, data)
			req, _ := http.NewRequest(http.MethodGet, live.ts.URL+"/api/files/"+sf.ID+"/download", nil)
			req.Header.Set("Authorization", "Bearer "+tok)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d", resp.StatusCode)
			}
			if got := resp.Header.Get("Content-Length"); got != strconv.Itoa(tc.size) {
				t.Fatalf("Content-Length = %q, want %d", got, tc.size)
			}
			if tr := resp.Header.Get("Trailer"); tr != "" {
				t.Fatalf("illegal Trailer %q alongside Content-Length", tr)
			}
			body, err := io.ReadAll(resp.Body)
			if err != nil || len(body) != tc.size {
				t.Fatalf("read len=%d err=%v, want %d", len(body), err, tc.size)
			}
			sum := sha256.Sum256(data)
			wantHex := hex.EncodeToString(sum[:])
			if tc.size <= 1<<20 {
				gotHex, err := transfer.ParseContentDigest(resp.Header.Get("Content-Digest"))
				if err != nil || gotHex != wantHex {
					t.Fatalf("small Content-Digest = %q err=%v, want %s", gotHex, err, wantHex)
				}
			}
		})
	}
}
