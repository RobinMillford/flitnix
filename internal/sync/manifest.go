package sync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	stdsync "sync"
	"time"

	"github.com/itsyamin/flitnix/internal/transfer"
)

// CanonicalizeRoot resolves and validates an explicitly approved folder root.
// It rejects non-existent paths, regular files, and root paths that cannot be resolved.
func CanonicalizeRoot(rootPath string) (string, error) {
	trimmed := strings.TrimSpace(rootPath)
	if trimmed == "" {
		return "", ErrInvalidFolderRoot
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidFolderRoot, err)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidFolderRoot, err)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("%w: must be an existing directory", ErrInvalidFolderRoot)
	}
	return filepath.Clean(resolved), nil
}

// ConfinePath validates relSlash against traversal, temp-file exclusions, and
// symlink escapes, returning the confined OS path inside canonicalRoot.
func ConfinePath(canonicalRoot, relSlash string) (string, error) {
	if canonicalRoot == "" {
		return "", ErrInvalidFolderRoot
	}
	cleanRel, err := transfer.SanitizeRelativePath(relSlash)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrPathTraversal, err)
	}
	parts := strings.Split(cleanRel, "/")
	for _, p := range parts {
		if IsIgnoredSyncName(p) {
			return "", fmt.Errorf("%w: ignored temporary or system name %q", ErrPathTraversal, p)
		}
	}

	target := filepath.Join(canonicalRoot, filepath.FromSlash(cleanRel))
	relBack, err := filepath.Rel(canonicalRoot, target)
	if err != nil || relBack == ".." || strings.HasPrefix(relBack, ".."+string(filepath.Separator)) {
		return "", ErrPathTraversal
	}

	// Walk every existing segment below canonicalRoot with Lstat to reject symlinks.
	cur := canonicalRoot
	for i, seg := range parts {
		cur = filepath.Join(cur, seg)
		info, lerr := os.Lstat(cur)
		if lerr != nil {
			if os.IsNotExist(lerr) {
				// Remaining segments do not exist yet; safe since existing prefix had no symlinks.
				break
			}
			return "", lerr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", ErrSymlinkEscape
		}
		if i < len(parts)-1 && !info.IsDir() {
			return "", fmt.Errorf("%w: parent component is not a directory", ErrInvalidFolderRoot)
		}
	}

	if parentResolved, perr := filepath.EvalSymlinks(filepath.Dir(target)); perr == nil {
		prel, rerr := filepath.Rel(canonicalRoot, parentResolved)
		if rerr != nil || prel == ".." || strings.HasPrefix(prel, ".."+string(filepath.Separator)) {
			return "", ErrSymlinkEscape
		}
	}

	return target, nil
}

// IsIgnoredSyncName reports whether a path segment is an incomplete staging,
// editor swap, or OS metadata file that must never be synchronized.
func IsIgnoredSyncName(name string) bool {
	if name == "" {
		return true
	}
	lower := strings.ToLower(name)
	switch lower {
	case ".ds_store", "thumbs.db", "desktop.ini", ".git", ".flitnix-sync", ".flitnix-part":
		return true
	}
	if strings.HasPrefix(lower, "~$") || strings.HasPrefix(lower, ".flitnix-") {
		return true
	}
	if strings.HasSuffix(lower, ".part") ||
		strings.HasSuffix(lower, ".meta") ||
		strings.HasSuffix(lower, ".tmp") ||
		strings.HasSuffix(lower, ".temp") ||
		strings.HasSuffix(lower, ".crdownload") ||
		strings.HasSuffix(lower, ".download") ||
		strings.HasSuffix(lower, ".swp") ||
		strings.HasSuffix(lower, ".swo") ||
		strings.HasSuffix(lower, "~") {
		return true
	}
	return false
}

// HashCache caches SHA-256 digests keyed by relative path + (size, modTimeMs)
// so incremental scans avoid re-hashing unmodified files.
type HashCache struct {
	mu      stdsync.Mutex
	entries map[string]cachedHash
}

type cachedHash struct {
	size      int64
	modTimeMs int64
	sha256    string
}

// NewHashCache allocates a bounded HashCache.
func NewHashCache() *HashCache {
	return &HashCache{
		entries: make(map[string]cachedHash),
	}
}

func (c *HashCache) get(rel string, size, modMs int64) (string, bool) {
	if c == nil {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[rel]
	if ok && e.size == size && e.modTimeMs == modMs && e.sha256 != "" {
		return e.sha256, true
	}
	return "", false
}

func (c *HashCache) put(rel string, size, modMs int64, sha string) {
	if c == nil || sha == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= MaxManifestFiles*2 {
		c.entries = make(map[string]cachedHash)
	}
	c.entries[rel] = cachedHash{size: size, modTimeMs: modMs, sha256: sha}
}

// hashFileStable streams a regular file through SHA-256 using a bounded 64 KiB
// buffer and detects concurrent modifications (partial writes) during hashing.
func hashFileStable(path string, expectedSize, expectedModMs int64) (string, error) {
	// Lstat before opening and compare inode identity afterwards: a path that
	// was a regular file during the walk can be swapped for a symlink before
	// the hash read. Without this check the digest could cover bytes outside
	// the canonical watch root.
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() {
		return "", errors.New("sync: file is no longer a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(before, opened) || !opened.Mode().IsRegular() {
		return "", errors.New("sync: file changed during hashing")
	}

	h := sha256.New()
	buf := make([]byte, 64*1024)
	n, err := io.CopyBuffer(h, f, buf)
	if err != nil {
		return "", err
	}
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() || n != st.Size() || st.Size() != expectedSize || st.ModTime().UnixMilli() != expectedModMs {
		return "", errors.New("sync: file modified during read (partial write)")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// BuildManifest walks canonicalRoot safely (rejecting symlinks and temp files)
// and builds a deterministic Manifest using bounded concurrency (2 hash workers).
func BuildManifest(ctx context.Context, folderID, rootPath string, cache *HashCache) (Manifest, error) {
	canonicalRoot, err := CanonicalizeRoot(rootPath)
	if err != nil {
		return Manifest{}, err
	}

	type fileJob struct {
		rel   string
		path  string
		size  int64
		modMs int64
	}
	var jobs []fileJob

	err = filepath.WalkDir(canonicalRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil {
			return nil
		}
		if p == canonicalRoot {
			return nil
		}
		name := d.Name()
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if IsIgnoredSyncName(name) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if len(jobs) >= MaxManifestFiles {
			return errors.New("sync: watch folder exceeds maximum tracked file count")
		}
		info, ierr := d.Info()
		if ierr != nil || !info.Mode().IsRegular() {
			return nil
		}
		relOS, rerr := filepath.Rel(canonicalRoot, p)
		if rerr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(relOS)
		if _, cerr := ConfinePath(canonicalRoot, relSlash); cerr != nil {
			return nil
		}
		jobs = append(jobs, fileJob{
			rel:   relSlash,
			path:  p,
			size:  info.Size(),
			modMs: info.ModTime().UnixMilli(),
		})
		return nil
	})
	if err != nil {
		return Manifest{}, err
	}

	entries := make([]ManifestEntry, 0, len(jobs))
	var outMu stdsync.Mutex
	jobCh := make(chan fileJob)
	var wg stdsync.WaitGroup

	workers := 2
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobCh {
				if ctx.Err() != nil {
					return
				}
				sum, ok := cache.get(j.rel, j.size, j.modMs)
				if !ok {
					var herr error
					sum, herr = hashFileStable(j.path, j.size, j.modMs)
					if herr != nil {
						continue
					}
					cache.put(j.rel, j.size, j.modMs, sum)
				}
				outMu.Lock()
				entries = append(entries, ManifestEntry{
					RelativePath: j.rel,
					Size:         j.size,
					ModTimeMs:    j.modMs,
					SHA256:       sum,
				})
				outMu.Unlock()
			}
		}()
	}

	for _, j := range jobs {
		select {
		case <-ctx.Done():
			close(jobCh)
			wg.Wait()
			return Manifest{}, ctx.Err()
		case jobCh <- j:
		}
	}
	close(jobCh)
	wg.Wait()

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].RelativePath < entries[j].RelativePath
	})

	return Manifest{
		FolderID:    folderID,
		GeneratedAt: time.Now().UTC(),
		Entries:     entries,
	}, nil
}

// ComputeDiff compares an incoming peer manifest against the local manifest,
// enforcing non-destructive defaults, duplicate skipping (G18), and explicit
// authorization checks before any deletion action is ever emitted.
func ComputeDiff(local Manifest, req DiffRequest, conflictPolicy transfer.ConflictPolicy) DiffResponse {
	dir := NormalizeDirection(req.Direction)
	localMap := make(map[string]ManifestEntry, len(local.Entries))
	for _, e := range local.Entries {
		localMap[e.RelativePath] = e
	}
	remoteMap := make(map[string]ManifestEntry, len(req.Entries))
	for _, e := range req.Entries {
		clean, err := transfer.SanitizeRelativePath(e.RelativePath)
		if err != nil {
			continue
		}
		parts := strings.Split(clean, "/")
		ignored := false
		for _, p := range parts {
			if IsIgnoredSyncName(p) {
				ignored = true
				break
			}
		}
		if ignored {
			continue
		}
		e.RelativePath = clean
		remoteMap[clean] = e
	}

	var items []DiffItem
	seen := make(map[string]bool)

	for rel, re := range remoteMap {
		seen[rel] = true
		le, exists := localMap[rel]

		if re.Deleted {
			if dir == DirectionTwoWay && req.TwoWayDeleteAuthorized && exists {
				items = append(items, DiffItem{
					RelativePath: rel,
					Action:       ActionDelete,
					Reason:       "authorized_two_way_delete",
					LocalSize:    le.Size,
					LocalSHA256:  le.SHA256,
				})
			} else if exists {
				items = append(items, DiffItem{
					RelativePath: rel,
					Action:       ActionSkip,
					Reason:       "deletion_not_authorized",
				})
			}
			continue
		}

		if !exists {
			if dir == DirectionOneWayReceive {
				items = append(items, DiffItem{
					RelativePath: rel,
					Action:       ActionSkip,
					Reason:       "one_way_receive_only",
				})
				continue
			}
			items = append(items, DiffItem{
				RelativePath:    rel,
				Action:          ActionUpload,
				Reason:          "missing_on_receiver",
				RemoteSize:      re.Size,
				RemoteModTimeMs: re.ModTimeMs,
				RemoteSHA256:    re.SHA256,
			})
			continue
		}

		if le.Size == re.Size && strings.EqualFold(le.SHA256, re.SHA256) && re.SHA256 != "" {
			items = append(items, DiffItem{
				RelativePath: rel,
				Action:       ActionSkip,
				Reason:       "identical_sha256",
				LocalSize:    le.Size,
				LocalSHA256:  le.SHA256,
			})
			continue
		}

		// Files differ.
		if dir == DirectionTwoWay && le.ModTimeMs > re.ModTimeMs {
			items = append(items, DiffItem{
				RelativePath:    rel,
				Action:          ActionPull,
				Reason:          "receiver_newer",
				RemoteSize:      re.Size,
				RemoteModTimeMs: re.ModTimeMs,
				RemoteSHA256:    re.SHA256,
				LocalSize:       le.Size,
				LocalModTimeMs:  le.ModTimeMs,
				LocalSHA256:     le.SHA256,
			})
			continue
		}

		if conflictPolicy == transfer.ConflictKeepBoth && exists {
			items = append(items, DiffItem{
				RelativePath:    rel,
				Action:          ActionConflict,
				Reason:          "keep_both_conflict",
				RemoteSize:      re.Size,
				RemoteModTimeMs: re.ModTimeMs,
				RemoteSHA256:    re.SHA256,
				LocalSize:       le.Size,
				LocalModTimeMs:  le.ModTimeMs,
				LocalSHA256:     le.SHA256,
			})
			continue
		}

		items = append(items, DiffItem{
			RelativePath:    rel,
			Action:          ActionUpload,
			Reason:          "content_changed",
			RemoteSize:      re.Size,
			RemoteModTimeMs: re.ModTimeMs,
			RemoteSHA256:    re.SHA256,
			LocalSize:       le.Size,
			LocalModTimeMs:  le.ModTimeMs,
			LocalSHA256:     le.SHA256,
		})
	}

	// Local files missing on peer: only pulled in two_way or one_way_receive.
	// Never deleted on remote unless explicitly flagged Deleted with TwoWayDeleteAuthorized.
	for rel, le := range localMap {
		if seen[rel] {
			continue
		}
		if dir == DirectionTwoWay || dir == DirectionOneWayReceive {
			items = append(items, DiffItem{
				RelativePath:   rel,
				Action:         ActionPull,
				Reason:         "missing_on_peer",
				LocalSize:      le.Size,
				LocalModTimeMs: le.ModTimeMs,
				LocalSHA256:    le.SHA256,
			})
		}
	}

	sort.Slice(items, func(i, j int) bool {
		return items[i].RelativePath < items[j].RelativePath
	})

	return DiffResponse{
		FolderID:      local.FolderID,
		Direction:     dir,
		Items:         items,
		ServerEntries: local.Entries,
	}
}
