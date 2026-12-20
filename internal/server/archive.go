package server

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/itsyamin/flitnix/internal/events"
	"github.com/itsyamin/flitnix/internal/guest"
	"github.com/itsyamin/flitnix/internal/session"
	"github.com/itsyamin/flitnix/internal/transfer"
)

const (
	// defaultArchiveName names an arbitrary multi-source selection.
	defaultArchiveName = "Flitnix-download.zip"

	// progressFlushBytes and progressFlushEvery throttle progress updates
	// while streaming: at most one mutex-guarded update per 4 MiB or per
	// 250 ms, never one per write.
	progressFlushBytes = 4 * 1024 * 1024
	progressFlushEvery = 250 * time.Millisecond

	// snapshotCheckBytes and snapshotCheckEvery throttle mid-stream fstat/lstat
	// mutation checks (stream start and EOF are always checked unconditionally).
	snapshotCheckBytes = 8 * 1024 * 1024
	snapshotCheckEvery = 250 * time.Millisecond
)

type phoneSourceJSON struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	RootName   string `json:"rootName,omitempty"`
	ItemCount  int    `json:"itemCount"`
	TotalBytes int64  `json:"totalBytes"`
}

func buildSourcesList(reg *transfer.Registry) []phoneSourceJSON {
	if reg == nil {
		return []phoneSourceJSON{}
	}
	sources := reg.ListSources()
	seen := make(map[string]bool, len(sources))
	out := make([]phoneSourceJSON, 0, len(sources))
	for _, source := range sources {
		seen[source.ID] = true
		var total int64
		for _, item := range source.Items {
			total += item.Size
		}
		out = append(out, phoneSourceJSON{source.ID, string(source.Kind), source.Name, source.RootName, len(source.Items), total})
	}
	for _, file := range reg.List() {
		if !seen[file.ID] {
			out = append(out, phoneSourceJSON{file.ID, string(transfer.SourceKindFile), file.Name, "", 1, file.Size})
		}
	}
	return out
}

func serveSourcesList(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, buildSourcesList(svcs.Registry))
	}
}

func serveSourceItemsFromRegistry(w http.ResponseWriter, r *http.Request, reg *transfer.Registry) {
	if reg == nil {
		writeError(w, http.StatusNotFound, "shared source or path not found")
		return
	}
	q := r.URL.Query()
	prefix := q.Get("prefix")
	cursor := 0
	if rawCursor := q.Get("cursor"); rawCursor != "" {
		v, err := strconv.Atoi(rawCursor)
		if err != nil || v < 0 {
			writeError(w, http.StatusBadRequest, "invalid cursor")
			return
		}
		cursor = v
	}
	limit := transfer.DefaultSourceBrowseLimit
	if rawLimit := q.Get("limit"); rawLimit != "" {
		v, err := strconv.Atoi(rawLimit)
		if err != nil || v <= 0 {
			writeError(w, http.StatusBadRequest, "invalid limit")
			return
		}
		limit = v
	}
	page, err := reg.BrowseSource(r.PathValue("id"), prefix, cursor, limit)
	if err != nil {
		switch {
		case errors.Is(err, transfer.ErrInvalidBrowsePrefix):
			writeError(w, http.StatusBadRequest, "invalid browse prefix")
		case errors.Is(err, transfer.ErrNotFound):
			writeError(w, http.StatusNotFound, "shared source or path not found")
		default:
			writeError(w, http.StatusInternalServerError, "could not browse shared source")
		}
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, page)
}

func serveSourceItems(svcs *Services) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		serveSourceItemsFromRegistry(w, r, svcs.Registry)
	}
}

type createGrantRequest struct {
	SourceIDs []string `json:"sourceIds"`
	SourceID  string   `json:"sourceId,omitempty"`
	ItemIDs   []string `json:"itemIds,omitempty"`
}
type createGrantResponse struct {
	DownloadURL string `json:"downloadUrl"`
	ProgressID  string `json:"progressId"`
	Archive     bool   `json:"archive"`
	Filename    string `json:"filename"`
	SHA256      string `json:"sha256,omitempty"`
}

type countingHasher struct {
	h       hash.Hash
	written int64
}

func (c *countingHasher) Write(p []byte) (n int, err error) {
	n, err = c.h.Write(p)
	c.written += int64(n)
	return n, err
}

func resolveGrantSources(reg *transfer.Registry, req createGrantRequest) ([]archiveSource, int, string) {
	if reg == nil {
		return nil, http.StatusNotFound, "source not found"
	}
	if len(req.ItemIDs) > 0 {
		sourceID := req.SourceID
		if sourceID == "" && len(req.SourceIDs) == 1 {
			sourceID = req.SourceIDs[0]
		}
		if sourceID == "" || (len(req.SourceIDs) > 1) || (req.SourceID != "" && len(req.SourceIDs) == 1 && req.SourceIDs[0] != req.SourceID) {
			return nil, http.StatusBadRequest, "invalid source selection"
		}
		source, resolved, err := reg.ResolveSourceItems(sourceID, req.ItemIDs)
		if err != nil {
			if errors.Is(err, transfer.ErrNotFound) {
				return nil, http.StatusNotFound, "source item not found"
			}
			return nil, http.StatusBadRequest, "invalid source selection"
		}
		if len(resolved) == 1 {
			name := cleanDownloadName(path.Base(resolved[0].RelativePath))
			if name == "" {
				name = "download"
			}
			return []archiveSource{{
				Kind: transfer.SourceKindFile,
				Name: name,
				File: transfer.SharedFile{
					ID:   resolved[0].ID,
					Name: name,
					Path: resolved[0].Path,
					Size: resolved[0].Size,
				},
			}}, 0, ""
		}
		return []archiveSource{{
			Kind:  transfer.SourceKindFolder,
			Name:  source.Name,
			Items: resolved,
		}}, 0, ""
	}
	if len(req.SourceIDs) == 0 || len(req.SourceIDs) > maxGrantSources {
		return nil, http.StatusBadRequest, "invalid source selection"
	}
	sources := make([]archiveSource, 0, len(req.SourceIDs))
	seen := make(map[string]bool, len(req.SourceIDs))
	for _, id := range req.SourceIDs {
		if id == "" || seen[id] {
			return nil, http.StatusBadRequest, "invalid source selection"
		}
		seen[id] = true
		if source, ok := reg.GetSource(id); ok {
			planned := archiveSource{Kind: source.Kind, Name: source.Name, Items: source.Items, Empty: source.EmptyDirs}
			if source.Kind == transfer.SourceKindFile && len(source.Items) == 1 {
				if f, ok := reg.Get(source.ID); ok {
					planned.File = f
				} else {
					planned.File = transfer.SharedFile{ID: source.ID, Name: source.Name, Path: source.Items[0].Path, Size: source.Items[0].Size}
				}
			}
			sources = append(sources, planned)
		} else if file, ok := reg.Get(id); ok {
			sources = append(sources, archiveSource{Kind: transfer.SourceKindFile, Name: file.Name, File: file})
		} else {
			return nil, http.StatusNotFound, "source not found"
		}
	}
	return sources, 0, ""
}

func createDownloadGrant(svcs *Services, grants *DownloadGrantStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if svcs.Visibility != nil {
			vis := svcs.Visibility.Evaluate()
			if vis.QRSharingPaused && sess.DeviceID() == "" {
				writeJSON(w, http.StatusForbidden, map[string]string{
					"code":  "qr_sharing_paused",
					"error": "QR sharing is paused on the desktop",
				})
				return
			}
		}
		var req createGrantRequest
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 512*1024)).Decode(&req) != nil {
			writeError(w, http.StatusBadRequest, "invalid source selection")
			return
		}

		sources, errCode, errMsg := resolveGrantSources(svcs.Registry, req)
		if errCode != 0 {
			writeError(w, errCode, errMsg)
			return
		}
		grant, progress, err := grants.create(sess, sources, grantFilename(sources))
		if err != nil {
			if errors.Is(err, errDownloadLimit) {
				writeErrorCode(w, http.StatusGone, "download limit reached for this session", "download_limit_reached")
				return
			}
			writeError(w, http.StatusConflict, err.Error())
			return
		}

		http.SetCookie(w, &http.Cookie{
			Name: grantCookieName, Value: grant.Secret,
			Path: "/api/downloads/" + grant.ID + "/content", HttpOnly: true,
			SameSite: http.SameSiteStrictMode, MaxAge: int(grantLifetime.Seconds()),
			Secure: r.TLS != nil,
		})
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusCreated, createGrantResponse{
			DownloadURL: "/api/downloads/" + grant.ID + "/content",
			ProgressID:  progress.ID,
			Archive:     grant.Archive,
			Filename:    grant.Filename,
		})
	}
}

func serveDownloadProgress(svcs *Services, grants *DownloadGrantStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sess := sessionFrom(r)
		if sess == nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		writeDownloadProgress(w, grants, r.PathValue("id"), sess.Key())
	}
}

func writeDownloadProgress(w http.ResponseWriter, grants *DownloadGrantStore, progressID, sessionKey string) {
	if grants == nil {
		writeError(w, http.StatusNotFound, "progress not found")
		return
	}
	p, ok := grants.getProgress(progressID, sessionKey)
	if !ok {
		writeError(w, http.StatusNotFound, "progress not found")
		return
	}
	resp := map[string]any{
		"id": p.ID, "totalBytes": p.Total, "processedBytes": p.Processed,
		"state": p.State, "error": p.Error,
	}
	if p.State == progressCompleted && p.SHA256 != "" {
		resp["sha256"] = p.SHA256
	}
	writeJSON(w, http.StatusOK, resp)
}

func buildArchiveEntries(sources []archiveSource) ([]archiveEntry, int64, error) {
	if len(sources) == 0 || len(sources) > maxGrantSources {
		return nil, 0, errors.New("invalid source selection")
	}
	used := make(map[string]bool)
	var entries []archiveEntry
	var total int64
	for _, source := range sources {
		if source.Kind == transfer.SourceKindFolder {
			root := uniqueName(source.Name, used)
			used[root+"/"] = true
			for _, dir := range source.Empty {
				name, err := safeArchivePath(root + "/" + dir + "/")
				if err != nil {
					return nil, 0, err
				}
				if !used[name] {
					used[name] = true
					entries = append(entries, archiveEntry{Name: name, Dir: true, ModTime: time.Unix(0, 0)})
				}
			}
			for _, item := range source.Items {
				if item.Size < 0 || total > (int64(^uint64(0)>>1))-item.Size {
					return nil, 0, errors.New("archive size overflow")
				}
				name, err := safeArchivePath(root + "/" + item.RelativePath)
				if err != nil {
					return nil, 0, err
				}
				name = uniqueArchiveName(name, used)
				used[name] = true
				var modTime time.Time
				if info, statErr := os.Stat(item.Path); statErr == nil {
					modTime = info.ModTime().Truncate(2 * time.Second)
				}
				entries = append(entries, archiveEntry{Name: name, Path: item.Path, Size: item.Size, ModTime: modTime})
				total += item.Size
			}
			if len(source.Items) == 0 && len(source.Empty) == 0 {
				entries = append(entries, archiveEntry{Name: root + "/", Dir: true, ModTime: time.Unix(0, 0)})
			}
		} else {
			if source.File.Size < 0 || total > (int64(^uint64(0)>>1))-source.File.Size {
				return nil, 0, errors.New("archive size overflow")
			}
			name := uniqueArchiveName(source.File.Name, used)
			if err := validateArchiveName(name); err != nil {
				return nil, 0, err
			}
			used[name] = true
			var modTime time.Time
			if info, statErr := os.Stat(source.File.Path); statErr == nil {
				modTime = info.ModTime().Truncate(2 * time.Second)
			}
			entries = append(entries, archiveEntry{Name: name, Path: source.File.Path, Size: source.File.Size, ModTime: modTime})
			total += source.File.Size
		}
		if len(entries) > transfer.MaxSourceItems+transfer.MaxSourceEmptyDirs {
			return nil, 0, errors.New("archive contains too many entries")
		}
	}
	return entries, total, nil
}

func uniqueName(name string, used map[string]bool) string {
	for i := 0; ; i++ {
		candidate := name
		if i > 0 {
			candidate = fmt.Sprintf("%s (%d)", name, i)
		}
		if !used[candidate+"/"] {
			return candidate
		}
	}
}

func uniqueArchiveName(name string, used map[string]bool) string {
	if !used[name] {
		return name
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 1; ; i++ {
		candidate := fmt.Sprintf("%s (%d)%s", stem, i, ext)
		if !used[candidate] {
			return candidate
		}
	}
}

// validateArchiveName keeps every archive entry inside the archive's intended
// directory structure. It rejects only what could escape that structure or
// misdescribe it: empty names, absolute paths, backslashes, and empty, "." or
// ".." components.
//
// It deliberately does NOT apply SanitizeRelativePath's extra cross-platform
// rules (colons, trailing dots/spaces, Windows device names). Those govern
// paths Flitnix WRITES to its own receive directory, where the receiver's
// filesystem has the final say. An archive entry name instead has to stay
// byte-identical to the desktop file the user selected: the registry admits a
// source through SanitizeName (which allows ':' — it is a legal Linux and
// macOS filename), and both the direct-download endpoint and
// Content-Disposition already carry such a name unchanged. Rejecting it only
// here made a shared file appear in the phone's list and then fail every
// download with an internal policy error, so a name the share path accepted
// must remain archivable.
func validateArchiveName(name string) error {
	if name == "" || len(name) > transfer.MaxRelativePathBytes || strings.HasPrefix(name, "/") || strings.Contains(name, `\`) {
		return errors.New("invalid archive entry name")
	}
	for _, part := range strings.Split(strings.TrimSuffix(name, "/"), "/") {
		if part == "" || part == "." || part == ".." {
			return errors.New("invalid archive entry name")
		}
	}
	return nil
}

func safeArchivePath(name string) (string, error) {
	name = strings.ReplaceAll(name, `\`, "/")
	if err := validateArchiveName(name); err != nil {
		return "", err
	}
	return name, nil
}

// ---- download filenames ----

// grantFilename chooses the browser's suggested save name from trusted,
// server-side source metadata only:
//
//   - one file: that file's name;
//   - one folder: the folder's own name plus ".zip";
//   - any other selection: defaultArchiveName.
//
// The phone never supplies it, and a name the user edits in a save dialog
// stays purely local.
func grantFilename(sources []archiveSource) string {
	if len(sources) == 1 {
		switch source := sources[0]; source.Kind {
		case transfer.SourceKindFile:
			if name := cleanDownloadName(source.File.Name); name != "" {
				return name
			}
			return "download"
		case transfer.SourceKindFolder:
			if name := zipFilename(source.Name); name != "" {
				return name
			}
		}
	}
	return defaultArchiveName
}

// zipFilename turns a folder name into "<name>.zip", clamped so the result
// stays within the filename length limit used everywhere else.
func zipFilename(base string) string {
	const ext = ".zip"
	name := cleanDownloadName(base)
	if name == "" {
		return ""
	}
	if limit := transfer.MaxFilenameBytes - len(ext); len(name) > limit {
		name = strings.TrimSpace(truncateUTF8(name, limit))
		if name == "" {
			return ""
		}
	}
	return name + ext
}

// truncateUTF8 cuts s to at most n bytes without splitting a rune.
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// cleanDownloadName makes a display name safe to place in a header and to
// hand a browser as a save name: invalid UTF-8 is repaired, control
// characters and path separators become '_', surrounding space is trimmed,
// and names that are empty or only dots are rejected (returned as "").
func cleanDownloadName(raw string) string {
	raw = strings.ToValidUTF8(raw, "_")
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r == '/' || r == '\\' || unicode.IsControl(r):
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	name := strings.TrimSpace(b.String())
	if strings.Trim(name, ".") == "" {
		return ""
	}
	return name
}

// contentDisposition builds an attachment header for a display name. It
// never embeds the raw name: the name is cleaned first, then emitted as a
// quoted ASCII fallback (via mime.FormatMediaType, which handles quoting)
// plus, whenever the fallback is lossy, an RFC 5987/6266 filename* parameter
// carrying the exact UTF-8 name. Modern browsers use filename*; old ones use
// the fallback.
func contentDisposition(name string) string {
	name = cleanDownloadName(name)
	if name == "" {
		name = "download"
	}
	fallback := asciiFallback(name)
	value := mime.FormatMediaType("attachment", map[string]string{"filename": fallback})
	if value == "" {
		value = "attachment"
	}
	if fallback != name {
		value += "; filename*=UTF-8''" + encodeRFC5987(name)
	}
	return value
}

func asciiFallback(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r < 0x20 || r > 0x7e, r == '"', r == '\\', r == '/', r == '%':
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// encodeRFC5987 percent-encodes every byte outside the RFC 5987 attr-char set.
func encodeRFC5987(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			strings.IndexByte("!#$&+-.^_`|~", c) >= 0:
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0x0f])
		}
	}
	return b.String()
}

// ---- streaming ----

// Public, path-free reasons recorded on a failed download. Errors from the
// filesystem carry absolute paths, so they are never stored or sent.
var (
	errDownloadCanceled  = errors.New("the download was canceled")
	errDownloadSession   = errors.New("the session ended during the download")
	errSourceUnavailable = errors.New("source file is unavailable")
	errSourceChanged     = errors.New("source file changed")
)

// writeFailure marks an error that came from writing to the browser (the
// peer went away or stalled) rather than from reading a source.
type writeFailure struct{ err error }

func (e writeFailure) Error() string { return "the connection ended before the download finished" }
func (e writeFailure) Unwrap() error { return e.err }

// failWriter tags every write error as a writeFailure.
type failWriter struct{ w io.Writer }

func (f failWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if err != nil {
		err = writeFailure{err}
	}
	return n, err
}

// publicDownloadError maps any streaming error to a message that is safe to
// show the phone.
func publicDownloadError(err error) string {
	var wf writeFailure
	switch {
	case errors.As(err, &wf):
		return wf.Error()
	case errors.Is(err, errDownloadCanceled), errors.Is(err, errDownloadSession),
		errors.Is(err, errSourceUnavailable), errors.Is(err, errSourceChanged):
		for _, known := range []error{errDownloadCanceled, errDownloadSession, errSourceUnavailable, errSourceChanged} {
			if errors.Is(err, known) {
				return known.Error()
			}
		}
	}
	return "the download could not be completed"
}

// guardedReader sits between a source file and the response. Each Read it
// stops the stream if the client disconnected or the session was revoked,
// converts raw filesystem errors into path-free ones, and reports progress
// in throttled batches (never per write).
type guardedReader struct {
	r           io.Reader
	f           *os.File
	snap        fileSnapshot
	ctx         context.Context
	sess        *session.Session
	activeCheck func() bool
	p           *archiveProgress
	pending     int64
	sinceCheck  int64
	checked     bool
	last        time.Time
	lastCheck   time.Time
}

func (g *guardedReader) Read(b []byte) (int, error) {
	if g.ctx.Err() != nil {
		return 0, errDownloadCanceled
	}
	if g.sess != nil && g.sess.Status() != session.StatusActive {
		return 0, errDownloadSession
	}
	if g.activeCheck != nil && !g.activeCheck() {
		return 0, errDownloadSession
	}
	if g.f != nil && g.snap.Info != nil && (!g.checked || g.sinceCheck >= snapshotCheckBytes || time.Since(g.lastCheck) >= snapshotCheckEvery) {
		g.checked = true
		g.sinceCheck = 0
		g.lastCheck = time.Now()
		if !fileMatchesSnapshot(g.f, g.snap) {
			return 0, errSourceChanged
		}
	}
	n, err := g.r.Read(b)
	if err != nil && err != io.EOF {
		err = errSourceUnavailable
	}
	if n > 0 {
		g.pending += int64(n)
		g.sinceCheck += int64(n)
		if g.pending >= progressFlushBytes || time.Since(g.last) >= progressFlushEvery {
			g.flush()
		}
	}
	if err == io.EOF && g.f != nil && g.snap.Info != nil && !fileMatchesSnapshot(g.f, g.snap) {
		return n, errSourceChanged
	}
	return n, err
}

func (g *guardedReader) flush() {
	if g.pending > 0 {
		updateProgress(g.p, g.pending)
		g.pending = 0
	}
	g.last = time.Now()
}

func updateProgress(p *archiveProgress, n int64) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.Processed += n
	processed := p.Processed
	p.Updated = p.now()
	p.mu.Unlock()
	if p.downloads != nil {
		p.downloads.Progress(p.downloadID, processed)
	}
}

func setProgressFailed(p *archiveProgress, reason string) {
	p.mu.Lock()
	processed := p.Processed
	p.State, p.Error, p.Updated = progressFailed, reason, p.now()
	p.mu.Unlock()
	if p.downloads != nil {
		p.downloads.Fail(p.downloadID, reason, processed)
	}
}

// finishProgress records the terminal state. A nil err is "completed" and is
// only ever passed after the whole body, including the ZIP central directory,
// was written and flushed to the connection.
func finishProgress(p *archiveProgress, err error) {
	finishProgressWithDigest(p, err, "")
}

func finishProgressWithDigest(p *archiveProgress, err error, sha256Hex string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.Updated = p.now()
	if err == nil {
		p.State, p.Error = progressCompleted, ""
		p.SHA256 = sha256Hex
		processed := p.Processed
		p.mu.Unlock()
		if p.downloads != nil {
			if sha256Hex != "" {
				p.downloads.FinishWithDigest(p.downloadID, processed, sha256Hex)
			} else {
				p.downloads.Finish(p.downloadID, processed)
			}
		}
		return
	}
	p.State, p.Error = progressFailed, publicDownloadError(err)
	p.SHA256 = ""
	processed := p.Processed
	reason := p.Error
	p.mu.Unlock()
	if p.downloads != nil {
		p.downloads.Fail(p.downloadID, reason, processed)
	}
}

// flushResponse pushes buffered bytes to the connection so a write failure in
// the tail of the body is observed here instead of after the handler claims
// success.
func flushResponse(w http.ResponseWriter) error {
	if err := http.NewResponseController(w).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return writeFailure{err}
	}
	return nil
}

func grantActiveCheck(grant downloadGrant) func() bool {
	if grant.GuestRoom == nil {
		return nil
	}
	room := grant.GuestRoom
	guestID := grant.GuestID
	return func() bool {
		return room.ValidateGuestApproved(guestID)
	}
}

// writeArchive streams the grant's immutable plan as an uncompressed ZIP
// directly into out. It never buffers the archive. On any error it returns
// WITHOUT closing the zip writer: a central directory written after a failure
// would make a truncated archive look complete.
func writeArchive(ctx context.Context, out io.Writer, grant downloadGrant, progress *archiveProgress) error {
	bw := transfer.GetBufioWriter(out)
	defer transfer.PutBufioWriter(bw)
	zw := zip.NewWriter(bw)
	bufPtr := transfer.GetCopyBuffer()
	defer transfer.PutCopyBuffer(bufPtr)
	buf := *bufPtr
	activeCheck := grantActiveCheck(grant)
	for _, entry := range grant.Entries {
		if ctx.Err() != nil {
			return errDownloadCanceled
		}
		header := &zip.FileHeader{Name: entry.Name, Method: zip.Store}
		if !entry.ModTime.IsZero() {
			header.Modified = entry.ModTime
		}
		if entry.Dir {
			header.SetMode(0o755 | os.ModeDir)
			if _, err := zw.CreateHeader(header); err != nil {
				_ = bw.Flush()
				return err
			}
			continue
		}
		if err := writeArchiveFile(ctx, zw, header, entry, grant.Sess, activeCheck, progress, buf); err != nil {
			// Flush already-emitted bytes (without calling zw.Close()) so HTTP
			// 200 OK headers reach the client before abortResponse() tears down
			// the socket; no central directory is ever written.
			_ = bw.Flush()
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return err
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	if progress != nil && progress.downloads != nil {
		progress.downloads.Finalize(progress.downloadID)
	}
	return nil
}

// predictArchiveSize computes the exact byte length of the ZIP stream produced
// by writeArchive (archive/zip with zip.Store, data descriptors, extended
// timestamps when ModTime is non-zero, and ZIP64 records when required by
// Go's archive/zip thresholds). It runs purely on grant metadata in O(entries)
// time with zero extra disk reads or buffering.
func predictArchiveSize(entries []archiveEntry) int64 {
	const (
		uint16Max          uint64 = 0xffff
		uint32Max          uint64 = 0xffffffff
		fileHeaderLen      uint64 = 30
		dataDescriptorLen  uint64 = 16
		dataDescriptor64   uint64 = 24
		directoryHeaderLen uint64 = 46
		directory64EndLen  uint64 = 56
		directory64LocLen  uint64 = 20
		directoryEndLen    uint64 = 22
		extTimeExtraLen    uint64 = 9 // 2 (ID) + 2 (size) + 1 (flags) + 4 (modtime)
	)
	var offset uint64
	var cdSize uint64
	usedZip64 := false
	for _, entry := range entries {
		nameLen := uint64(len(entry.Name))
		var extraLen uint64
		if !entry.ModTime.IsZero() {
			extraLen = extTimeExtraLen
		}
		entryOffset := offset
		// Local file header + data + optional data descriptor.
		offset += fileHeaderLen + nameLen + extraLen
		var dataSize uint64
		if !entry.Dir {
			dataSize = uint64(entry.Size)
			offset += dataSize
			if dataSize > uint32Max {
				offset += dataDescriptor64
			} else {
				offset += dataDescriptorLen
			}
		}
		// Central directory header (matching archive/zip.Writer.Close).
		var zip64ExtraPayload uint64
		if dataSize >= uint32Max {
			zip64ExtraPayload += 8 // uncompressed size
			zip64ExtraPayload += 8 // compressed size (Store: equal to uncompressed)
		}
		if entryOffset >= uint32Max {
			zip64ExtraPayload += 8
		}
		cdExtraLen := extraLen
		if zip64ExtraPayload > 0 {
			usedZip64 = true
			cdExtraLen += 4 + zip64ExtraPayload
		}
		cdSize += directoryHeaderLen + nameLen + cdExtraLen
	}
	records := uint64(len(entries))
	total := offset + cdSize
	if usedZip64 || records >= uint16Max || cdSize >= uint32Max || offset >= uint32Max {
		total += directory64EndLen + directory64LocLen
	}
	total += directoryEndLen
	return int64(total)
}

func writeArchiveFile(ctx context.Context, zw *zip.Writer, header *zip.FileHeader, entry archiveEntry, sess *session.Session, activeCheck func() bool, progress *archiveProgress, buf []byte) error {
	f, info, err := openTrustedSource(entry.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	if info.Size() != entry.Size {
		return errSourceChanged
	}
	// Keep header.Modified strictly consistent with buildArchiveEntries so
	// predictArchiveSize (and therefore Content-Length) matches byte-for-byte.
	if !entry.ModTime.IsZero() {
		header.Modified = entry.ModTime
	}
	snap := captureFileSnapshot(f, entry.Path, info)
	part, err := zw.CreateHeader(header)
	if err != nil {
		return err
	}
	// The plan fixed this entry's size. Reading no more than that keeps a
	// growing file from changing the archive; reading less is a changed file.
	// Passing f and snap lets guardedReader detect same-size in-place mutations
	// mid-stream and at EOF so a torn file is never sealed into the ZIP.
	src := &guardedReader{r: io.LimitReader(f, entry.Size), f: f, snap: snap, ctx: ctx, sess: sess, activeCheck: activeCheck, p: progress}
	n, err := io.CopyBuffer(part, src, buf)
	src.flush()
	if err != nil {
		return err
	}
	if n != entry.Size {
		return errSourceChanged
	}
	return nil
}

// abortResponse tears the connection down without a clean end-of-body, so the
// browser reports the download as failed instead of saving a truncated file.
func abortResponse() { panic(http.ErrAbortHandler) }

func writeGrantError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errGrantExpired):
		http.Error(w, "download expired", http.StatusGone)
	case errors.Is(err, errGrantBusy), errors.Is(err, errRoomBusy):
		http.Error(w, "another download is active", http.StatusConflict)
	case errors.Is(err, errGrantSession):
		http.Error(w, "session ended", http.StatusUnauthorized)
	default:
		http.Error(w, "download unavailable", http.StatusForbidden)
	}
}

func serveArchiveDownload(svcs *Services, grants *DownloadGrantStore, stall time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		grantID := r.PathValue("id")
		contCookieName := continuationCookiePrefix + grantID
		var grant downloadGrant
		var progress *archiveProgress
		var err error
		var isContinuation bool

		// Check for resource-specific continuation authorization first
		contCookie, cErr := r.Cookie(contCookieName)
		if cErr == nil && contCookie.Value != "" {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				w.Header().Set("Allow", "GET, HEAD")
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			grant, progress, err = grants.authorizeContinuation(grantID, contCookie.Value)
			if err != nil {
				writeGrantError(w, err)
				return
			}
			if grant.GuestRoom != nil {
				grants.finishStream(grantID)
				http.Error(w, "download unavailable", http.StatusForbidden)
				return
			}
			if grant.Sess != nil && !isRequestPINUnlocked(r, grant.Sess) {
				grants.finishStream(grantID)
				writeErrorCode(w, http.StatusForbidden, "PIN required to unlock this session", "pin_required")
				return
			}
			isContinuation = true
			defer grants.finishStream(grantID)
		} else {
			// Initial grant redemption path: only GET can consume single-use initial grant
			if r.Method != http.MethodGet {
				w.Header().Set("Allow", http.MethodGet)
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			cookie, gErr := r.Cookie(grantCookieName)
			if gErr != nil {
				http.Error(w, "download unavailable", http.StatusUnauthorized)
				return
			}
			grant, progress, err = grants.redeem(grantID, cookie.Value)
			if err != nil {
				writeGrantError(w, err)
				return
			}
			defer grants.finish(grant)
			defer grants.finishStream(grantID)
			if grant.GuestRoom != nil {
				http.Error(w, "download unavailable", http.StatusForbidden)
				return
			}
			if grant.Sess != nil && !isRequestPINUnlocked(r, grant.Sess) {
				grants.finishQuota(grant, false)
				writeErrorCode(w, http.StatusForbidden, "PIN required to unlock this session", "pin_required")
				return
			}

			// Issue resource-specific continuation cookie on successful initial redemption
			if grant.ContinuationTicket != "" {
				http.SetCookie(w, &http.Cookie{
					Name:     contCookieName,
					Value:    grant.ContinuationTicket,
					Path:     "/api/downloads/" + grantID,
					MaxAge:   int(continuationMaxAge.Seconds()),
					HttpOnly: true,
					SameSite: http.SameSiteStrictMode,
					Secure:   r.TLS != nil,
				})
			}
		}

		streamAuthorizedGrant(svcs, grants, stall, w, r, grant, progress, isContinuation)
	}
}

func serveGuestArchiveDownload(svcs *Services, grants *DownloadGrantStore, stall time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := guestTokenFromRequest(r)
		if token == "" {
			writeError(w, http.StatusUnauthorized, "missing guest credential")
			return
		}
		if svcs == nil || svcs.GuestManager == nil || grants == nil {
			writeError(w, http.StatusNotFound, "guest room service unavailable")
			return
		}
		room, g, err := svcs.GuestManager.ValidateGuest(token)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if g.State != guest.GuestApproved {
			writeError(w, http.StatusForbidden, "guest is not approved for download")
			return
		}
		if !room.AllowsDownload() {
			writeErrorCode(w, http.StatusForbidden, "downloads are disabled in upload-only rooms", "room_upload_only")
			return
		}

		grantID := r.PathValue("id")
		contCookieName := continuationCookiePrefix + grantID
		var grant downloadGrant
		var progress *archiveProgress
		var isContinuation bool

		contCookie, cErr := r.Cookie(contCookieName)
		if cErr == nil && contCookie.Value != "" {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				w.Header().Set("Allow", "GET, HEAD")
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			grant, progress, err = grants.authorizeContinuation(grantID, contCookie.Value)
			if err != nil {
				writeGrantError(w, err)
				return
			}
			if grant.GuestRoom == nil || grant.GuestRoom.ID != room.ID || grant.GuestID != g.ID {
				grants.finishStream(grantID)
				http.Error(w, "download unavailable", http.StatusForbidden)
				return
			}
			isContinuation = true
			defer grants.finishStream(grantID)
		} else {
			if r.Method != http.MethodGet {
				w.Header().Set("Allow", http.MethodGet)
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			cookie, gErr := r.Cookie(grantCookieName)
			if gErr != nil {
				http.Error(w, "download unavailable", http.StatusUnauthorized)
				return
			}
			grant, progress, err = grants.redeem(grantID, cookie.Value)
			if err != nil {
				writeGrantError(w, err)
				return
			}
			defer grants.finish(grant)
			defer grants.finishStream(grantID)
			if grant.GuestRoom == nil || grant.GuestRoom.ID != room.ID || grant.GuestID != g.ID {
				http.Error(w, "download unavailable", http.StatusForbidden)
				return
			}

			if grant.ContinuationTicket != "" {
				http.SetCookie(w, &http.Cookie{
					Name:     contCookieName,
					Value:    grant.ContinuationTicket,
					Path:     "/guest-api/downloads/" + grantID,
					MaxAge:   int(continuationMaxAge.Seconds()),
					HttpOnly: true,
					SameSite: http.SameSiteStrictMode,
					Secure:   r.TLS != nil,
				})
			}
		}

		streamAuthorizedGrant(svcs, grants, stall, w, r, grant, progress, isContinuation)
	}
}

func endSessionForDownloadLimit(svcs *Services, grants *DownloadGrantStore, sess *session.Session) {
	if svcs == nil || sess == nil {
		return
	}
	if grants != nil {
		grants.RevokeSession(sess.Key())
	}
	if svcs.Sessions != nil {
		_ = svcs.Sessions.RevokeSession(sess)
	}
	svcs.EmitPersonal(sess.Key(), events.TypeSessionEnded, map[string]any{
		"key":    sess.Key(),
		"reason": "download_limit_reached",
	})
}

func streamAuthorizedGrant(svcs *Services, grants *DownloadGrantStore, stall time.Duration, w http.ResponseWriter, r *http.Request, grant downloadGrant, progress *archiveProgress, isContinuation bool) {
	// Pin session during stream
	if grant.Sess != nil {
		grant.Sess.Begin()
		defer grant.Sess.End()
	}
	var downloadCompleted bool
	if grant.GuestRoom != nil {
		grant.GuestRoom.RecordDownloadStart()
	}
	defer func() {
		_, autoEnd := grants.finishQuota(grant, downloadCompleted)
		if autoEnd && grant.Sess != nil {
			go endSessionForDownloadLimit(svcs, grants, grant.Sess)
		}
	}()
	if svcs.Inhibitor != nil {
		pLease, pErr := svcs.Inhibitor.Acquire("Downloading " + grant.Filename)
		if pErr != nil && svcs.Diagnose != nil {
			svcs.Diagnose("power inhibitor acquire failed: %v", pErr)
		} else if pLease != nil {
			defer pLease.Release()
		}
	}

	effStall := effectiveDownloadStall(svcs, stall)
	rawOut := &stallWriter{w: w, rc: http.NewResponseController(w), stall: effStall}
	var baseOut io.Writer = rawOut
	if svcs != nil && svcs.Bandwidth != nil {
		baseOut = svcs.Bandwidth.WrapDownloadWriter(r.Context(), rawOut)
	}
	out := failWriter{baseOut}
	h := w.Header()
	h.Set("Content-Disposition", contentDisposition(grant.Filename))
	h.Set("Cache-Control", "no-store")
	h.Set("X-Type-Options", "nosniff")
	h.Set("X-Content-Type-Options", "nosniff")
	activeCheck := grantActiveCheck(grant)

	if grant.Archive || len(grant.Entries) != 1 {
		// Tier 3: Dynamic uncompressed ZIP archive (zip.Store).
		// Because every entry size is fixed in grant.Entries, the exact wire
		// length is known up front with zero extra disk reads or buffering.
		// Advertising Content-Length lets browsers and download managers show
		// real progress/ETA and reliably detect any truncated stream instead of
		// saving an unextractable ZIP. Per RFC 9112 §6.3, Trailer is omitted
		// when Content-Length is set; the verified SHA-256 is published on
		// /api/download-progress/{id} after the stream flushes cleanly.
		h.Set("Accept-Ranges", "none")
		h.Set("Content-Type", "application/zip")
		archiveLen := predictArchiveSize(grant.Entries)
		if archiveLen >= 0 {
			h.Set("Content-Length", strconv.FormatInt(archiveLen, 10))
		}
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusOK)

		passHasher := sha256.New()
		teeOut := io.MultiWriter(out, passHasher)
		err := writeArchive(r.Context(), teeOut, grant, progress)
		if err == nil {
			err = flushResponse(w)
		}
		if err == nil {
			actualSHA256 := hex.EncodeToString(passHasher.Sum(nil))
			finishProgressWithDigest(progress, nil, actualSHA256)
			downloadCompleted = true
		} else {
			finishProgressWithDigest(progress, err, "")
			abortResponse()
		}
		return
	}

	// Single-file download: open source
	entry := grant.Entries[0]
	f, info, err := openTrustedSource(entry.Path)
	if err != nil {
		http.Error(w, "source unavailable", http.StatusGone)
		finishProgressWithDigest(progress, err, "")
		return
	}
	defer f.Close()

	if info.Size() != entry.Size && (!isContinuation || r.Header.Get("If-Range") == "") {
		http.Error(w, "source changed", http.StatusGone)
		finishProgressWithDigest(progress, errSourceChanged, "")
		return
	}

	if svcs.Downloads != nil && grant.DownloadID != "" {
		svcs.Downloads.Begin(grant.DownloadID)
	}

	// Tier 1: Verified content SHA-256 AND genuine OS-enforced immutability
	isImmutable := false
	if grant.SHA256 != "" {
		if grants != nil && grants.hasContinuationLock(grant.ID) {
			isImmutable = true
		} else {
			var lock io.Closer
			isImmutable, lock = isOSImmutable(f, entry.Path)
			if isImmutable && lock != nil && grants != nil {
				grants.attachContinuationLock(grant.ID, lock)
			}
		}
	}

	if isImmutable {
		h.Set("ETag", fmt.Sprintf("\"sha256-%s\"", grant.SHA256))
		h.Set("Accept-Ranges", "bytes")
		contentType := mime.TypeByExtension(filepath.Ext(grant.Filename))
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		h.Set("Content-Type", contentType)
		// The digest is known up front on immutable files, so expose it as a
		// regular header rather than a trailer (Content-Length is present).
		if digestHdr := transfer.FormatContentDigest(grant.SHA256); digestHdr != "" {
			h.Set("Content-Digest", digestHdr)
		}
		h.Set("X-Content-SHA256", grant.SHA256)

		seeker := &progressSeeker{
			r:           f,
			ctx:         r.Context(),
			sess:        grant.Sess,
			activeCheck: activeCheck,
			p:           progress,
			total:       info.Size(),
			bw:          svcs.Bandwidth,
		}
		http.ServeContent(w, r, grant.Filename, info.ModTime(), seeker)
		seeker.flush()
		if r.Method != http.MethodHead && r.Context().Err() == nil && seeker.read > 0 && seeker.rangeStart+seeker.read == info.Size() {
			finishProgressWithDigest(progress, nil, grant.SHA256)
			downloadCompleted = true
		} else if r.Method != http.MethodHead && info.Size() == 0 {
			finishProgressWithDigest(progress, nil, grant.SHA256)
			downloadCompleted = true
		}
		return
	}

	// Tier 2: Mutable single file with strong metadata ETag, HTTP Range/If-Range resumption,
	// and mid-stream mutation protection.
	snap := captureFileSnapshot(f, entry.Path, info)
	h.Set("ETag", snap.ETag)
	h.Set("Accept-Ranges", "bytes")
	if shouldUseRangeServeContent(r, snap.ETag, info.ModTime()) {
		seeker := &guardedRangeSeeker{
			f:           f,
			snap:        snap,
			ctx:         r.Context(),
			sess:        grant.Sess,
			activeCheck: activeCheck,
			p:           progress,
			downloads:   svcs.Downloads,
			bw:          svcs.Bandwidth,
		}
		h.Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, grant.Filename, info.ModTime(), seeker)
		seeker.flush()
		if seeker.err != nil {
			finishProgressWithDigest(progress, seeker.err, "")
			abortResponse()
			return
		}
		if r.Method != http.MethodHead && r.Context().Err() == nil && seeker.read > 0 && seeker.rangeStart+seeker.read == info.Size() {
			finishProgressWithDigest(progress, nil, "")
			downloadCompleted = true
		} else if r.Method != http.MethodHead && info.Size() == 0 {
			finishProgressWithDigest(progress, nil, "")
			downloadCompleted = true
		}
		return
	}
	started, err := streamSingleFileWithSnapshot(r.Context(), r.Method, w, out, grant, progress, f, snap)
	if err == nil && r.Method != http.MethodHead {
		downloadCompleted = true
	}
	if err != nil && !started {
		finishProgressWithDigest(progress, err, "")
	}
	if err != nil && started {
		abortResponse()
	}
}

type progressSeeker struct {
	r           *os.File
	ctx         context.Context
	sess        *session.Session
	activeCheck func() bool
	p           *archiveProgress
	bw          *transfer.BandwidthController
	total       int64
	read        int64
	curOffset   int64
	rangeStart  int64
	started     bool
	last        time.Time
}

func (s *progressSeeker) Read(p []byte) (n int, err error) {
	if s.ctx != nil && s.ctx.Err() != nil {
		return 0, s.ctx.Err()
	}
	if s.sess != nil && s.sess.Status() != session.StatusActive {
		return 0, errDownloadSession
	}
	if s.activeCheck != nil && !s.activeCheck() {
		return 0, errDownloadSession
	}
	if !s.started {
		s.started = true
		s.rangeStart = s.curOffset
	}
	n, err = s.r.Read(p)
	if n > 0 && s.bw != nil {
		if werr := s.bw.WaitDownload(s.ctx, n); werr != nil {
			return 0, werr
		}
	}
	if n > 0 {
		s.read += int64(n)
		s.curOffset += int64(n)
		now := time.Now()
		if s.p != nil && (s.read%progressFlushBytes < int64(n) || now.Sub(s.last) >= progressFlushEvery) {
			s.last = now
			s.p.mu.Lock()
			s.p.Processed = s.read
			s.p.Updated = now
			if s.p.downloads != nil {
				s.p.downloads.Progress(s.p.downloadID, s.read)
			}
			s.p.mu.Unlock()
		}
	}
	return n, err
}

func (s *progressSeeker) Seek(offset int64, whence int) (int64, error) {
	pos, err := s.r.Seek(offset, whence)
	if err == nil {
		s.curOffset = pos
	}
	return pos, err
}

func (s *progressSeeker) flush() {
	if s.p != nil {
		s.p.mu.Lock()
		s.p.Processed = s.read
		s.p.Updated = time.Now()
		if s.p.downloads != nil {
			s.p.downloads.Progress(s.p.downloadID, s.read)
		}
		s.p.mu.Unlock()
	}
}

func streamSingleFile(ctx context.Context, w http.ResponseWriter, out io.Writer, grant downloadGrant, progress *archiveProgress) (started bool, err error) {
	entry := grant.Entries[0]
	f, info, err := openTrustedSource(entry.Path)
	if err != nil {
		http.Error(w, "source unavailable", http.StatusGone)
		return false, err
	}
	defer f.Close()
	if info.Size() != entry.Size {
		http.Error(w, "source changed", http.StatusGone)
		return false, errSourceChanged
	}
	snap := captureFileSnapshot(f, entry.Path, info)
	return streamSingleFileWithSnapshot(ctx, http.MethodGet, w, out, grant, progress, f, snap)
}

// streamSingleFileWithHandle serves one regular file with a Content-Length so a short
// body is detectable by the browser.
func streamSingleFileWithHandle(ctx context.Context, method string, w http.ResponseWriter, out io.Writer, grant downloadGrant, progress *archiveProgress, f *os.File, size int64) (started bool, err error) {
	return streamSingleFileWithSnapshot(ctx, method, w, out, grant, progress, f, fileSnapshot{Size: size})
}

func streamSingleFileWithSnapshot(ctx context.Context, method string, w http.ResponseWriter, out io.Writer, grant downloadGrant, progress *archiveProgress, f *os.File, snap fileSnapshot) (started bool, err error) {
	size := snap.Size
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	if method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return true, nil
	}
	// Small files can expose Content-Digest as a regular header with one extra
	// cached read. Large files stay single-pass and record their verified
	// digest on the progress resource after streaming.
	if size > 0 && size <= 1<<20 {
		pre := sha256.New()
		if _, err := io.Copy(pre, io.NewSectionReader(f, 0, size)); err == nil {
			if _, err := f.Seek(0, io.SeekStart); err == nil {
				if digestHdr := transfer.FormatContentDigest(hex.EncodeToString(pre.Sum(nil))); digestHdr != "" {
					h.Set("Content-Digest", digestHdr)
				}
			}
		}
	}
	w.WriteHeader(http.StatusOK)

	src := &guardedReader{r: io.LimitReader(f, size), f: f, snap: snap, ctx: ctx, sess: grant.Sess, activeCheck: grantActiveCheck(grant), p: progress}
	var (
		n            int64
		actualSHA256 string
	)
	err = nil
	var pipeHash *transfer.PipelinedSHA256
	if size >= transfer.AsyncHashMinBytes {
		bufPtr0 := transfer.GetCopyBuffer()
		defer transfer.PutCopyBuffer(bufPtr0)
		bufPtr1 := transfer.GetCopyBuffer()
		defer transfer.PutCopyBuffer(bufPtr1)
		bufs := [2][]byte{*bufPtr0, *bufPtr1}
		pipeHash = transfer.NewPipelinedSHA256()
		defer pipeHash.Close()
		idx := 0
		for {
			buf := bufs[idx]
			nr, rerr := src.Read(buf)
			if nr > 0 {
				pipeHash.Submit(buf[:nr])
				nw, werr := out.Write(buf[:nr])
				n += int64(nw)
				if werr != nil {
					err = werr
					break
				}
				if nw != nr {
					err = io.ErrShortWrite
					break
				}
				idx ^= 1
			}
			if rerr != nil {
				if rerr != io.EOF {
					err = rerr
				}
				break
			}
		}
	} else {
		streamHasher := sha256.New()
		teeOut := io.MultiWriter(out, streamHasher)
		bufPtr := transfer.GetCopyBuffer()
		defer transfer.PutCopyBuffer(bufPtr)
		buf := *bufPtr
		n, err = io.CopyBuffer(teeOut, src, buf)
		if err == nil {
			actualSHA256 = hex.EncodeToString(streamHasher.Sum(nil))
		}
	}
	src.flush()
	// A client that received the whole body can close the connection before
	// the final read returns io.EOF. In that case the read layer reports a
	// cancellation even though every byte was already written; treating it as
	// a failure would leave the quota reservation orphaned and skip auto-end.
	if err != nil && n == size && (errors.Is(err, errDownloadCanceled) || errors.Is(err, context.Canceled)) {
		err = nil
	}
	if err != nil {
		finishProgressWithDigest(progress, err, "")
		return true, err
	}
	if n != size || (snap.Info != nil && !fileMatchesSnapshot(f, snap)) {
		finishProgressWithDigest(progress, errSourceChanged, "")
		return true, errSourceChanged
	}
	if pipeHash != nil {
		actualSHA256 = hex.EncodeToString(pipeHash.Sum(nil))
	}
	if ferr := flushResponse(w); ferr != nil {
		finishProgressWithDigest(progress, ferr, "")
		return true, ferr
	}
	// Content-Length is required on single-file downloads, so HTTP/1.1 cannot
	// also deliver trailers. The verified digest is recorded on the progress
	// resource instead; see /api/download-progress/{id}.
	finishProgressWithDigest(progress, nil, actualSHA256)
	return true, nil
}

// openTrustedSource opens a planned source for reading. It refuses anything
// that is not a regular file at the moment of opening (symlinks, devices,
// sockets) and re-checks the opened handle against the lstat result so a swap
// between the two is caught. Errors carry no filesystem path.
func openTrustedSource(path string) (*os.File, os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, nil, errSourceUnavailable
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, errSourceUnavailable
	}
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, errSourceChanged
	}
	return f, opened, nil
}
