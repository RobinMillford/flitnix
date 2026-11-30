package server

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itsyamin/flitnix/internal/preview"
	"github.com/itsyamin/flitnix/internal/session"
	"github.com/itsyamin/flitnix/internal/transfer"
)

func makeSamplePNGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 25, G: 130, B: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeSampleJPEGBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 80, B: 40, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPreviewAndThumbnailRoutesSecurityAndRange(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "photo.png")
	if err := os.WriteFile(imgPath, makeSamplePNGBytes(t, 320, 240), 0o600); err != nil {
		t.Fatal(err)
	}
	svgPath := filepath.Join(dir, "xss.svg")
	if err := os.WriteFile(svgPath, []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), 0o600); err != nil {
		t.Fatal(err)
	}
	txtPath := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(txtPath, []byte("0123456789abcdefghijklmnopqrstuvwxyz"), 0o600); err != nil {
		t.Fatal(err)
	}

	sessMgr := session.NewManager(session.Config{})
	store, err := transfer.NewStore(transfer.StoreConfig{Dir: filepath.Join(dir, "recv")})
	if err != nil {
		t.Fatal(err)
	}
	reg := transfer.NewRegistry()
	sfImg, err := reg.Add(imgPath, "photo.png", "")
	if err != nil {
		t.Fatal(err)
	}
	sfSVG, err := reg.Add(svgPath, "xss.svg", "")
	if err != nil {
		t.Fatal(err)
	}
	sfTxt, err := reg.Add(txtPath, "notes.txt", "")
	if err != nil {
		t.Fatal(err)
	}

	srv := New(Config{
		Services: &Services{
			Sessions:    sessMgr,
			Transfers:   transfer.NewService(transfer.Config{Store: store}),
			Coordinator: transfer.NewCoordinator(transfer.CoordinatorConfig{}),
			Registry:    reg,
			Downloads:   transfer.NewDownloadRegistry(),
		},
	})
	sess, err := sessMgr.Create()
	if err != nil {
		t.Fatal(err)
	}
	token := sess.Token()

	// 1. Valid PNG thumbnail
	req := httptest.NewRequest(http.MethodGet, "/api/files/"+sfImg.ID+"/thumb?size=120", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	srv.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for PNG thumb, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Fatalf("expected image/jpeg thumb, got %q", ct)
	}
	if nosniff := rec.Header().Get("X-Content-Type-Options"); nosniff != "nosniff" {
		t.Fatalf("missing X-Content-Type-Options: nosniff, got %q", nosniff)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") {
		t.Fatalf("expected sandbox CSP header, got %q", csp)
	}

	// 2. Reject SVG thumbnail and preview (XSS guard)
	for _, path := range []string{
		"/api/files/" + sfSVG.ID + "/thumb",
		"/api/files/" + sfSVG.ID + "/preview",
	} {
		reqSVG := httptest.NewRequest(http.MethodGet, path, nil)
		reqSVG.Header.Set("Authorization", "Bearer "+token)
		recSVG := httptest.NewRecorder()
		srv.handler.ServeHTTP(recSVG, reqSVG)
		if recSVG.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("expected 415 for SVG %s, got %d", path, recSVG.Code)
		}
	}

	// 3. Range-aware text preview
	reqRange := httptest.NewRequest(http.MethodGet, "/api/files/"+sfTxt.ID+"/preview", nil)
	reqRange.Header.Set("Authorization", "Bearer "+token)
	reqRange.Header.Set("Range", "bytes=0-9")
	recRange := httptest.NewRecorder()
	srv.handler.ServeHTTP(recRange, reqRange)
	if recRange.Code != http.StatusPartialContent {
		t.Fatalf("expected 206 Partial Content for range preview, got %d", recRange.Code)
	}
	if body := recRange.Body.String(); body != "0123456789" {
		t.Fatalf("expected range bytes '0123456789', got %q", body)
	}
	if ct := recRange.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("expected text/plain content type, got %q", ct)
	}

	// 4. Unauthenticated request is rejected
	reqNoAuth := httptest.NewRequest(http.MethodGet, "/api/files/"+sfImg.ID+"/thumb", nil)
	recNoAuth := httptest.NewRecorder()
	srv.handler.ServeHTTP(recNoAuth, reqNoAuth)
	if recNoAuth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without auth, got %d", recNoAuth.Code)
	}
}

func TestClientBatchItemThumbnailUploadAndValidation(t *testing.T) {
	dir := t.TempDir()
	sessMgr := session.NewManager(session.Config{})
	store, _ := transfer.NewStore(transfer.StoreConfig{Dir: filepath.Join(dir, "recv")})
	coord := transfer.NewCoordinator(transfer.CoordinatorConfig{})

	srv := New(Config{
		Services: &Services{
			Sessions:    sessMgr,
			Transfers:   transfer.NewService(transfer.Config{Store: store}),
			Coordinator: coord,
			Registry:    transfer.NewRegistry(),
			Downloads:   transfer.NewDownloadRegistry(),
		},
	})
	sess, _ := sessMgr.Create()
	token := sess.Token()

	batch, err := coord.CreateBatch(sess.Key(), transfer.BatchManifest{
		Direction: transfer.DirectionPhoneToDesktop,
		Kind:      transfer.BatchKindFiles,
		Items:     []transfer.ManifestItem{{DisplayName: "pic.jpg", Size: 1024}},
	})
	if err != nil {
		t.Fatal(err)
	}
	itemID := batch.Items[0].ID

	// Reject SVG upload
	reqBad := httptest.NewRequest(http.MethodPut, "/api/batches/"+batch.ID+"/items/"+itemID+"/thumb", strings.NewReader(`<svg/>`))
	reqBad.Header.Set("Authorization", "Bearer "+token)
	recBad := httptest.NewRecorder()
	srv.handler.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for SVG upload thumb, got %d", recBad.Code)
	}

	// Reject >32 KiB upload
	oversized := bytes.Repeat([]byte{0xFF}, preview.MaxClientThumbBytes+10)
	reqBig := httptest.NewRequest(http.MethodPut, "/api/batches/"+batch.ID+"/items/"+itemID+"/thumb", bytes.NewReader(oversized))
	reqBig.Header.Set("Authorization", "Bearer "+token)
	recBig := httptest.NewRecorder()
	srv.handler.ServeHTTP(recBig, reqBig)
	if recBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized thumb, got %d", recBig.Code)
	}

	// Accept valid small JPEG
	jpegBytes := makeSampleJPEGBytes(t, 96, 72)
	reqOK := httptest.NewRequest(http.MethodPut, "/api/batches/"+batch.ID+"/items/"+itemID+"/thumb", bytes.NewReader(jpegBytes))
	reqOK.Header.Set("Authorization", "Bearer "+token)
	recOK := httptest.NewRecorder()
	srv.handler.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid client thumb, got %d: %s", recOK.Code, recOK.Body.String())
	}

	// Retrieve it back
	reqGet := httptest.NewRequest(http.MethodGet, "/api/batches/"+batch.ID+"/items/"+itemID+"/thumb", nil)
	reqGet.Header.Set("Authorization", "Bearer "+token)
	recGet := httptest.NewRecorder()
	srv.handler.ServeHTTP(recGet, reqGet)
	if recGet.Code != http.StatusOK {
		t.Fatalf("expected 200 getting client thumb, got %d", recGet.Code)
	}
	got, _ := io.ReadAll(recGet.Body)
	if len(got) == 0 {
		t.Fatal("expected non-empty thumbnail bytes")
	}
}
