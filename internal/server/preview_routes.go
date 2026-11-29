package server

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/itsyamin/flitnix/internal/events"
	"github.com/itsyamin/flitnix/internal/preview"
)

const (
	// maxPreviewTextStreamBytes caps inline text previews served to browsers.
	maxPreviewTextStreamBytes = 512 * 1024
)

func resolveSharedPreviewTarget(svcs *Services, id, itemID string) (path string, name string, ok bool) {
	if svcs == nil || svcs.Registry == nil || id == "" {
		return "", "", false
	}
	if itemID != "" {
		_, items, err := svcs.Registry.ResolveSourceItems(id, []string{itemID})
		if err != nil || len(items) != 1 {
			return "", "", false
		}
		return items[0].Path, items[0].RelativePath, true
	}
	sf, exists := svcs.Registry.Get(id)
	if !exists {
		return "", "", false
	}
	return sf.Path, sf.Name, true
}

func serveFileThumb(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if !isRequestPINUnlocked(r, sess) {
			writeErrorCode(w, http.StatusForbidden, "PIN required to unlock this session", "pin_required")
			return
		}
		if isQRSharingPaused(svcs, sess) {
			writeErrorCode(w, http.StatusForbidden, "QR sharing is currently paused by the host", "qr_sharing_paused")
			return
		}
		limit, _, remaining := sess.DownloadQuotaStats()
		if limit > 0 && remaining <= 0 {
			writeErrorCode(w, http.StatusGone, "download limit reached for this session", "download_limit_reached")
			return
		}

		id := r.PathValue("id")
		itemID := strings.TrimSpace(r.URL.Query().Get("itemId"))
		path, name, ok := resolveSharedPreviewTarget(svcs, id, itemID)
		if !ok {
			writeError(w, http.StatusNotFound, "shared file not found")
			return
		}

		size := preview.DefaultThumbSize
		if rawSize := strings.TrimSpace(r.URL.Query().Get("size")); rawSize != "" {
			if parsed, err := strconv.Atoi(rawSize); err == nil {
				size = parsed
			}
		}
		if size < preview.MinThumbSize {
			size = preview.MinThumbSize
		} else if size > preview.MaxThumbSize {
			size = preview.MaxThumbSize
		}

		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			writeError(w, http.StatusNotFound, "shared file no longer available")
			return
		}

		// Quick pre-check before touching the decoder so non-images fail fast.
		quickInfo := preview.Classify(name, nil)
		if !quickInfo.ThumbSupported {
			writeError(w, http.StatusUnsupportedMediaType, "thumbnail not supported for this file type")
			return
		}

		targetKey := id
		if itemID != "" {
			targetKey = id + ":" + itemID
		}
		cacheKey := fmt.Sprintf("shared:%s:%d:%d:%d", targetKey, size, info.Size(), info.ModTime().UnixNano())
		cache := svcs.thumbCache()
		var data []byte
		var mimeType string
		if cache != nil {
			data, mimeType, err = cache.GetOrLoad(cacheKey, func() ([]byte, string, error) {
				return preview.GenerateThumbnail(path, size)
			})
		} else {
			data, mimeType, err = preview.GenerateThumbnail(path, size)
		}
		if err != nil {
			switch {
			case errors.Is(err, preview.ErrUnavailable):
				writeError(w, http.StatusNotFound, "shared file no longer available")
			case errors.Is(err, preview.ErrSourceTooLarge), errors.Is(err, preview.ErrImageTooLarge):
				writeError(w, http.StatusRequestEntityTooLarge, "image too large for thumbnail generation")
			default:
				writeError(w, http.StatusUnsupportedMediaType, "thumbnail not available")
			}
			return
		}

		w.Header().Set("Content-Type", mimeType)
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		w.Header().Set("Cache-Control", "private, max-age=300")
		w.Header().Set("Content-Disposition", inlineContentDisposition("thumb.jpg"))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
	}
}

func serveFilePreview(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if !isRequestPINUnlocked(r, sess) {
			writeErrorCode(w, http.StatusForbidden, "PIN required to unlock this session", "pin_required")
			return
		}
		if isQRSharingPaused(svcs, sess) {
			writeErrorCode(w, http.StatusForbidden, "QR sharing is currently paused by the host", "qr_sharing_paused")
			return
		}
		limit, _, remaining := sess.DownloadQuotaStats()
		if limit > 0 && remaining <= 0 {
			writeErrorCode(w, http.StatusGone, "download limit reached for this session", "download_limit_reached")
			return
		}

		id := r.PathValue("id")
		itemID := strings.TrimSpace(r.URL.Query().Get("itemId"))
		path, name, ok := resolveSharedPreviewTarget(svcs, id, itemID)
		if !ok {
			writeError(w, http.StatusNotFound, "shared file not found")
			return
		}

		f, stat, err := preview.OpenSafeRegularFile(path)
		if err != nil {
			writeError(w, http.StatusNotFound, "shared file no longer available")
			return
		}
		defer f.Close()

		sniff := make([]byte, 512)
		n, _ := io.ReadFull(f, sniff)
		info := preview.Classify(name, sniff[:n])
		if !info.SafePreview {
			writeError(w, http.StatusUnsupportedMediaType, "preview not supported for this file type")
			return
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			writeError(w, http.StatusInternalServerError, "could not read file for preview")
			return
		}

		sess.Begin()
		defer sess.End()

		baseName := name
		if idx := strings.LastIndex(baseName, "/"); idx >= 0 {
			baseName = baseName[idx+1:]
		}
		w.Header().Set("Content-Type", info.MimeType)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Disposition", inlineContentDisposition(baseName))

		var rs io.ReadSeeker = f
		if info.Category == preview.CategoryText && stat.Size() > maxPreviewTextStreamBytes {
			rs = io.NewSectionReader(f, 0, maxPreviewTextStreamBytes)
		}
		http.ServeContent(w, r, baseName, stat.ModTime(), rs)
	}
}

func handleBatchItemThumbUpload(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs.Coordinator == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		batchID := r.PathValue("batchID")
		itemID := r.PathValue("itemID")
		batch, err := svcs.Coordinator.GetBatch(sess.Key(), batchID)
		if err != nil {
			writeBatchError(w, err)
			return
		}
		found := false
		for _, it := range batch.Items {
			if it.ID == itemID {
				found = true
				break
			}
		}
		if !found {
			writeError(w, http.StatusNotFound, "batch item not found")
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, preview.MaxClientThumbBytes+1))
		if err != nil || len(raw) > preview.MaxClientThumbBytes {
			writeError(w, http.StatusRequestEntityTooLarge, "thumbnail exceeds 32 KiB limit")
			return
		}
		cache := svcs.thumbCache()
		if cache == nil {
			writeError(w, http.StatusServiceUnavailable, "thumbnail cache unavailable")
			return
		}
		key := batchItemThumbKey(batchID, itemID)
		if err := cache.PutClientThumb(key, raw); err != nil {
			writeError(w, http.StatusBadRequest, "invalid or unsupported thumbnail image")
			return
		}
		svcs.EmitPersonal(sess.Key(), events.TypeBatchUpdated, batch)
		writeJSON(w, http.StatusOK, map[string]any{"stored": true})
	}
}

func handleBatchItemThumbGet(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs.Coordinator == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		batchID := r.PathValue("batchID")
		itemID := r.PathValue("itemID")
		if _, err := svcs.Coordinator.GetBatch(sess.Key(), batchID); err != nil {
			writeBatchError(w, err)
			return
		}
		cache := svcs.thumbCache()
		if cache == nil {
			writeError(w, http.StatusNotFound, "thumbnail not found")
			return
		}
		data, mimeType, ok := cache.Get(batchItemThumbKey(batchID, itemID))
		if !ok {
			writeError(w, http.StatusNotFound, "thumbnail not found")
			return
		}
		serveRawThumbBytes(w, r, data, mimeType)
	}
}

func handleUploadThumbUpload(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs.Transfers == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		id := r.PathValue("id")
		up, ok := svcs.Transfers.Get(id)
		if !ok || up.Session != sess.Key() {
			writeError(w, http.StatusNotFound, "upload not found")
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, preview.MaxClientThumbBytes+1))
		if err != nil || len(raw) > preview.MaxClientThumbBytes {
			writeError(w, http.StatusRequestEntityTooLarge, "thumbnail exceeds 32 KiB limit")
			return
		}
		cache := svcs.thumbCache()
		if cache == nil {
			writeError(w, http.StatusServiceUnavailable, "thumbnail cache unavailable")
			return
		}
		if err := cache.PutClientThumb(uploadThumbKey(id), raw); err != nil {
			writeError(w, http.StatusBadRequest, "invalid or unsupported thumbnail image")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"stored": true})
	}
}

func handleUploadThumbGet(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs.Transfers == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		id := r.PathValue("id")
		up, ok := svcs.Transfers.Get(id)
		if !ok || up.Session != sess.Key() {
			writeError(w, http.StatusNotFound, "upload not found")
			return
		}
		cache := svcs.thumbCache()
		if cache == nil {
			writeError(w, http.StatusNotFound, "thumbnail not found")
			return
		}
		data, mimeType, ok := cache.Get(uploadThumbKey(id))
		if !ok {
			writeError(w, http.StatusNotFound, "thumbnail not found")
			return
		}
		serveRawThumbBytes(w, r, data, mimeType)
	}
}

func serveRawThumbBytes(w http.ResponseWriter, r *http.Request, data []byte, mimeType string) {
	if mimeType == "" {
		mimeType = "image/jpeg"
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.Header().Set("Content-Disposition", inlineContentDisposition("thumb.jpg"))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func batchItemThumbKey(batchID, itemID string) string {
	return "batchitem:" + batchID + ":" + itemID
}

func uploadThumbKey(id string) string {
	return "upload:" + id
}

func inlineContentDisposition(name string) string {
	clean := strings.Map(func(r rune) rune {
		if r == '"' || r == '\\' || r == '\r' || r == '\n' || r < 0x20 {
			return '_'
		}
		return r
	}, name)
	if clean == "" {
		clean = "preview"
	}
	return fmt.Sprintf(`inline; filename="%s"`, clean)
}

var _ = time.Now
