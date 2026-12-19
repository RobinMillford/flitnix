package server

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/itsyamin/flitnix/internal/session"
	flitsync "github.com/itsyamin/flitnix/internal/sync"
	"github.com/itsyamin/flitnix/internal/transfer"
)

func handleSyncDiff(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs == nil || svcs.Sync == nil {
			writeError(w, http.StatusNotFound, "folder synchronization unavailable")
			return
		}
		if sess.Kind() != session.KindDevice || sess.DeviceID() == "" {
			writeErrorCode(w, http.StatusForbidden, "sync requires an authenticated trusted device session", "untrusted_sync_peer")
			return
		}
		var req flitsync.DiffRequest
		if !decodeControlJSON(w, r, &req, "invalid sync diff request", rejectUnknownFields) {
			return
		}
		resp, err := svcs.Sync.HandleIncomingDiff(r.Context(), sess.DeviceID(), req)
		if err != nil {
			switch {
			case errors.Is(err, flitsync.ErrUntrustedPeer):
				writeErrorCode(w, http.StatusForbidden, err.Error(), "untrusted_sync_peer")
			case errors.Is(err, flitsync.ErrFolderPaused):
				writeErrorCode(w, http.StatusConflict, err.Error(), "sync_folder_paused")
			case errors.Is(err, flitsync.ErrFolderNotFound):
				writeError(w, http.StatusNotFound, err.Error())
			default:
				writeError(w, http.StatusBadRequest, err.Error())
			}
			return
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

func handleSyncFileGet(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil || svcs == nil || svcs.Sync == nil {
			writeError(w, http.StatusNotFound, "folder synchronization unavailable")
			return
		}
		if sess.Kind() != session.KindDevice || sess.DeviceID() == "" {
			writeErrorCode(w, http.StatusForbidden, "sync requires an authenticated trusted device session", "untrusted_sync_peer")
			return
		}
		folderID := r.URL.Query().Get("folderId")
		relPath := r.URL.Query().Get("path")
		wf, err := svcs.Sync.ResolveAuthorizedFolderForPeer(folderID, sess.DeviceID())
		if err != nil {
			writeError(w, http.StatusForbidden, err.Error())
			return
		}
		if wf.Direction != flitsync.DirectionTwoWay && wf.Direction != flitsync.DirectionOneWaySend {
			writeError(w, http.StatusForbidden, "sync folder direction does not allow pull")
			return
		}
		root, err := flitsync.CanonicalizeRoot(wf.LocalPath)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "sync folder root unavailable")
			return
		}
		targetPath, err := flitsync.ConfinePath(root, relPath)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		// openTrustedSource re-checks inode identity after opening, closing the
		// check/use gap where a path component could be swapped for a symlink
		// between ConfinePath and os.Open.
		f, openedInfo, err := openTrustedSource(targetPath)
		if err != nil {
			writeError(w, http.StatusNotFound, "file not found")
			return
		}
		defer f.Close()
		info := openedInfo
		snap := captureFileSnapshot(f, targetPath, info)

		bufPtr := transfer.GetCopyBuffer()
		defer transfer.PutCopyBuffer(bufPtr)
		buf := *bufPtr

		h := sha256.New()
		if _, err := io.CopyBuffer(h, f, buf); err != nil {
			writeError(w, http.StatusInternalServerError, "hash error")
			return
		}
		if !fileMatchesSnapshot(f, snap) {
			writeError(w, http.StatusConflict, "source file changed")
			return
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			writeError(w, http.StatusInternalServerError, "seek error")
			return
		}
		sumHex := hex.EncodeToString(h.Sum(nil))

		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
		w.Header().Set("X-Flitnix-SHA256", sumHex)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)

		var dst io.Writer = w
		if svcs.Bandwidth != nil {
			dst = svcs.Bandwidth.WrapDownloadWriter(r.Context(), w)
		}
		var written int64
		var sinceCheck int64
		lastCheck := time.Now()
		for written < info.Size() {
			if sinceCheck >= progressFlushBytes || time.Since(lastCheck) >= progressFlushEvery {
				sinceCheck = 0
				lastCheck = time.Now()
				if !fileMatchesSnapshot(f, snap) {
					abortResponse()
					return
				}
			}
			n, rerr := f.Read(buf)
			if n > 0 {
				wn, werr := dst.Write(buf[:n])
				written += int64(wn)
				sinceCheck += int64(wn)
				if werr != nil || wn != n {
					abortResponse()
					return
				}
			}
			if rerr != nil {
				if rerr == io.EOF && written == info.Size() {
					break
				}
				abortResponse()
				return
			}
		}
		if !fileMatchesSnapshot(f, snap) {
			abortResponse()
			return
		}
		if err := flushResponse(w); err != nil {
			abortResponse()
			return
		}
	}
}

func recordSyncCommit(svcs *Services, uploadID, sha256Hex string) {
	if svcs == nil || svcs.Sync == nil || svcs.Transfers == nil {
		return
	}
	if up, ok := svcs.Transfers.Get(uploadID); ok && up.SyncFolderID != "" && up.RelativePath != "" {
		svcs.Sync.RecordIncomingSync(up.SyncFolderID, up.RelativePath, sha256Hex)
	}
}
