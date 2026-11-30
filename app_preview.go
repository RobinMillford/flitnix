package main

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/itsyamin/flitnix/internal/preview"
)

// FilePreviewView describes safe desktop preview metadata for a shared or received file.
type FilePreviewView struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Size           int64  `json:"size"`
	Category       string `json:"category"`
	MimeType       string `json:"mimeType"`
	SafePreview    bool   `json:"safePreview"`
	ThumbSupported bool   `json:"thumbSupported"`
	PreviewURL     string `json:"previewUrl,omitempty"`
	ThumbURL       string `json:"thumbUrl,omitempty"`
	TextContent    string `json:"textContent,omitempty"`
	Truncated      bool   `json:"truncated,omitempty"`
}

func (a *App) cachedThumbnailForPath(prefix, id, name, path string, size int) ([]byte, string, error) {
	quick := preview.Classify(name, nil)
	if !quick.ThumbSupported {
		return nil, "", preview.ErrUnsupportedMedia
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, "", preview.ErrUnavailable
	}
	if size <= 0 {
		size = preview.DefaultThumbSize
	}
	key := fmt.Sprintf("%s:%s:%d:%d:%d", prefix, id, size, info.Size(), info.ModTime().UnixNano())
	if a.thumbCache != nil {
		return a.thumbCache.GetOrLoad(key, func() ([]byte, string, error) {
			return preview.GenerateThumbnail(path, size)
		})
	}
	return preview.GenerateThumbnail(path, size)
}

func (a *App) buildPreviewInfo(prefix, id, name, path string) (FilePreviewView, error) {
	f, stat, err := preview.OpenSafeRegularFile(path)
	if err != nil {
		return FilePreviewView{}, err
	}
	sniff := make([]byte, 512)
	n, _ := io.ReadFull(f, sniff)
	_ = f.Close()

	info := preview.Classify(name, sniff[:n])
	view := FilePreviewView{
		ID:             id,
		Name:           name,
		Size:           stat.Size(),
		Category:       info.Category,
		MimeType:       info.MimeType,
		SafePreview:    info.SafePreview,
		ThumbSupported: info.ThumbSupported,
	}
	if !info.SafePreview {
		return view, nil
	}
	if info.Category == preview.CategoryText {
		text, truncated, err := preview.ReadTextPreview(path, preview.MaxTextPreviewBytes)
		if err != nil {
			view.SafePreview = false
			view.Category = preview.CategoryUnsupported
			return view, nil
		}
		view.TextContent = text
		view.Truncated = truncated
	}
	view.PreviewURL = "/local-preview/" + prefix + "/" + id
	if info.ThumbSupported {
		view.ThumbURL = "/local-preview/" + prefix + "/" + id + "/thumb"
	}
	return view, nil
}

// GetSharedFileThumbnail returns a sanitized JPEG data URL for a shared file, or "" if unsupported.
func (a *App) GetSharedFileThumbnail(id string) (string, error) {
	if a.registry == nil {
		return "", nil
	}
	sf, ok := a.registry.Get(id)
	if !ok {
		return "", nil
	}
	data, mimeType, err := a.cachedThumbnailForPath("shared", sf.ID, sf.Name, sf.Path, preview.DefaultThumbSize)
	if err != nil {
		return "", nil
	}
	return "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}

// GetSharedFilePreview returns safe preview metadata (and text content if text) for a shared file.
func (a *App) GetSharedFilePreview(id string) (FilePreviewView, error) {
	if a.registry == nil {
		return FilePreviewView{}, preview.ErrUnavailable
	}
	sf, ok := a.registry.Get(id)
	if !ok {
		return FilePreviewView{}, preview.ErrUnavailable
	}
	return a.buildPreviewInfo("shared", sf.ID, sf.Name, sf.Path)
}

// GetPendingItemThumbnail returns a client-supplied JPEG data URL for an incoming batch item if present.
func (a *App) GetPendingItemThumbnail(batchID, itemID string) (string, error) {
	if a.thumbCache == nil || batchID == "" || itemID == "" {
		return "", nil
	}
	data, mimeType, ok := a.thumbCache.Get("batchitem:" + batchID + ":" + itemID)
	if !ok {
		return "", nil
	}
	if mimeType == "" {
		mimeType = "image/jpeg"
	}
	return "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}

// GetUploadThumbnail returns a client-supplied JPEG data URL for a standalone upload if present,
// or generates a thumbnail from the published file once completed.
func (a *App) GetUploadThumbnail(uploadID string) (string, error) {
	if uploadID == "" {
		return "", nil
	}
	if a.thumbCache != nil {
		if data, mimeType, ok := a.thumbCache.Get("upload:" + uploadID); ok {
			if mimeType == "" {
				mimeType = "image/jpeg"
			}
			return "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data), nil
		}
	}
	if a.transfers != nil {
		if up, ok := a.transfers.Get(uploadID); ok && up.Published != "" {
			data, mimeType, err := a.cachedThumbnailForPath("uploadpub", up.ID, up.Name, up.Published, preview.DefaultThumbSize)
			if err == nil {
				return "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data), nil
			}
		}
	}
	return "", nil
}

// GetHistoryThumbnail returns a sanitized JPEG data URL for a completed history entry if available.
func (a *App) GetHistoryThumbnail(id string) (string, error) {
	if a.historyStore == nil {
		return "", nil
	}
	rec, ok := a.historyStore.Get(id)
	if !ok {
		return "", nil
	}
	safePath, isDir, err := a.resolveSafeHistoryPath(rec)
	if err != nil || isDir {
		return "", nil
	}
	data, mimeType, err := a.cachedThumbnailForPath("history", rec.ID, rec.DisplayName, safePath, preview.DefaultThumbSize)
	if err != nil {
		return "", nil
	}
	return "data:" + mimeType + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}

// GetHistoryPreview returns safe preview metadata for a completed history entry.
func (a *App) GetHistoryPreview(id string) (FilePreviewView, error) {
	if a.historyStore == nil {
		return FilePreviewView{}, preview.ErrUnavailable
	}
	rec, ok := a.historyStore.Get(id)
	if !ok {
		return FilePreviewView{}, preview.ErrUnavailable
	}
	safePath, isDir, err := a.resolveSafeHistoryPath(rec)
	if err != nil || isDir {
		return FilePreviewView{}, preview.ErrUnavailable
	}
	return a.buildPreviewInfo("history", rec.ID, rec.DisplayName, safePath)
}

func (a *App) assetPreviewHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		p := r.URL.Path
		if !strings.HasPrefix(p, "/local-preview/") {
			http.NotFound(w, r)
			return
		}
		rest := strings.TrimPrefix(p, "/local-preview/")
		parts := strings.Split(rest, "/")
		if len(parts) < 2 {
			http.NotFound(w, r)
			return
		}

		switch parts[0] {
		case "shared":
			id := parts[1]
			isThumb := len(parts) == 3 && parts[2] == "thumb"
			if len(parts) > 3 || (len(parts) == 3 && !isThumb) || a.registry == nil {
				http.NotFound(w, r)
				return
			}
			sf, ok := a.registry.Get(id)
			if !ok {
				http.NotFound(w, r)
				return
			}
			if isThumb {
				a.serveDesktopThumb(w, r, "shared", sf.ID, sf.Name, sf.Path)
				return
			}
			a.serveDesktopPreviewFile(w, r, sf.Name, sf.Path)
		case "history":
			id := parts[1]
			isThumb := len(parts) == 3 && parts[2] == "thumb"
			if len(parts) > 3 || (len(parts) == 3 && !isThumb) || a.historyStore == nil {
				http.NotFound(w, r)
				return
			}
			rec, ok := a.historyStore.Get(id)
			if !ok {
				http.NotFound(w, r)
				return
			}
			safePath, isDir, err := a.resolveSafeHistoryPath(rec)
			if err != nil || isDir {
				http.NotFound(w, r)
				return
			}
			if isThumb {
				a.serveDesktopThumb(w, r, "history", rec.ID, rec.DisplayName, safePath)
				return
			}
			a.serveDesktopPreviewFile(w, r, rec.DisplayName, safePath)
		default:
			http.NotFound(w, r)
		}
	})
}

func (a *App) serveDesktopThumb(w http.ResponseWriter, r *http.Request, prefix, id, name, path string) {
	data, mimeType, err := a.cachedThumbnailForPath(prefix, id, name, path, preview.DefaultThumbSize)
	if err != nil {
		http.Error(w, "thumbnail unavailable", http.StatusUnsupportedMediaType)
		return
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "private, max-age=300")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(data)
	}
}

func (a *App) serveDesktopPreviewFile(w http.ResponseWriter, r *http.Request, name, path string) {
	f, stat, err := preview.OpenSafeRegularFile(path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	sniff := make([]byte, 512)
	n, _ := io.ReadFull(f, sniff)
	info := preview.Classify(name, sniff[:n])
	if !info.SafePreview {
		http.Error(w, "unsupported preview format", http.StatusUnsupportedMediaType)
		return
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		http.Error(w, "read failed", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", info.MimeType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "no-store")

	var rs io.ReadSeeker = f
	if info.Category == preview.CategoryText && stat.Size() > 512*1024 {
		rs = io.NewSectionReader(f, 0, 512*1024)
	}
	http.ServeContent(w, r, name, stat.ModTime(), rs)
}
