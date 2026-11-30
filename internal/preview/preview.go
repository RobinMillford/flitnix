// Package preview provides safe, bounded media classification, thumbnail
// generation, client-thumbnail validation, and an LRU thumbnail cache for
// Flitnix desktop and mobile previews.
//
// Security invariants:
//   - Only pure-Go decoders (JPEG, PNG, WebP) are used; no native C parsers.
//   - Untrusted SVG, HTML, XHTML, and active markup are explicitly rejected and
//     never classified as safe inline previews.
//   - Image source sizes and pixel dimensions are checked via DecodeConfig
//     before allocating pixel buffers to prevent decompression bombs.
//   - Files are opened via Lstat + Open + Stat + SameFile + IsRegular so
//     symlinks, FIFOs, devices, and TOCTOU swaps are rejected.
//   - Client-uploaded thumbnails are capped at 32 KiB, strictly decoded as
//     JPEG/PNG/WebP, dimension-bounded, and re-encoded to strip metadata.
package preview

import (
	"bytes"
	"container/list"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	CategoryImage       = "image"
	CategoryVideo       = "video"
	CategoryAudio       = "audio"
	CategoryPDF         = "pdf"
	CategoryText        = "text"
	CategoryUnsupported = "unsupported"

	DefaultThumbSize    = 240
	MinThumbSize        = 64
	MaxThumbSize        = 512
	MaxImageSourceBytes = 50 << 20    // 50 MiB
	MaxImageDimension   = 16384       // max width or height
	MaxImagePixels      = 100_000_000 // 100 MP ceiling against decompression bombs

	MaxClientThumbBytes     = 32 * 1024
	MaxClientThumbDimension = 256

	MaxTextPreviewBytes  = 128 * 1024
	DefaultCacheEntries  = 256
	DefaultCacheMaxBytes = 32 << 20 // 32 MiB
)

var (
	ErrUnsupportedMedia = errors.New("preview: unsupported or unsafe media type")
	ErrSourceTooLarge   = errors.New("preview: media exceeds maximum preview size")
	ErrImageTooLarge    = errors.New("preview: image dimensions exceed safety bounds")
	ErrInvalidThumb     = errors.New("preview: invalid or unsafe thumbnail payload")
	ErrUnavailable      = errors.New("preview: source file unavailable")
)

// MediaInfo describes how a file may be previewed safely.
type MediaInfo struct {
	Category       string `json:"category"`
	MimeType       string `json:"mimeType"`
	SafePreview    bool   `json:"safePreview"`
	ThumbSupported bool   `json:"thumbSupported"`
}

// OpenSafeRegularFile opens path only if it is a non-symlink regular file
// whose identity does not change between Lstat and Stat.
func OpenSafeRegularFile(path string) (*os.File, os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, nil, ErrUnavailable
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, ErrUnavailable
	}
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, ErrUnavailable
	}
	return f, opened, nil
}

// IsBlockedExtension reports extensions that carry active web content (SVG, HTML)
// and must never be served as active inline previews.
func IsBlockedExtension(name string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(name)))
	switch ext {
	case ".svg", ".svgz", ".html", ".htm", ".xhtml", ".mhtml", ".shtml":
		return true
	}
	return false
}

// Classify determines the safe preview category and MIME type from the filename
// and an optional leading byte sample (up to 512 bytes).
func Classify(name string, sniff []byte) MediaInfo {
	if IsBlockedExtension(name) {
		return MediaInfo{Category: CategoryUnsupported, MimeType: "application/octet-stream"}
	}
	if len(sniff) > 0 {
		detected := strings.ToLower(http.DetectContentType(sniff))
		if strings.Contains(detected, "html") || strings.Contains(detected, "svg") {
			return MediaInfo{Category: CategoryUnsupported, MimeType: "application/octet-stream"}
		}
		trimmed := bytes.TrimSpace(sniff)
		if bytes.HasPrefix(bytes.ToLower(trimmed), []byte("<svg")) ||
			bytes.HasPrefix(bytes.ToLower(trimmed), []byte("<!doctype html")) ||
			bytes.HasPrefix(bytes.ToLower(trimmed), []byte("<html")) {
			return MediaInfo{Category: CategoryUnsupported, MimeType: "application/octet-stream"}
		}
	}

	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(name)))
	switch ext {
	case ".jpg", ".jpeg":
		if len(sniff) > 0 && !isJPEGMagic(sniff) {
			return MediaInfo{Category: CategoryUnsupported, MimeType: "application/octet-stream"}
		}
		return MediaInfo{Category: CategoryImage, MimeType: "image/jpeg", SafePreview: true, ThumbSupported: true}
	case ".png":
		if len(sniff) > 0 && !isPNGMagic(sniff) {
			return MediaInfo{Category: CategoryUnsupported, MimeType: "application/octet-stream"}
		}
		return MediaInfo{Category: CategoryImage, MimeType: "image/png", SafePreview: true, ThumbSupported: true}
	case ".webp":
		if len(sniff) > 0 && !isWebPMagic(sniff) {
			return MediaInfo{Category: CategoryUnsupported, MimeType: "application/octet-stream"}
		}
		return MediaInfo{Category: CategoryImage, MimeType: "image/webp", SafePreview: true, ThumbSupported: true}
	case ".mp4", ".m4v":
		return MediaInfo{Category: CategoryVideo, MimeType: "video/mp4", SafePreview: true}
	case ".webm":
		return MediaInfo{Category: CategoryVideo, MimeType: "video/webm", SafePreview: true}
	case ".mov":
		return MediaInfo{Category: CategoryVideo, MimeType: "video/quicktime", SafePreview: true}
	case ".mp3":
		return MediaInfo{Category: CategoryAudio, MimeType: "audio/mpeg", SafePreview: true}
	case ".wav":
		return MediaInfo{Category: CategoryAudio, MimeType: "audio/wav", SafePreview: true}
	case ".ogg":
		return MediaInfo{Category: CategoryAudio, MimeType: "audio/ogg", SafePreview: true}
	case ".m4a":
		return MediaInfo{Category: CategoryAudio, MimeType: "audio/mp4", SafePreview: true}
	case ".flac":
		return MediaInfo{Category: CategoryAudio, MimeType: "audio/flac", SafePreview: true}
	case ".aac":
		return MediaInfo{Category: CategoryAudio, MimeType: "audio/aac", SafePreview: true}
	case ".pdf":
		if len(sniff) > 0 && !bytes.HasPrefix(sniff, []byte("%PDF-")) {
			return MediaInfo{Category: CategoryUnsupported, MimeType: "application/octet-stream"}
		}
		return MediaInfo{Category: CategoryPDF, MimeType: "application/pdf", SafePreview: true}
	case ".txt", ".md", ".csv", ".json", ".log", ".yaml", ".yml", ".ini", ".conf":
		if len(sniff) > 0 && (bytes.IndexByte(sniff, 0) >= 0 || !isValidUTF8Prefix(sniff)) {
			return MediaInfo{Category: CategoryUnsupported, MimeType: "application/octet-stream"}
		}
		return MediaInfo{Category: CategoryText, MimeType: "text/plain; charset=utf-8", SafePreview: true}
	default:
		return MediaInfo{Category: CategoryUnsupported, MimeType: "application/octet-stream"}
	}
}

// ClassifyFile opens a regular file safely, sniffs up to 512 bytes, and returns MediaInfo.
func ClassifyFile(path, displayName string) (MediaInfo, os.FileInfo, error) {
	f, info, err := OpenSafeRegularFile(path)
	if err != nil {
		return MediaInfo{}, nil, err
	}
	defer f.Close()
	buf := make([]byte, 512)
	n, _ := io.ReadFull(f, buf)
	name := displayName
	if name == "" {
		name = filepath.Base(path)
	}
	return Classify(name, buf[:n]), info, nil
}

func isJPEGMagic(b []byte) bool {
	return len(b) >= 3 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF
}

func isPNGMagic(b []byte) bool {
	return len(b) >= 8 && bytes.Equal(b[:8], []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A})
}

func isWebPMagic(b []byte) bool {
	return len(b) >= 12 && bytes.Equal(b[0:4], []byte("RIFF")) && bytes.Equal(b[8:12], []byte("WEBP"))
}

func isValidUTF8Prefix(b []byte) bool {
	// Trim trailing partial multi-byte rune up to 3 bytes so a 512-byte sniff
	// slice ending mid-character does not falsely fail UTF-8 validation.
	for i := 0; i < 4 && len(b) > 0; i++ {
		if utf8.Valid(b) {
			return true
		}
		b = b[:len(b)-1]
	}
	return len(b) == 0
}

func clampThumbSize(size int) int {
	if size <= 0 {
		return DefaultThumbSize
	}
	if size < MinThumbSize {
		return MinThumbSize
	}
	if size > MaxThumbSize {
		return MaxThumbSize
	}
	return size
}

// GenerateThumbnail safely decodes a JPEG/PNG/WebP image file and produces a
// bounded JPEG thumbnail fitting within targetSize x targetSize.
func GenerateThumbnail(path string, targetSize int) ([]byte, string, error) {
	targetSize = clampThumbSize(targetSize)
	f, info, err := OpenSafeRegularFile(path)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()

	if info.Size() <= 0 {
		return nil, "", ErrUnsupportedMedia
	}
	if info.Size() > MaxImageSourceBytes {
		return nil, "", ErrSourceTooLarge
	}

	sniff := make([]byte, 512)
	n, _ := io.ReadFull(f, sniff)
	sniff = sniff[:n]
	if !isAllowedRasterMagic(sniff) {
		return nil, "", ErrUnsupportedMedia
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, "", err
	}

	cfg, format, err := image.DecodeConfig(io.LimitReader(f, MaxImageSourceBytes))
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", ErrUnsupportedMedia, err)
	}
	if !isAllowedImageFormat(format) {
		return nil, "", ErrUnsupportedMedia
	}
	if err := checkImageBounds(cfg); err != nil {
		return nil, "", err
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, "", err
	}
	img, format, err := image.Decode(io.LimitReader(f, MaxImageSourceBytes))
	if err != nil || !isAllowedImageFormat(format) {
		return nil, "", ErrUnsupportedMedia
	}

	return encodeThumbJPEG(img, targetSize, 82)
}

// ValidateClientThumbnail validates an untrusted client-supplied thumbnail
// (<= 32 KiB JPEG/PNG/WebP, <= 256x256) and re-encodes it as sanitized JPEG.
func ValidateClientThumbnail(raw []byte) ([]byte, string, error) {
	if len(raw) == 0 || len(raw) > MaxClientThumbBytes {
		return nil, "", ErrInvalidThumb
	}
	if !isAllowedRasterMagic(raw) {
		return nil, "", ErrInvalidThumb
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || !isAllowedImageFormat(format) {
		return nil, "", ErrInvalidThumb
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > MaxClientThumbDimension || cfg.Height > MaxClientThumbDimension {
		return nil, "", ErrInvalidThumb
	}
	img, format, err := image.Decode(bytes.NewReader(raw))
	if err != nil || !isAllowedImageFormat(format) {
		return nil, "", ErrInvalidThumb
	}
	return encodeThumbJPEG(img, MaxClientThumbDimension, 80)
}

func isAllowedRasterMagic(b []byte) bool {
	return isJPEGMagic(b) || isPNGMagic(b) || isWebPMagic(b)
}

func isAllowedImageFormat(format string) bool {
	switch strings.ToLower(format) {
	case "jpeg", "png", "webp":
		return true
	default:
		return false
	}
}

func checkImageBounds(cfg image.Config) error {
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return ErrUnsupportedMedia
	}
	if cfg.Width > MaxImageDimension || cfg.Height > MaxImageDimension {
		return ErrImageTooLarge
	}
	if int64(cfg.Width)*int64(cfg.Height) > MaxImagePixels {
		return ErrImageTooLarge
	}
	return nil
}

func encodeThumbJPEG(src image.Image, maxDim, quality int) ([]byte, string, error) {
	bounds := src.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return nil, "", ErrUnsupportedMedia
	}

	dstW, dstH := fitDimensions(w, h, maxDim)
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	draw.BiLinear.Scale(dst, dst.Bounds(), src, bounds, draw.Over, nil)

	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: quality}); err != nil {
		return nil, "", err
	}
	return out.Bytes(), "image/jpeg", nil
}

func fitDimensions(w, h, maxDim int) (int, int) {
	if w <= maxDim && h <= maxDim {
		return w, h
	}
	if w >= h {
		nh := (h * maxDim) / w
		if nh < 1 {
			nh = 1
		}
		return maxDim, nh
	}
	nw := (w * maxDim) / h
	if nw < 1 {
		nw = 1
	}
	return nw, maxDim
}

// ReadTextPreview reads at most maxBytes of a plain-text file, ensuring valid UTF-8
// and rejecting binary NUL payloads.
func ReadTextPreview(path string, maxBytes int64) (string, bool, error) {
	if maxBytes <= 0 || maxBytes > MaxTextPreviewBytes {
		maxBytes = MaxTextPreviewBytes
	}
	f, info, err := OpenSafeRegularFile(path)
	if err != nil {
		return "", false, err
	}
	defer f.Close()

	buf := make([]byte, maxBytes+1)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", false, err
	}
	truncated := int64(n) > maxBytes || info.Size() > maxBytes
	if int64(n) > maxBytes {
		n = int(maxBytes)
	}
	sample := buf[:n]
	if bytes.IndexByte(sample, 0) >= 0 {
		return "", false, ErrUnsupportedMedia
	}
	for len(sample) > 0 && !utf8.Valid(sample) {
		// Trim trailing incomplete rune when truncated at byte boundary.
		if truncated && len(sample) > n-4 {
			sample = sample[:len(sample)-1]
			continue
		}
		return "", false, ErrUnsupportedMedia
	}
	return string(sample), truncated, nil
}

// ThumbCache is a bounded, thread-safe LRU cache for sanitized thumbnails with
// per-key singleflight deduplication.
type ThumbCache struct {
	mu         sync.Mutex
	maxEntries int
	maxBytes   int64
	curBytes   int64
	ll         *list.List
	items      map[string]*list.Element
	inflight   map[string]*inflightThumb
}

type cacheEntry struct {
	key  string
	data []byte
	mime string
}

type inflightThumb struct {
	done chan struct{}
	data []byte
	mime string
	err  error
}

// NewThumbCache creates a bounded LRU thumbnail cache. Zero bounds select defaults.
func NewThumbCache(maxEntries int, maxBytes int64) *ThumbCache {
	if maxEntries <= 0 {
		maxEntries = DefaultCacheEntries
	}
	if maxBytes <= 0 {
		maxBytes = DefaultCacheMaxBytes
	}
	return &ThumbCache{
		maxEntries: maxEntries,
		maxBytes:   maxBytes,
		ll:         list.New(),
		items:      make(map[string]*list.Element),
		inflight:   make(map[string]*inflightThumb),
	}
}

// Get retrieves a cached thumbnail and promotes it to MRU.
func (c *ThumbCache) Get(key string) ([]byte, string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.items[key]; ok {
		c.ll.MoveToFront(elem)
		ent := elem.Value.(*cacheEntry)
		return append([]byte(nil), ent.data...), ent.mime, true
	}
	return nil, "", false
}

// Put stores a thumbnail in the LRU cache, evicting older entries if needed.
func (c *ThumbCache) Put(key string, data []byte, mime string) {
	if key == "" || len(data) == 0 || int64(len(data)) > c.maxBytes {
		return
	}
	copied := append([]byte(nil), data...)
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.items[key]; ok {
		ent := elem.Value.(*cacheEntry)
		c.curBytes -= int64(len(ent.data))
		ent.data = copied
		ent.mime = mime
		c.curBytes += int64(len(copied))
		c.ll.MoveToFront(elem)
		c.evictLocked()
		return
	}
	ent := &cacheEntry{key: key, data: copied, mime: mime}
	elem := c.ll.PushFront(ent)
	c.items[key] = elem
	c.curBytes += int64(len(copied))
	c.evictLocked()
}

// PutClientThumb validates raw client thumbnail bytes and caches the sanitized result.
func (c *ThumbCache) PutClientThumb(key string, raw []byte) error {
	clean, mime, err := ValidateClientThumbnail(raw)
	if err != nil {
		return err
	}
	c.Put(key, clean, mime)
	return nil
}

// GetOrLoad returns a cached thumbnail or calls loader at most once per concurrent key.
func (c *ThumbCache) GetOrLoad(key string, loader func() ([]byte, string, error)) ([]byte, string, error) {
	if data, mime, ok := c.Get(key); ok {
		return data, mime, nil
	}
	c.mu.Lock()
	if elem, ok := c.items[key]; ok {
		c.ll.MoveToFront(elem)
		ent := elem.Value.(*cacheEntry)
		data := append([]byte(nil), ent.data...)
		mime := ent.mime
		c.mu.Unlock()
		return data, mime, nil
	}
	if call, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		<-call.done
		return append([]byte(nil), call.data...), call.mime, call.err
	}
	call := &inflightThumb{done: make(chan struct{})}
	c.inflight[key] = call
	c.mu.Unlock()

	data, mime, err := loader()
	if err == nil && len(data) > 0 {
		c.Put(key, data, mime)
	}

	c.mu.Lock()
	call.data = data
	call.mime = mime
	call.err = err
	delete(c.inflight, key)
	close(call.done)
	c.mu.Unlock()
	return append([]byte(nil), data...), mime, err
}

// Delete removes one entry from the cache.
func (c *ThumbCache) Delete(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.items[key]; ok {
		c.removeElementLocked(elem)
	}
}

// DeletePrefix removes all entries whose key starts with prefix.
func (c *ThumbCache) DeletePrefix(prefix string) {
	if prefix == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, elem := range c.items {
		if strings.HasPrefix(k, prefix) {
			c.removeElementLocked(elem)
		}
	}
}

// Stats returns the current entry count and total cached byte size.
func (c *ThumbCache) Stats() (entries int, bytes int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ll.Len(), c.curBytes
}

func (c *ThumbCache) evictLocked() {
	for c.ll.Len() > c.maxEntries || c.curBytes > c.maxBytes {
		back := c.ll.Back()
		if back == nil {
			break
		}
		c.removeElementLocked(back)
	}
}

func (c *ThumbCache) removeElementLocked(elem *list.Element) {
	ent := elem.Value.(*cacheEntry)
	delete(c.items, ent.key)
	c.curBytes -= int64(len(ent.data))
	c.ll.Remove(elem)
}
