package transfer

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ConflictPolicy controls how incoming filename collisions are resolved.
type ConflictPolicy string

const (
	ConflictKeepBoth      ConflictPolicy = "keep_both"
	ConflictSkipIdentical ConflictPolicy = "skip_identical"
	ConflictOverwrite     ConflictPolicy = "overwrite"
	ConflictAsk           ConflictPolicy = "ask"
)

// Item resolution outcome values reported to desktop & mobile UIs.
const (
	ResolutionTransferred = "transferred"
	ResolutionSkipped     = "skipped"
	ResolutionReplaced    = "replaced"
	ResolutionRenamed     = "renamed"
	ResolutionFailed      = "failed"
)

// ErrUnsafeOverwriteTarget means an overwrite target is a symlink, directory,
// special file, or lies outside the receive directory.
var ErrUnsafeOverwriteTarget = errors.New("transfer: refusing to overwrite symlink, directory, or non-regular file")

// NormalizeConflictPolicy maps arbitrary strings to a valid ConflictPolicy,
// defaulting safely to ConflictKeepBoth.
func NormalizeConflictPolicy(raw string) ConflictPolicy {
	switch ConflictPolicy(strings.ToLower(strings.TrimSpace(raw))) {
	case ConflictSkipIdentical:
		return ConflictSkipIdentical
	case ConflictOverwrite:
		return ConflictOverwrite
	case ConflictAsk:
		return ConflictAsk
	default:
		return ConflictKeepBoth
	}
}

// DuplicateCheckResult describes a preflight check of one target path.
type DuplicateCheckResult struct {
	Exists       bool
	Identical    bool
	UnsafeTarget bool
	ExistingPath string
}

// CheckDuplicate inspects whether a candidate destination file already exists
// inside the receive directory and, when size and SHA-256 are supplied,
// verifies whether the existing regular file is byte-identical.
func (s *Store) CheckDuplicate(root, relativePath, name, expectedSHA256 string, expectedSize int64) (DuplicateCheckResult, error) {
	return s.CheckDuplicateInSubdir("", root, relativePath, name, expectedSHA256, expectedSize)
}

// CheckDuplicateInSubdir checks duplicate existence under an optional
// sanitized organization subdirectory inside the receive root.
func (s *Store) CheckDuplicateInSubdir(orgSubdir, root, relativePath, name, expectedSHA256 string, expectedSize int64) (DuplicateCheckResult, error) {
	if s == nil {
		return DuplicateCheckResult{}, errors.New("transfer: store unavailable")
	}
	targetDir := s.Dir()
	if orgSubdir != "" {
		safeSubdir, err := SanitizeName(orgSubdir)
		if err != nil {
			return DuplicateCheckResult{}, err
		}
		targetDir = filepath.Join(targetDir, safeSubdir)
	}
	targetName := name
	if relativePath != "" {
		cleanRel, err := SanitizeRelativePath(relativePath)
		if err != nil {
			return DuplicateCheckResult{}, err
		}
		if root != "" {
			cleanRoot, err := sanitizeRootName(root)
			if err != nil {
				return DuplicateCheckResult{}, err
			}
			targetDir = filepath.Join(targetDir, cleanRoot)
		}
		relDir := filepath.Dir(filepath.FromSlash(cleanRel))
		if relDir != "." {
			targetDir = filepath.Join(targetDir, relDir)
		}
		targetName = filepath.Base(filepath.FromSlash(cleanRel))
	} else {
		cleanName, err := SanitizeName(name)
		if err != nil {
			return DuplicateCheckResult{}, err
		}
		targetName = cleanName
	}

	candidate := filepath.Join(targetDir, targetName)
	if !s.withinDir(candidate) {
		return DuplicateCheckResult{}, errors.New("transfer: duplicate check path outside receive directory")
	}
	if err := s.ensureNoSymlinkParents(targetDir); err != nil {
		return DuplicateCheckResult{Exists: true, UnsafeTarget: true}, nil
	}

	info, err := os.Lstat(candidate)
	if err != nil {
		if os.IsNotExist(err) {
			return DuplicateCheckResult{Exists: false}, nil
		}
		return DuplicateCheckResult{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 || info.IsDir() || !info.Mode().IsRegular() {
		return DuplicateCheckResult{Exists: true, UnsafeTarget: true}, nil
	}

	res := DuplicateCheckResult{
		Exists:       true,
		ExistingPath: candidate,
	}
	if expectedSHA256 == "" || info.Size() != expectedSize {
		return res, nil
	}

	actualSHA, err := hashRegularFile(candidate, info)
	if err != nil {
		return res, nil
	}
	if strings.EqualFold(actualSHA, expectedSHA256) {
		res.Identical = true
	}
	return res, nil
}

// ensureNoSymlinkBelowReceiveRoot rejects symlink components beneath the
// receive directory while leaving the configured receive root itself alone:
// that root may be a deliberate user-selected symlink.
func (s *Store) ensureNoSymlinkBelowReceiveRoot(dir string) error {
	root := s.Dir()
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, absDir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("transfer: directory outside receive root")
	}
	if rel == "." {
		return nil
	}
	cur := root
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return ErrUnsafeOverwriteTarget
		}
	}
	return nil
}

func (s *Store) ensureNoSymlinkParents(dir string) error {
	root := s.Dir()
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(root, absDir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("transfer: directory outside receive root")
	}
	if rel == "." {
		info, err := os.Lstat(root)
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return ErrUnsafeOverwriteTarget
		}
		return nil
	}
	cur := root
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return ErrUnsafeOverwriteTarget
		}
	}
	return nil
}

func hashRegularFile(path string, lstatInfo os.FileInfo) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	opened, err := f.Stat()
	if err != nil || !os.SameFile(lstatInfo, opened) || !opened.Mode().IsRegular() {
		return "", ErrUnsafeOverwriteTarget
	}

	bp := GetCopyBuffer()
	defer PutCopyBuffer(bp)
	h := sha256.New()
	if _, err := io.CopyBuffer(h, f, *bp); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (s *Store) publishPartWithPolicy(partPath, finalDir, finalName string, policy ConflictPolicy, partSHA256 string) (string, string, error) {
	if !s.withinDir(partPath) || !s.withinDir(finalDir) {
		return "", ResolutionFailed, errors.New("transfer: refusing to commit outside receive directory")
	}
	policy = NormalizeConflictPolicy(string(policy))
	if policy == ConflictAsk {
		policy = ConflictKeepBoth
	}

	if policy == ConflictOverwrite {
		if err := s.ensureNoSymlinkParents(finalDir); err != nil {
			_ = os.Remove(partPath)
			return "", ResolutionFailed, err
		}
		final := filepath.Join(finalDir, finalName)
		if !s.withinDir(final) {
			_ = os.Remove(partPath)
			return "", ResolutionFailed, fmt.Errorf("transfer: refusing to write outside the receive directory: %s", final)
		}
		err := s.linkFile(partPath, final)
		if err == nil {
			_ = os.Remove(partPath)
			return final, ResolutionTransferred, nil
		}
		if os.IsExist(err) {
			info, lerr := os.Lstat(final)
			if lerr != nil || info.Mode()&os.ModeSymlink != 0 || info.IsDir() || !info.Mode().IsRegular() {
				_ = os.Remove(partPath)
				return "", ResolutionFailed, ErrUnsafeOverwriteTarget
			}
			if rerr := os.Rename(partPath, final); rerr != nil {
				_ = os.Remove(partPath)
				if IsNoSpaceError(rerr) {
					return "", ResolutionFailed, fmt.Errorf("%w: %v", ErrInsufficientStorage, rerr)
				}
				return "", ResolutionFailed, fmt.Errorf("transfer: overwriting existing file: %w", rerr)
			}
			return final, ResolutionReplaced, nil
		}
		if isLinkUnsupported(err) {
			return "", ResolutionFailed, fmt.Errorf(
				"transfer: atomic commit failed: the filesystem rejected hard links; the completed data is kept at %s",
				partPath,
			)
		}
		return "", ResolutionFailed, fmt.Errorf("transfer: committing file: %w", err)
	}

	if policy == ConflictSkipIdentical && partSHA256 != "" {
		final := filepath.Join(finalDir, finalName)
		if s.withinDir(final) && s.ensureNoSymlinkParents(finalDir) == nil {
			if info, err := os.Lstat(final); err == nil && info.Mode()&os.ModeSymlink == 0 && !info.IsDir() && info.Mode().IsRegular() {
				if pinfo, perr := os.Stat(partPath); perr == nil && pinfo.Size() == info.Size() {
					if existingSHA, herr := hashRegularFile(final, info); herr == nil && strings.EqualFold(existingSHA, partSHA256) {
						_ = os.Remove(partPath)
						return final, ResolutionSkipped, nil
					}
				}
			}
		}
	}

	for n := 0; n < commitVariants; n++ {
		final := filepath.Join(finalDir, variantName(finalName, n))
		if !s.withinDir(final) {
			return "", ResolutionFailed, fmt.Errorf("transfer: refusing to write outside the receive directory: %s", final)
		}
		err := s.linkFile(partPath, final)
		if err == nil {
			_ = os.Remove(partPath)
			if n == 0 {
				return final, ResolutionTransferred, nil
			}
			return final, ResolutionRenamed, nil
		}
		switch {
		case os.IsExist(err):
			continue
		case isLinkUnsupported(err):
			return "", ResolutionFailed, fmt.Errorf(
				"transfer: atomic commit failed: the filesystem rejected hard links; the completed data is kept at %s",
				partPath,
			)
		default:
			if IsNoSpaceError(err) {
				return "", ResolutionFailed, fmt.Errorf("%w: %v", ErrInsufficientStorage, err)
			}
			return "", ResolutionFailed, fmt.Errorf("transfer: committing file: %w", err)
		}
	}
	return "", ResolutionFailed, fmt.Errorf("transfer: could not find a free filename for %q after %d variants", finalName, commitVariants)
}

// CommitWithPolicy finalizes the part file using the requested ConflictPolicy.
func (p *PartFile) CommitWithPolicy(policy ConflictPolicy, partSHA256 string) (string, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.decided {
		return "", ResolutionFailed, errors.New("transfer: part file already committed or aborted")
	}
	p.decided = true

	if err := p.f.Sync(); err != nil {
		p.f.Close()
		_ = os.Remove(p.path)
		if IsNoSpaceError(err) {
			return "", ResolutionFailed, fmt.Errorf("%w: %v", ErrInsufficientStorage, err)
		}
		return "", ResolutionFailed, fmt.Errorf("transfer: fsync of received data failed: %w", err)
	}
	if err := p.f.Close(); err != nil {
		_ = os.Remove(p.path)
		return "", ResolutionFailed, fmt.Errorf("transfer: closing received file failed: %w", err)
	}
	if p.modTimeMs > 0 && p.store.PreserveModTimes() {
		modTime := time.UnixMilli(p.modTimeMs)
		_ = os.Chtimes(p.path, modTime, modTime)
	}

	final, resolution, err := p.store.publishPartWithPolicy(p.path, p.finalDir, p.name, policy, partSHA256)
	if err != nil {
		return "", ResolutionFailed, err
	}
	return final, resolution, nil
}
