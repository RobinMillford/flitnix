package preview

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 180, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 40, G: uint8(x % 256), B: uint8(y % 256), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestClassifyRejectsSVGAndHTML(t *testing.T) {
	cases := []struct {
		name  string
		sniff []byte
	}{
		{"evil.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)},
		{"evil.svgz", []byte("not-svg-bytes")},
		{"page.html", []byte(`<!doctype html><html><script>alert(1)</script></html>`)},
		{"page.htm", []byte(`<html><body>hi</body></html>`)},
		{"disguised.txt", []byte(`<!doctype html><html><script>alert(1)</script></html>`)},
		{"disguised.jpg", []byte(`<svg onload="alert(1)">`)},
		{"binary.txt", []byte("hello\x00world")},
	}
	for _, tc := range cases {
		info := Classify(tc.name, tc.sniff)
		if info.Category != CategoryUnsupported || info.SafePreview || info.ThumbSupported {
			t.Fatalf("expected %q to be blocked/unsupported, got %+v", tc.name, info)
		}
	}
}

func TestClassifySupportedFormats(t *testing.T) {
	jpg := makeTestJPEG(t, 16, 16)
	pngBytes := makeTestPNG(t, 16, 16)

	if info := Classify("photo.JPG", jpg[:64]); info.Category != CategoryImage || info.MimeType != "image/jpeg" || !info.SafePreview || !info.ThumbSupported {
		t.Fatalf("unexpected jpeg classification: %+v", info)
	}
	if info := Classify("shot.png", pngBytes[:64]); info.Category != CategoryImage || info.MimeType != "image/png" || !info.SafePreview || !info.ThumbSupported {
		t.Fatalf("unexpected png classification: %+v", info)
	}
	if info := Classify("clip.mp4", nil); info.Category != CategoryVideo || info.MimeType != "video/mp4" || !info.SafePreview {
		t.Fatalf("unexpected video classification: %+v", info)
	}
	if info := Classify("song.mp3", nil); info.Category != CategoryAudio || info.MimeType != "audio/mpeg" || !info.SafePreview {
		t.Fatalf("unexpected audio classification: %+v", info)
	}
	if info := Classify("doc.pdf", []byte("%PDF-1.7\n")); info.Category != CategoryPDF || info.MimeType != "application/pdf" || !info.SafePreview {
		t.Fatalf("unexpected pdf classification: %+v", info)
	}
	if info := Classify("notes.md", []byte("# Heading\nHello Flitnix\n")); info.Category != CategoryText || !info.SafePreview {
		t.Fatalf("unexpected text classification: %+v", info)
	}
}

func TestGenerateThumbnailAndResizing(t *testing.T) {
	dir := t.TempDir()
	pngPath := filepath.Join(dir, "large.png")
	if err := os.WriteFile(pngPath, makeTestPNG(t, 640, 320), 0o600); err != nil {
		t.Fatal(err)
	}

	thumb, mime, err := GenerateThumbnail(pngPath, 160)
	if err != nil {
		t.Fatalf("GenerateThumbnail failed: %v", err)
	}
	if mime != "image/jpeg" {
		t.Fatalf("expected image/jpeg, got %s", mime)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(thumb))
	if err != nil {
		t.Fatalf("thumbnail decode failed: %v", err)
	}
	if cfg.Width != 160 || cfg.Height != 80 {
		t.Fatalf("expected 160x80 resized thumbnail, got %dx%d", cfg.Width, cfg.Height)
	}
}

func TestGenerateThumbnailRejectsSymlinkCorruptAndBomb(t *testing.T) {
	dir := t.TempDir()

	// Symlink check
	realPath := filepath.Join(dir, "real.jpg")
	if err := os.WriteFile(realPath, makeTestJPEG(t, 64, 64), 0o600); err != nil {
		t.Fatal(err)
	}
	symPath := filepath.Join(dir, "link.jpg")
	if err := os.Symlink(realPath, symPath); err == nil {
		if _, _, err := GenerateThumbnail(symPath, 128); err == nil {
			t.Fatal("expected symlink thumbnail generation to be rejected")
		}
	}

	// Corrupt image check
	corruptPath := filepath.Join(dir, "corrupt.jpg")
	if err := os.WriteFile(corruptPath, []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0xFF}, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := GenerateThumbnail(corruptPath, 128); err == nil {
		t.Fatal("expected corrupt image to fail cleanly")
	}

	// PNG decompression bomb (huge header dimensions)
	bombPath := filepath.Join(dir, "bomb.png")
	var ihdr bytes.Buffer
	_ = binary.Write(&ihdr, binary.BigEndian, uint32(30000))
	_ = binary.Write(&ihdr, binary.BigEndian, uint32(30000))
	ihdr.Write([]byte{8, 2, 0, 0, 0})
	var pngBuf bytes.Buffer
	pngBuf.Write([]byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A})
	_ = binary.Write(&pngBuf, binary.BigEndian, uint32(13))
	chunk := append([]byte("IHDR"), ihdr.Bytes()...)
	pngBuf.Write(chunk)
	_ = binary.Write(&pngBuf, binary.BigEndian, crc32.ChecksumIEEE(chunk))
	if err := os.WriteFile(bombPath, pngBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := GenerateThumbnail(bombPath, 128); err == nil {
		t.Fatal("expected oversized dimensions to be rejected before pixel allocation")
	}
}

func TestValidateClientThumbnail(t *testing.T) {
	valid := makeTestJPEG(t, 120, 90)
	clean, mime, err := ValidateClientThumbnail(valid)
	if err != nil {
		t.Fatalf("expected valid client thumb, got %v", err)
	}
	if mime != "image/jpeg" || len(clean) == 0 {
		t.Fatalf("unexpected clean thumb: mime=%s len=%d", mime, len(clean))
	}

	// Reject SVG
	if _, _, err := ValidateClientThumbnail([]byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)); err == nil {
		t.Fatal("expected SVG client thumb to be rejected")
	}
	// Reject oversized payload
	if _, _, err := ValidateClientThumbnail(make([]byte, MaxClientThumbBytes+1)); err == nil {
		t.Fatal("expected oversized client thumb to be rejected")
	}
	// Reject oversized dimensions (>256)
	tooWide := makeTestPNG(t, 300, 100)
	if len(tooWide) <= MaxClientThumbBytes {
		if _, _, err := ValidateClientThumbnail(tooWide); err == nil {
			t.Fatal("expected >256px client thumb to be rejected")
		}
	}
}

func TestThumbCacheBoundsAndSingleflight(t *testing.T) {
	cache := NewThumbCache(2, 100)
	cache.Put("a", bytes.Repeat([]byte{1}, 40), "image/jpeg")
	cache.Put("b", bytes.Repeat([]byte{2}, 40), "image/jpeg")
	cache.Put("c", bytes.Repeat([]byte{3}, 40), "image/jpeg")

	if _, _, ok := cache.Get("a"); ok {
		t.Fatal("expected oldest entry 'a' to be evicted")
	}
	entries, totalBytes := cache.Stats()
	if entries != 2 || totalBytes != 80 {
		t.Fatalf("unexpected cache stats: entries=%d bytes=%d", entries, totalBytes)
	}

	var calls atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			data, _, err := cache.GetOrLoad("sf", func() ([]byte, string, error) {
				calls.Add(1)
				return []byte("thumb"), "image/jpeg", nil
			})
			if err != nil || string(data) != "thumb" {
				t.Errorf("unexpected singleflight result: %q, %v", data, err)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("expected 1 singleflight load, got %d", calls.Load())
	}
}

func TestReadTextPreviewUTF8AndBinaryRejection(t *testing.T) {
	dir := t.TempDir()
	txtPath := filepath.Join(dir, "sample.txt")
	if err := os.WriteFile(txtPath, []byte("Hello Flitnix 😀"), 0o600); err != nil {
		t.Fatal(err)
	}
	text, truncated, err := ReadTextPreview(txtPath, 16)
	if err != nil {
		t.Fatalf("ReadTextPreview failed: %v", err)
	}
	if !truncated || text != "Hello Flitnix " {
		t.Fatalf("unexpected truncated UTF-8 preview: %q truncated=%v", text, truncated)
	}

	binPath := filepath.Join(dir, "bad.txt")
	if err := os.WriteFile(binPath, []byte("abc\x00def"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadTextPreview(binPath, 64); err == nil {
		t.Fatal("expected NUL bytes in text preview to be rejected")
	}
}
